package ai

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/adhes14/personal-finance-backend/internal/httpx"
)

type stubParser struct {
	resp    *ParsedTransactionsResult
	err     error
	lastReq ParseAudioRequest
}

func (s *stubParser) ParseAudioTransactions(_ context.Context, req ParseAudioRequest) (*ParsedTransactionsResult, error) {
	s.lastReq = req
	return s.resp, s.err
}

func strPtr(v string) *string { return &v }

func makeMultipartAudioRequest(t *testing.T, audio []byte, audioMime string, metadata any, userID uuid.UUID) *http.Request {
	t.Helper()
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)

	if audio != nil {
		h := make(textproto.MIMEHeader)
		h.Set("Content-Disposition", `form-data; name="audio"; filename="recording.webm"`)
		if audioMime != "" {
			h.Set("Content-Type", audioMime)
		}
		part, err := writer.CreatePart(h)
		if err != nil {
			t.Fatalf("create audio part: %v", err)
		}
		if _, err := part.Write(audio); err != nil {
			t.Fatalf("write audio bytes: %v", err)
		}
	}

	if metadata != nil {
		var metaStr string
		if s, ok := metadata.(string); ok {
			metaStr = s
		} else {
			raw, err := json.Marshal(metadata)
			if err != nil {
				t.Fatalf("marshal metadata: %v", err)
			}
			metaStr = string(raw)
		}
		if err := writer.WriteField("metadata", metaStr); err != nil {
			t.Fatalf("write metadata field: %v", err)
		}
	}

	if err := writer.Close(); err != nil {
		t.Fatalf("close multipart writer: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/ai/parse-audio", &buf)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	return req.WithContext(httpx.WithUserID(req.Context(), userID))
}

func TestParseAudioSanitizesMultipleTransactions(t *testing.T) {
	userID := uuid.New()
	parser := &stubParser{
		resp: &ParsedTransactionsResult{
			Transactions: []ParsedTransaction{
				{
					Type:            "expense",
					Amount:          strPtr("45,50"),
					AccountID:       strPtr("nonexistent-id"),
					CategoryID:      strPtr("cat-income"), // mismatched type for expense
					TransactionDate: strPtr("2026-12-30"),
					Note:            "  Almuerzo ejecutivo  ",
				},
				{
					Type:        "transfer",
					Amount:      strPtr("1000"),
					ToAmount:    nil,
					AccountID:   strPtr("acc-bank"),
					ToAccountID: strPtr("acc-savings"),
					CategoryID:  strPtr("cat-sav"),
					Note:        "Traspaso entre cuentas",
				},
				{
					Type:        "transfer",
					Amount:      strPtr("500"),
					ToAmount:    strPtr("500"),
					AccountID:   strPtr("acc-inv"),
					ToAccountID: strPtr("acc-bank"),
					CategoryID:  strPtr("cat-inv"),
					Note:        "Retiro parcial DPF",
				},
			},
		},
	}
	h := NewHandler(parser, NewRateLimiter(10, 50))

	req := makeMultipartAudioRequest(t, []byte("fake-webm-audio"), "audio/webm;codecs=opus", ParseAudioMetadata{
		Today:        "2026-12-31",
		Locale:       "es-419",
		BaseCurrency: "BOB",
		Accounts: []AccountContext{
			{ID: "acc-cash", Name: "Efectivo", Type: "cash", CurrencyUnit: "BOB"},
			{ID: "acc-bank", Name: "Banco", Type: "bank", CurrencyUnit: "BOB"},
			{ID: "acc-savings", Name: "Ahorro USD", Type: "savings", CurrencyUnit: "USD"},
			{ID: "acc-inv", Name: "DPF", Type: "investment", CurrencyUnit: "BOB"},
		},
		Categories: []CategoryContext{
			{ID: "cat-food", Name: "Comida", Type: "expense"},
			{ID: "cat-income", Name: "Salario", Type: "income"},
			{ID: "cat-sav", Name: "Emergencia", Type: "savings"},
			{ID: "cat-inv", Name: "Renta Fija", Type: "investment"},
		},
	}, userID)

	rr := httptest.NewRecorder()
	h.ParseAudio(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rr.Code, rr.Body.String())
	}
	if parser.lastReq.AudioMimeType != "audio/webm" {
		t.Fatalf("normalized mime = %q, want %q", parser.lastReq.AudioMimeType, "audio/webm")
	}

	var resp ParseAudioResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.RemainingToday != 49 {
		t.Fatalf("remaining_today = %d, want 49", resp.RemainingToday)
	}
	if len(resp.Transactions) != 3 {
		t.Fatalf("len(transactions) = %d, want 3", len(resp.Transactions))
	}

	first := resp.Transactions[0]
	if first.Amount == nil || *first.Amount != "45.5" {
		t.Fatalf("first.amount = %v, want 45.5", first.Amount)
	}
	if first.AccountID != nil {
		t.Fatalf("first.account_id = %v, want nil for hallucinated id", *first.AccountID)
	}
	if first.CategoryID != nil {
		t.Fatalf("first.category_id = %v, want nil for mismatched category type", *first.CategoryID)
	}
	if first.Note != "Almuerzo ejecutivo" {
		t.Fatalf("first.note = %q, want %q", first.Note, "Almuerzo ejecutivo")
	}
	firstWarnings := strings.Join(first.Warnings, ",")
	if !strings.Contains(firstWarnings, WarningMissingAccount) || !strings.Contains(firstWarnings, WarningMissingCategory) {
		t.Fatalf("first.warnings = %v, expected missing_account and missing_category", first.Warnings)
	}

	second := resp.Transactions[1]
	if second.CategoryID != nil {
		t.Fatalf("second.category_id = %v, want nil for internal liquid transfer", *second.CategoryID)
	}
	if !strings.Contains(strings.Join(second.Warnings, ","), WarningMissingToAmount) {
		t.Fatalf("second.warnings = %v, expected %s", second.Warnings, WarningMissingToAmount)
	}

	third := resp.Transactions[2]
	if third.CategoryID == nil || *third.CategoryID != "cat-inv" {
		t.Fatalf("third.category_id = %v, want cat-inv for investment withdrawal", third.CategoryID)
	}
}

