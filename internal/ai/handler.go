package ai

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/adhes14/personal-finance-backend/internal/auth"
	"github.com/adhes14/personal-finance-backend/internal/httpx"
)

const (
	maxAudioRequestBytes    = 6 << 20 // 6 MiB multipart request ceiling
	maxAudioFileBytes       = 5 << 20 // 5 MiB raw audio ceiling (~2 min compressed)
	maxTransactionsPerAudio = 20
	maxNoteRunes            = 200
	maxAccounts             = 100
	maxCategories           = 250
)

// Handler exposes HTTP endpoints for AI-assisted financial workflows.
type Handler struct {
	parser  Parser
	limiter *RateLimiter
}

// NewHandler builds an AI Handler. A nil parser disables the endpoint (returns 503).
func NewHandler(parser Parser, limiter *RateLimiter) *Handler {
	return &Handler{
		parser:  parser,
		limiter: limiter,
	}
}

// ParseAudio handles POST /api/v1/ai/parse-audio (multipart/form-data with "audio" and "metadata").
func (h *Handler) ParseAudio(w http.ResponseWriter, r *http.Request) {
	if h.parser == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "AI service is not configured on this server", ErrProviderUnavailable)
		return
	}

	userID, ok := auth.UserIDFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, r, http.StatusUnauthorized, "unauthorized", errors.New("missing authenticated user_id"))
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxAudioRequestBytes)
	if err := r.ParseMultipartForm(maxAudioRequestBytes); err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			httpx.WriteError(w, r, http.StatusRequestEntityTooLarge, "audio recording is too large", err)
			return
		}
		httpx.WriteError(w, r, http.StatusBadRequest, "invalid multipart form data", err)
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}

	file, fileHeader, err := r.FormFile("audio")
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "audio file is required", err)
		return
	}
	defer file.Close()

	audioBytes, err := io.ReadAll(io.LimitReader(file, maxAudioFileBytes+1))
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "failed to read audio file", err)
		return
	}
	if len(audioBytes) == 0 {
		httpx.WriteError(w, r, http.StatusBadRequest, "audio file is empty", errors.New("empty audio"))
		return
	}
	if len(audioBytes) > maxAudioFileBytes {
		httpx.WriteError(w, r, http.StatusRequestEntityTooLarge, "audio recording exceeds 5 MB limit", errors.New("audio too large"))
		return
	}

	rawMime := ""
	if fileHeader != nil {
		rawMime = fileHeader.Header.Get("Content-Type")
	}
	audioMime, ok := normalizeAudioMimeType(rawMime, audioBytes)
	if !ok {
		httpx.WriteError(w, r, http.StatusBadRequest, "unsupported audio format", fmt.Errorf("unsupported audio mime: %q", rawMime))
		return
	}

	rawMetadata := strings.TrimSpace(r.FormValue("metadata"))
	if rawMetadata == "" {
		httpx.WriteError(w, r, http.StatusBadRequest, "metadata field is required", errors.New("missing metadata"))
		return
	}

	var metadata ParseAudioMetadata
	if err := json.Unmarshal([]byte(rawMetadata), &metadata); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "invalid metadata JSON", err)
		return
	}

	metadata.Today = strings.TrimSpace(metadata.Today)
	if metadata.Today == "" {
		metadata.Today = time.Now().UTC().Format("2006-01-02")
	} else if _, err := time.Parse("2006-01-02", metadata.Today); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "today must be in YYYY-MM-DD format", err)
		return
	}

	if len(metadata.Accounts) > maxAccounts {
		httpx.WriteError(w, r, http.StatusBadRequest, "too many accounts provided", errors.New("accounts limit exceeded"))
		return
	}
	if len(metadata.Categories) > maxCategories {
		httpx.WriteError(w, r, http.StatusBadRequest, "too many categories provided", errors.New("categories limit exceeded"))
		return
	}

	metadata.Locale = strings.TrimSpace(metadata.Locale)
	metadata.BaseCurrency = strings.ToUpper(strings.TrimSpace(metadata.BaseCurrency))

	remainingToday := 0
	if h.limiter != nil {
		rl := h.limiter.Allow(userID)
		remainingToday = rl.RemainingToday
		if !rl.Allowed {
			seconds := int(math.Ceil(rl.RetryAfter.Seconds()))
			if seconds < 1 {
				seconds = 1
			}
			w.Header().Set("Retry-After", strconv.Itoa(seconds))
			msg := "AI rate limit exceeded. Please wait a moment and try again."
			if rl.LimitType == "day" {
				msg = "Daily AI request limit reached. Please try again tomorrow."
			}
			httpx.WriteError(w, r, http.StatusTooManyRequests, msg, fmt.Errorf("rate limit exceeded (%s)", rl.LimitType))
			return
		}
	}

	parsed, err := h.parser.ParseAudioTransactions(r.Context(), ParseAudioRequest{
		AudioBytes:    audioBytes,
		AudioMimeType: audioMime,
		Metadata:      metadata,
	})
	if err != nil {
		if errors.Is(err, ErrProviderUnavailable) {
			httpx.WriteError(w, r, http.StatusBadGateway, "AI service is temporarily unavailable", err)
			return
		}
		httpx.WriteError(w, r, http.StatusBadGateway, "could not interpret audio recording", err)
		return
	}

	rawItems := parsed.Transactions
	if len(rawItems) > maxTransactionsPerAudio {
		rawItems = rawItems[:maxTransactionsPerAudio]
	}

	sanitized := make([]SanitizedTransaction, 0, len(rawItems))
	for i := range rawItems {
		sanitized = append(sanitized, sanitizeParsedTransaction(metadata, &rawItems[i]))
	}

	httpx.WriteJSON(w, http.StatusOK, ParseAudioResponse{
		Transactions:   sanitized,
		RemainingToday: remainingToday,
	})
}

