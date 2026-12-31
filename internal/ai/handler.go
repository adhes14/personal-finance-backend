package ai

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/adhes14/personal-finance-backend/internal/auth"
	"github.com/adhes14/personal-finance-backend/internal/httpx"
)

const (
	maxAIRequestBytes = 64 << 10 // 64 KiB
	minTextRunes      = 2
	maxTextRunes      = 500
	maxNoteRunes      = 200
	maxAccounts       = 100
	maxCategories     = 250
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

// ParseTransaction handles POST /api/v1/ai/parse-transaction.
func (h *Handler) ParseTransaction(w http.ResponseWriter, r *http.Request) {
	if h.parser == nil {
		httpx.WriteError(w, r, http.StatusServiceUnavailable, "AI service is not configured on this server", ErrProviderUnavailable)
		return
	}

	userID, ok := auth.UserIDFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, r, http.StatusUnauthorized, "unauthorized", errors.New("missing authenticated user_id"))
		return
	}

	var req ParseTransactionRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxAIRequestBytes)).Decode(&req); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "invalid request body", err)
		return
	}

	req.Text = strings.TrimSpace(req.Text)
	textLen := utf8.RuneCountInString(req.Text)
	if textLen < minTextRunes || textLen > maxTextRunes {
		httpx.WriteError(w, r, http.StatusBadRequest, "text must be between 2 and 500 characters", errors.New("invalid text length"))
		return
	}

	req.Today = strings.TrimSpace(req.Today)
	if req.Today == "" {
		req.Today = time.Now().UTC().Format("2006-01-02")
	} else if _, err := time.Parse("2006-01-02", req.Today); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "today must be in YYYY-MM-DD format", err)
		return
	}

	if len(req.Accounts) > maxAccounts {
		httpx.WriteError(w, r, http.StatusBadRequest, "too many accounts provided", errors.New("accounts limit exceeded"))
		return
	}
	if len(req.Categories) > maxCategories {
		httpx.WriteError(w, r, http.StatusBadRequest, "too many categories provided", errors.New("categories limit exceeded"))
		return
	}

	req.Locale = strings.TrimSpace(req.Locale)
	req.BaseCurrency = strings.ToUpper(strings.TrimSpace(req.BaseCurrency))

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

	parsed, err := h.parser.ParseTransaction(r.Context(), req)
	if err != nil {
		if errors.Is(err, ErrProviderUnavailable) {
			httpx.WriteError(w, r, http.StatusBadGateway, "AI service is temporarily unavailable", err)
			return
		}
		httpx.WriteError(w, r, http.StatusBadGateway, "could not interpret transaction text", err)
		return
	}

	resp := sanitizeParsedTransaction(req, parsed)
	resp.RemainingToday = remainingToday
	httpx.WriteJSON(w, http.StatusOK, resp)
}

func sanitizeParsedTransaction(req ParseTransactionRequest, parsed *ParsedTransaction) ParseTransactionResponse {
	accountMap := make(map[string]AccountContext, len(req.Accounts))
	for _, acc := range req.Accounts {
		if acc.ID != "" {
			accountMap[acc.ID] = acc
		}
	}
	categoryMap := make(map[string]CategoryContext, len(req.Categories))
	for _, cat := range req.Categories {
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
			goalType := goalCategoryTypeForAccount(accountMap[*toAccountID].Type)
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

	return ParseTransactionResponse{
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

func goalCategoryTypeForAccount(accountType string) string {
	switch strings.ToLower(strings.TrimSpace(accountType)) {
	case "savings":
		return "savings"
	case "investment":
		return "investment"
	case "debt":
		return "debt"
	default:
		return ""
	}
}