func TestParseAudioCapsAtMaxTransactionsAndHandlesEmpty(t *testing.T) {
	userID := uuid.New()

	t.Run("caps at 20 transactions", func(t *testing.T) {
		items := make([]ParsedTransaction, 25)
		for i := range items {
			items[i] = ParsedTransaction{
				Type:   "expense",
				Amount: strPtr("10"),
				Note:   fmt.Sprintf("Item %d", i+1),
			}
		}
		h := NewHandler(&stubParser{resp: &ParsedTransactionsResult{Transactions: items}}, NewRateLimiter(10, 50))
		rr := httptest.NewRecorder()
		h.ParseAudio(rr, makeMultipartAudioRequest(t, []byte("audio"), "audio/mp4", ParseAudioMetadata{Today: "2026-12-31"}, userID))

		if rr.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rr.Code)
		}
		var resp ParseAudioResponse
		if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if len(resp.Transactions) != maxTransactionsPerAudio {
			t.Fatalf("len(transactions) = %d, want %d", len(resp.Transactions), maxTransactionsPerAudio)
		}
	})

	t.Run("empty array serializes as []", func(t *testing.T) {
		h := NewHandler(&stubParser{resp: &ParsedTransactionsResult{Transactions: nil}}, NewRateLimiter(10, 50))
		rr := httptest.NewRecorder()
		h.ParseAudio(rr, makeMultipartAudioRequest(t, []byte("audio"), "audio/ogg;codecs=opus", ParseAudioMetadata{Today: "2026-12-31"}, userID))

		if rr.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rr.Code)
		}
		if !strings.Contains(rr.Body.String(), `"transactions":[]`) {
			t.Fatalf("expected empty JSON array in body: %s", rr.Body.String())
		}
	})
}

