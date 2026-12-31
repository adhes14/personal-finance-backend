package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/adhes14/personal-finance-backend/internal/httpx"
)

type stubParser struct {
	resp *ParsedTransaction
	err  error
}

func (s *stubParser) ParseTransaction(_ context.Context, _ ParseTransactionRequest) (*ParsedTransaction, error) {
	return s.resp, s.err
}

func strPtr(v string) *string { return &v }

func makeAuthRequest(method, target string, body any, userID uuid.UUID) *http.Request {
	var buf bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req := httptest.NewRequest(method, target, &buf)
	req.Header.Set("Content-Type", "application/json")
	return req.WithContext(httpx.WithUserID(req.Context(), userID))
}

func TestParseTransactionSanitizesHallucinatedIDsAndAmounts(t *testing.T) {
	userID := uuid.New()
	parser := &stubParser{
		resp: &ParsedTransaction{
			Type:            "expense",
			Amount:          strPtr("45,50"),
			AccountID:       strPtr("nonexistent-id"),
			CategoryID:      strPtr("cat-income"), // mismatched type for expense
			TransactionDate: strPtr("2026-12-30"),
			Note:            "  Almuerzo ejecutivo  ",
		},
	}
	h := NewHandler(parser, NewRateLimiter(10, 50))

	req := makeAuthRequest(http.MethodPost, "/api/v1/ai/parse-transaction", ParseTransactionRequest{
		Text:         "almuerzo 45.50 ayer",
		Today:        "2026-12-31",
		Locale:       "es-419",
		BaseCurrency: "BOB",
		Accounts: []AccountContext{
			{ID: "acc-cash", Name: "Efectivo", Type: "cash", CurrencyUnit: "BOB"},
		},
		Categories: []CategoryContext{
			{ID: "cat-food", Name: "Comida", Type: "expense"},
			{ID: "cat-income", Name: "Salario", Type: "income"},
		},
	}, userID)

	rr := httptest.NewRecorder()
	h.ParseTransaction(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rr.Code, rr.Body.String())
	}

	var resp ParseTransactionResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Amount == nil || *resp.Amount != "45.5" {
		t.Fatalf("amount = %v, want 45.5", resp.Amount)
	}
	if resp.AccountID != nil {
		t.Fatalf("account_id = %v, want nil for hallucinated id", *resp.AccountID)
	}
	if resp.CategoryID != nil {
		t.Fatalf("category_id = %v, want nil for mismatched category type", *resp.CategoryID)
	}
	if resp.Note != "Almuerzo ejecutivo" {
		t.Fatalf("note = %q, want %q", resp.Note, "Almuerzo ejecutivo")
	}
	if resp.RemainingToday != 49 {
		t.Fatalf("remaining_today = %d, want 49", resp.RemainingToday)
	}
	joined := strings.Join(resp.Warnings, ",")
	if !strings.Contains(joined, WarningMissingAccount) || !strings.Contains(joined, WarningMissingCategory) {
		t.Fatalf("warnings = %v, expected missing_account and missing_category", resp.Warnings)
	}
}

func TestParseTransactionDualUnitTransferAndGoalCategory(t *testing.T) {
	userID := uuid.New()
	parser := &stubParser{
		resp: &ParsedTransaction{
			Type:        "transfer",
			Amount:      strPtr("1000"),
			ToAmount:    nil,
			AccountID:   strPtr("acc-bank"),
			ToAccountID: strPtr("acc-savings"),
			CategoryID:  strPtr("cat-sav"),
			Note:        "Aporte emergencia",
		},
	}
	h := NewHandler(parser, NewRateLimiter(10, 50))

	req := makeAuthRequest(http.MethodPost, "/api/v1/ai/parse-transaction", ParseTransactionRequest{
		Text:  "pasé 1000 bs del banco a ahorro emergencia",
		Today: "2026-12-31",
		Accounts: []AccountContext{
			{ID: "acc-bank", Name: "Banco", Type: "bank", CurrencyUnit: "BOB"},
			{ID: "acc-savings", Name: "Ahorro USD", Type: "savings", CurrencyUnit: "USD"},
		},
		Categories: []CategoryContext{
			{ID: "cat-sav", Name: "Emergencia", Type: "savings"},
		},
	}, userID)

	rr := httptest.NewRecorder()
	h.ParseTransaction(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rr.Code, rr.Body.String())
	}

	var resp ParseTransactionResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.CategoryID == nil || *resp.CategoryID != "cat-sav" {
		t.Fatalf("category_id = %v, want cat-sav", resp.CategoryID)
	}
	if !strings.Contains(strings.Join(resp.Warnings, ","), WarningMissingToAmount) {
		t.Fatalf("warnings = %v, expected %s", resp.Warnings, WarningMissingToAmount)
	}
}

func TestParseTransactionErrorStatuses(t *testing.T) {
	userID := uuid.New()

	t.Run("nil parser returns 503", func(t *testing.T) {
		h := NewHandler(nil, nil)
		rr := httptest.NewRecorder()
		h.ParseTransaction(rr, makeAuthRequest(http.MethodPost, "/api/v1/ai/parse-transaction", ParseTransactionRequest{Text: "cafe 20"}, userID))
		if rr.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", rr.Code)
		}
	})

	t.Run("rate limit returns 429", func(t *testing.T) {
		h := NewHandler(&stubParser{resp: &ParsedTransaction{Type: "expense", Note: "Cafe"}}, NewRateLimiter(1, 10))
		rr1 := httptest.NewRecorder()
		h.ParseTransaction(rr1, makeAuthRequest(http.MethodPost, "/api/v1/ai/parse-transaction", ParseTransactionRequest{Text: "cafe 20"}, userID))
		if rr1.Code != http.StatusOK {
			t.Fatalf("first status = %d, want 200", rr1.Code)
		}
		rr2 := httptest.NewRecorder()
		h.ParseTransaction(rr2, makeAuthRequest(http.MethodPost, "/api/v1/ai/parse-transaction", ParseTransactionRequest{Text: "cafe 20"}, userID))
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
		h.ParseTransaction(rr, makeAuthRequest(http.MethodPost, "/api/v1/ai/parse-transaction", ParseTransactionRequest{Text: "cafe 20"}, userID))
		if rr.Code != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502", rr.Code)
		}
	})
}

func TestGeminiClientUsesModelAndHeader(t *testing.T) {
	var gotPath string
	var gotKey string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotKey = r.Header.Get("x-goog-api-key")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"{\"type\":\"expense\",\"amount\":\"25\",\"note\":\"Café\"}"}]}}]}`))
	}))
	defer srv.Close()

	client := NewGeminiClient("secret-test-key", "")
	client.baseURL = srv.URL

	parsed, err := client.ParseTransaction(context.Background(), ParseTransactionRequest{
		Text:  "cafe 25",
		Today: "2026-12-31",
	})
	if err != nil {
		t.Fatalf("ParseTransaction error: %v", err)
	}
	if gotPath != "/models/gemini-3.8-flash:generateContent" {
		t.Fatalf("path = %q, want /models/gemini-3.8-flash:generateContent", gotPath)
	}
	if gotKey != "secret-test-key" {
		t.Fatalf("api key header = %q, want secret-test-key", gotKey)
	}
	if parsed.Type != "expense" || parsed.Amount == nil || *parsed.Amount != "25" || parsed.Note != "Café" {
		t.Fatalf("unexpected parsed result: %+v", parsed)
	}
}