func normalizeAudioMimeType(raw string, content []byte) (string, bool) {
	candidates := make([]string, 0, 2)
	if trimmed := strings.TrimSpace(raw); trimmed != "" {
		if mediaType, _, err := mime.ParseMediaType(trimmed); err == nil {
			candidates = append(candidates, strings.ToLower(strings.TrimSpace(mediaType)))
		} else {
			base := strings.ToLower(strings.TrimSpace(strings.Split(trimmed, ";")[0]))
			candidates = append(candidates, base)
		}
	}
	if len(content) > 0 {
		detected := strings.ToLower(strings.TrimSpace(strings.Split(http.DetectContentType(content), ";")[0]))
		candidates = append(candidates, detected)
	}

	for _, c := range candidates {
		switch c {
		case "audio/webm", "video/webm":
			return "audio/webm", true
		case "audio/mp4", "audio/m4a", "audio/x-m4a", "video/mp4":
			return "audio/mp4", true
		case "audio/ogg":
			return "audio/ogg", true
		case "audio/mpeg", "audio/mp3":
			return "audio/mpeg", true
		case "audio/wav", "audio/x-wav", "audio/wave":
			return "audio/wav", true
		case "audio/aac":
			return "audio/aac", true
		case "audio/flac":
			return "audio/flac", true
		}
	}

	return "", false
}