func TestParseAudioValidationAndErrorStatuses(t *testing.T) {
	userID := uuid.New()
	validMeta := ParseAudioMetadata{Today: "2026-12-31"}

	t.Run("nil parser returns 503", func(t *testing.T) {
		h := NewHandler(nil, nil)
		rr := httptest.NewRecorder()
		h.ParseAudio(rr, makeMultipartAudioRequest(t, []byte("audio"), "audio/webm", validMeta, userID))
		if rr.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", rr.Code)
		}
	})

	t.Run("missing audio returns 400", func(t *testing.T) {
		h := NewHandler(&stubParser{}, NewRateLimiter(10, 50))
		rr := httptest.NewRecorder()
		h.ParseAudio(rr, makeMultipartAudioRequest(t, nil, "", validMeta, userID))
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", rr.Code)
		}
	})

	t.Run("unsupported audio mime returns 400", func(t *testing.T) {
		h := NewHandler(&stubParser{}, NewRateLimiter(10, 50))
		rr := httptest.NewRecorder()
		h.ParseAudio(rr, makeMultipartAudioRequest(t, []byte("not-audio"), "text/plain", validMeta, userID))
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", rr.Code)
		}
	})

	t.Run("invalid metadata json returns 400", func(t *testing.T) {
		h := NewHandler(&stubParser{}, NewRateLimiter(10, 50))
		rr := httptest.NewRecorder()
		h.ParseAudio(rr, makeMultipartAudioRequest(t, []byte("audio"), "audio/webm", "{broken-json", userID))
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", rr.Code)
		}
	})

	t.Run("rate limit returns 429", func(t *testing.T) {
		h := NewHandler(&stubParser{resp: &ParsedTransactionsResult{Transactions: []ParsedTransaction{{Type: "expense", Note: "Cafe"}}}}, NewRateLimiter(1, 10))
		rr1 := httptest.NewRecorder()
		h.ParseAudio(rr1, makeMultipartAudioRequest(t, []byte("audio"), "audio/webm", validMeta, userID))
		if rr1.Code != http.StatusOK {
			t.Fatalf("first status = %d, want 200", rr1.Code)
		}
		rr2 := httptest.NewRecorder()
		h.ParseAudio(rr2, makeMultipartAudioRequest(t, []byte("audio"), "audio/webm", validMeta, userID))
		if rr2.Code != http.StatusTooManyRequests {
			t.Fatalf("second status = %d, want 429", rr2.Code)
		}
		if rr2.Header().Get("Retry-After") == "" {
			t.Fatal("expected Retry-After header on 429")
		}
	})

	t.Run("provider error returns 502", func(t *testing.T) {
		h := NewHandler(&stubParser{err: errors.Join(ErrProviderUnavailable, errors.New("timeout"))}, NewRateLimiter(10, 50))
		rr := httptest.NewRecorder()
		h.ParseAudio(rr, makeMultipartAudioRequest(t, []byte("audio"), "audio/webm", validMeta, userID))
		if rr.Code != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502", rr.Code)
		}
	})
}

func TestGeminiClientSendsInlineAudioAndUsesDefaultModel(t *testing.T) {
	var gotPath string
	var gotKey string
	var gotReq geminiRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotKey = r.Header.Get("x-goog-api-key")
		if err := json.NewDecoder(r.Body).Decode(&gotReq); err != nil {
			t.Fatalf("decode gemini request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"{\"transactions\":[{\"type\":\"expense\",\"amount\":\"25\",\"note\":\"Café\"},{\"type\":\"income\",\"amount\":\"100\",\"note\":\"Reembolso\"}]}"}]}}]}`))
	}))
	defer srv.Close()

	client := NewGeminiClient("secret-test-key", "")
	client.baseURL = srv.URL

	audioBytes := []byte("raw-opus-bytes")
	parsed, err := client.ParseAudioTransactions(context.Background(), ParseAudioRequest{
		AudioBytes:    audioBytes,
		AudioMimeType: "audio/webm",
		Metadata: ParseAudioMetadata{
			Today: "2026-12-31",
		},
	})
	if err != nil {
		t.Fatalf("ParseAudioTransactions error: %v", err)
	}
	if gotKey != "secret-test-key" {
		t.Fatalf("x-goog-api-key = %q, want secret-test-key", gotKey)
	}
	if !strings.Contains(gotPath, "/models/"+DefaultGeminiModel+":generateContent") {
		t.Fatalf("path = %q, expected default model %q", gotPath, DefaultGeminiModel)
	}
	if DefaultGeminiModel != "gemini-3.5-flash-lite" {
		t.Fatalf("DefaultGeminiModel = %q, want gemini-3.5-flash-lite", DefaultGeminiModel)
	}
	if len(gotReq.Contents) != 1 || len(gotReq.Contents[0].Parts) != 2 {
		t.Fatalf("expected 1 user content with 2 parts (audio + metadata), got %+v", gotReq.Contents)
	}
	audioPart := gotReq.Contents[0].Parts[0]
	if audioPart.InlineData == nil {
		t.Fatal("expected inlineData in first part")
	}
	if audioPart.InlineData.MimeType != "audio/webm" {
		t.Fatalf("inlineData.mimeType = %q, want audio/webm", audioPart.InlineData.MimeType)
	}
	if audioPart.InlineData.Data != base64.StdEncoding.EncodeToString(audioBytes) {
		t.Fatalf("inlineData.data mismatch")
	}
	if len(parsed.Transactions) != 2 || parsed.Transactions[0].Note != "Café" || parsed.Transactions[1].Type != "income" {
		t.Fatalf("unexpected parsed result: %+v", parsed)
	}
}
