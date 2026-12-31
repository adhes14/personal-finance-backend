package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	DefaultGeminiModel   = "gemini-3.8-flash"
	defaultGeminiBaseURL = "https://generativelanguage.googleapis.com/v1beta"
	maxGeminiRespBytes   = 256 << 10 // 256 KiB
)

var (
	ErrProviderUnavailable = errors.New("ai provider unavailable")
	ErrInvalidAIOutput     = errors.New("invalid ai output")
)

// Parser extracts a structured transaction draft from a natural-language prompt.
type Parser interface {
	ParseTransaction(ctx context.Context, req ParseTransactionRequest) (*ParsedTransaction, error)
}

// GeminiClient calls the Google Gemini generateContent REST API using net/http.
type GeminiClient struct {
	apiKey     string
	model      string
	baseURL    string
	httpClient *http.Client
}

// NewGeminiClient constructs a GeminiClient with safe defaults and a 15-second timeout.
func NewGeminiClient(apiKey, model string) *GeminiClient {
	trimmedModel := strings.TrimSpace(model)
	if trimmedModel == "" {
		trimmedModel = DefaultGeminiModel
	}
	return &GeminiClient{
		apiKey:  strings.TrimSpace(apiKey),
		model:   trimmedModel,
		baseURL: defaultGeminiBaseURL,
		httpClient: &http.Client{
			Timeout: 15 * time.Second,
		},
	}
}

type geminiPart struct {
	Text string `json:"text"`
}

type geminiContent struct {
	Role  string       `json:"role,omitempty"`
	Parts []geminiPart `json:"parts"`
}

type geminiSchema struct {
	Type        string                  `json:"type"`
	Description string                  `json:"description,omitempty"`
	Enum        []string                `json:"enum,omitempty"`
	Nullable    bool                    `json:"nullable,omitempty"`
	Items       *geminiSchema           `json:"items,omitempty"`
	Properties  map[string]geminiSchema `json:"properties,omitempty"`
	Required    []string                `json:"required,omitempty"`
}

type geminiGenerationConfig struct {
	Temperature      float64       `json:"temperature"`
	ResponseMimeType string        `json:"responseMimeType"`
	ResponseSchema   *geminiSchema `json:"responseSchema,omitempty"`
}

type geminiRequest struct {
	SystemInstruction *geminiContent         `json:"systemInstruction,omitempty"`
	Contents          []geminiContent        `json:"contents"`
	GenerationConfig  geminiGenerationConfig `json:"generationConfig"`
}

type geminiResponse struct {
	Candidates []struct {
		Content geminiContent `json:"content"`
	} `json:"candidates"`
	Error *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Status  string `json:"status"`
	} `json:"error,omitempty"`
}

func buildSystemPrompt() string {
	return `You are a structured transaction parser for a personal finance application.
Given a user's short natural-language description (in Spanish, English, or Italian) and their active accounts and categories, extract ONE transaction as strict JSON matching the schema.

Rules:
1. Classify "type" as "expense", "income", or "transfer".
   - Money spent/paid/bought -> "expense".
   - Money received/salary/refund/earned -> "income".
   - Moving money between the user's own accounts (e.g. bank to cash, bank to savings/investment, paying a debt account from bank) -> "transfer".
2. Extract numeric "amount" as a plain decimal string using a dot for decimals (e.g. "45", "12.50"), with no currency symbol or thousands separators. Handle colloquial Latin American shorthand carefully when obvious (e.g. "bs", "usd", "$"). If no amount is clearly stated, return null.
3. For dual-unit / cross-currency transfers where BOTH sent and received amounts are mentioned (e.g. "1000 bs to 100 usd"), put the sent amount in "amount" and the received amount in "to_amount". Otherwise set "to_amount" to null.
4. Choose "account_id", "to_account_id", and "category_id" ONLY from the exact UUIDs provided in the input JSON. Never invent an ID.
   - If the user mentions a currency (e.g. "USD", "BOB", "bs", "EUR") and an account matches that currency unit, prefer that account.
   - For "expense" or "income", set "to_account_id" to null and pick the closest matching category of the same type (or null if uncertain).
   - For "transfer", set "account_id" to the source account and "to_account_id" to the destination account.
   - For "transfer" into a "savings", "investment", or "debt" destination account, pick a goal category of that matching type if clear (otherwise null).
   - For "transfer" between "bank" and "cash" accounts, always set "category_id" to null.
   - If an account is NOT mentioned or genuinely ambiguous, return null instead of guessing.
5. Resolve relative dates ("ayer", "yesterday", "anteayer", "ieri", weekday names, etc.) using "today" (YYYY-MM-DD) from the input JSON. If no date is mentioned in the phrase, return null for "transaction_date".
6. Set "note" to a concise, cleaned-up description in the user's language (no redundant account/date/amount words unless meaningful).
7. Add "ambiguous_input" to "warnings" only if the phrase is too vague or contradictory to parse confidently.`
}