func sanitizeParsedTransaction(metadata ParseAudioMetadata, parsed *ParsedTransaction) SanitizedTransaction {
	accountMap := make(map[string]AccountContext, len(metadata.Accounts))
	for _, acc := range metadata.Accounts {
		if acc.ID != "" {
			accountMap[acc.ID] = acc
		}
	}
	categoryMap := make(map[string]CategoryContext, len(metadata.Categories))
	for _, cat := range metadata.Categories {
		if cat.ID != "" {
			categoryMap[cat.ID] = cat
		}
	}

	warningSet := make(map[string]struct{})
	warnings := make([]string, 0, 4)
	addWarning := func(code string) {
		if _, exists := warningSet[code]; exists {
			return
		}
		warningSet[code] = struct{}{}
		warnings = append(warnings, code)
	}

	for _, w := range parsed.Warnings {
		if strings.TrimSpace(w) == WarningAmbiguousInput {
			addWarning(WarningAmbiguousInput)
		}
	}

	txType := strings.ToLower(strings.TrimSpace(parsed.Type))
	if txType != "expense" && txType != "income" && txType != "transfer" {
		txType = "expense"
		addWarning(WarningAmbiguousInput)
	}

	amount := sanitizePositiveDecimal(parsed.Amount)
	toAmount := sanitizePositiveDecimal(parsed.ToAmount)

	accountID := sanitizeKnownID(parsed.AccountID, func(id string) bool {
		_, ok := accountMap[id]
		return ok
	})

	var toAccountID *string
	if txType == "transfer" {
		toAccountID = sanitizeKnownID(parsed.ToAccountID, func(id string) bool {
			_, ok := accountMap[id]
			return ok
		})
		if accountID != nil && toAccountID != nil && *accountID == *toAccountID {
			toAccountID = nil
			addWarning(WarningSameAccountTransfer)
		}
	} else {
		toAmount = nil
	}

	var categoryID *string
	if txType == "transfer" {
		if toAccountID != nil {
			fromType := ""
			if accountID != nil {
				fromType = accountMap[*accountID].Type
			}
			toType := accountMap[*toAccountID].Type
			goalType := transferCategoryTypeForAccounts(fromType, toType)
			if goalType != "" {
				categoryID = sanitizeKnownID(parsed.CategoryID, func(id string) bool {
					cat, ok := categoryMap[id]
					return ok && strings.ToLower(cat.Type) == goalType
				})
			}
		}
	} else {
		categoryID = sanitizeKnownID(parsed.CategoryID, func(id string) bool {
			cat, ok := categoryMap[id]
			return ok && strings.ToLower(cat.Type) == txType
		})
	}

	var txDate *string
	if parsed.TransactionDate != nil {
		trimmed := strings.TrimSpace(*parsed.TransactionDate)
		if _, err := time.Parse("2006-01-02", trimmed); err == nil {
			txDate = &trimmed
		}
	}

	note := strings.TrimSpace(parsed.Note)
	if utf8.RuneCountInString(note) > maxNoteRunes {
		runes := []rune(note)
		note = strings.TrimSpace(string(runes[:maxNoteRunes]))
	}

	if amount == nil {
		addWarning(WarningMissingAmount)
	}
	if accountID == nil {
		addWarning(WarningMissingAccount)
	}
	if txType == "transfer" {
		if toAccountID == nil {
			addWarning(WarningMissingToAccount)
		} else if accountID != nil {
			fromUnit := strings.ToUpper(strings.TrimSpace(accountMap[*accountID].CurrencyUnit))
			toUnit := strings.ToUpper(strings.TrimSpace(accountMap[*toAccountID].CurrencyUnit))
			if fromUnit != "" && toUnit != "" && fromUnit != toUnit && toAmount == nil {
				addWarning(WarningMissingToAmount)
			}
		}
	} else if categoryID == nil {
		addWarning(WarningMissingCategory)
	}

	return SanitizedTransaction{
		Type:            txType,
		Amount:          amount,
		ToAmount:        toAmount,
		AccountID:       accountID,
		ToAccountID:     toAccountID,
		CategoryID:      categoryID,
		TransactionDate: txDate,
		Note:            note,
		Warnings:        warnings,
	}
}

func sanitizeKnownID(raw *string, exists func(string) bool) *string {
	if raw == nil {
		return nil
	}
	trimmed := strings.TrimSpace(*raw)
	if trimmed == "" || strings.EqualFold(trimmed, "null") {
		return nil
	}
	if !exists(trimmed) {
		return nil
	}
	return &trimmed
}

func sanitizePositiveDecimal(raw *string) *string {
	if raw == nil {
		return nil
	}
	s := strings.TrimSpace(*raw)
	if s == "" || strings.EqualFold(s, "null") {
		return nil
	}
	// Strip spaces and accept a single comma decimal separator when no dot is present.
	s = strings.ReplaceAll(s, " ", "")
	if strings.Contains(s, ",") && !strings.Contains(s, ".") && strings.Count(s, ",") == 1 {
		s = strings.Replace(s, ",", ".", 1)
	}
	if strings.ContainsAny(s, "eE+-") {
		return nil
	}
	val, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(val) || math.IsInf(val, 0) || val <= 0 {
		return nil
	}
	// Keep original decimal string if cleanly formatted, otherwise format without trailing zeros.
	formatted := strconv.FormatFloat(val, 'f', 8, 64)
	formatted = strings.TrimRight(formatted, "0")
	formatted = strings.TrimRight(formatted, ".")
	if formatted == "" {
		return nil
	}
	return &formatted
}

func isLiquidAccountType(accountType string) bool {
	switch strings.ToLower(strings.TrimSpace(accountType)) {
	case "cash", "bank", "savings":
		return true
	default:
		return false
	}
}

func transferCategoryTypeForAccounts(fromType, toType string) string {
	from := strings.ToLower(strings.TrimSpace(fromType))
	to := strings.ToLower(strings.TrimSpace(toType))
	if to == "investment" && from != "investment" {
		return "investment"
	}
	if from == "investment" && isLiquidAccountType(to) {
		return "investment"
	}
	if to == "debt" && from != "debt" {
		return "debt"
	}
	return ""
}