func buildResponseSchema() *geminiSchema {
	return &geminiSchema{
		Type: "OBJECT",
		Properties: map[string]geminiSchema{
			"type": {
				Type: "STRING",
				Enum: []string{"expense", "income", "transfer"},
			},
			"amount": {
				Type:        "STRING",
				Nullable:    true,
				Description: "Positive decimal string without currency symbol, e.g. 45.50, or null if absent.",
			},
			"to_amount": {
				Type:        "STRING",
				Nullable:    true,
				Description: "Positive decimal string received in a dual-unit transfer, or null.",
			},
			"account_id": {
				Type:        "STRING",
				Nullable:    true,
				Description: "Exact UUID of the matching source account from accounts[], or null.",
			},
			"to_account_id": {
				Type:        "STRING",
				Nullable:    true,
				Description: "Exact UUID of the matching destination account for transfers, or null.",
			},
			"category_id": {
				Type:        "STRING",
				Nullable:    true,
				Description: "Exact UUID of the matching category from categories[], or null.",
			},
			"transaction_date": {
				Type:        "STRING",
				Nullable:    true,
				Description: "Resolved YYYY-MM-DD date if explicitly or relatively mentioned, otherwise null.",
			},
			"note": {
				Type:        "STRING",
				Description: "Short cleaned-up description/merchant for the transaction note.",
			},
			"warnings": {
				Type:  "ARRAY",
				Items: &geminiSchema{Type: "STRING"},
			},
		},
		Required: []string{"type", "note"},
	}
}

// ParseTransaction invokes Gemini generateContent and decodes the structured JSON response.
func (c *GeminiClient) ParseTransaction(ctx context.Context, req ParseTransactionRequest) (*ParsedTransaction, error) {
	if c == nil || c.apiKey == "" {
		return nil, ErrProviderUnavailable
	}

	userPayload, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("marshal ai user payload: %w", err)
	}

	body := geminiRequest{
		SystemInstruction: &geminiContent{
			Parts: []geminiPart{{Text: buildSystemPrompt()}},
		},
		Contents: []geminiContent{
			{
				Role:  "user",
				Parts: []geminiPart{{Text: string(userPayload)}},
			},
		},
		GenerationConfig: geminiGenerationConfig{
			Temperature:      0.1,
			ResponseMimeType: "application/json",
			ResponseSchema:   buildResponseSchema(),
		},
	}

	encodedBody, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("marshal gemini request: %w", err)
	}

	endpoint := fmt.Sprintf("%s/models/%s:generateContent", strings.TrimRight(c.baseURL, "/"), url.PathEscape(c.model))
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(encodedBody))
	if err != nil {
		return nil, fmt.Errorf("build gemini request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("x-goog-api-key", c.apiKey)

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrProviderUnavailable, err)
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, maxGeminiRespBytes))
	if err != nil {
		return nil, fmt.Errorf("read gemini response: %w", err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var errResp geminiResponse
		if jsonErr := json.Unmarshal(respBytes, &errResp); jsonErr == nil && errResp.Error != nil && errResp.Error.Message != "" {
			return nil, fmt.Errorf("%w: gemini status %d: %s", ErrProviderUnavailable, resp.StatusCode, errResp.Error.Message)
		}
		return nil, fmt.Errorf("%w: gemini status %d", ErrProviderUnavailable, resp.StatusCode)
	}

	var parsed geminiResponse
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		return nil, fmt.Errorf("%w: decode gemini envelope: %v", ErrInvalidAIOutput, err)
	}

	if len(parsed.Candidates) == 0 || len(parsed.Candidates[0].Content.Parts) == 0 {
		return nil, fmt.Errorf("%w: empty gemini candidates", ErrInvalidAIOutput)
	}

	rawJSON := strings.TrimSpace(parsed.Candidates[0].Content.Parts[0].Text)
	if rawJSON == "" {
		return nil, fmt.Errorf("%w: empty gemini text part", ErrInvalidAIOutput)
	}

	var out ParsedTransaction
	if err := json.Unmarshal([]byte(rawJSON), &out); err != nil {
		return nil, fmt.Errorf("%w: decode transaction json: %v", ErrInvalidAIOutput, err)
	}
	return &out, nil
}
