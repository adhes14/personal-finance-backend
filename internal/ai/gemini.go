package ai

import (
	"bytes"
	"context"
	"encoding/base64"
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
	DefaultGeminiModel   = "gemini-3.5-flash-lite"
	defaultGeminiBaseURL = "https://generativelanguage.googleapis.com/v1beta"
	maxGeminiRespBytes   = 512 << 10 // 512 KiB
)

var (
	ErrProviderUnavailable = errors.New("ai provider unavailable")
	ErrInvalidAIOutput     = errors.New("invalid ai output")
)

// Parser extracts structured transaction drafts from an audio recording and user context.
type Parser interface {
	ParseAudioTransactions(ctx context.Context, req ParseAudioRequest) (*ParsedTransactionsResult, error)
}

// GeminiClient calls the Google Gemini generateContent REST API using net/http.
type GeminiClient struct {
	apiKey     string
	model      string
	baseURL    string
	httpClient *http.Client
}

// NewGeminiClient constructs a GeminiClient with safe defaults and a 25-second timeout.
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
			Timeout: 25 * time.Second,
		},
	}
}

type geminiInlineData struct {
	MimeType string `json:"mimeType"`
	Data     string `json:"data"`
}

type geminiPart struct {
	Text       string            `json:"text,omitempty"`
	InlineData *geminiInlineData `json:"inlineData,omitempty"`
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
Listen carefully to the user's audio recording (in Spanish, English, or Italian) and use the accompanying JSON context (active accounts, categories, today's date, locale, base currency) to extract ALL financial transactions mentioned as strict JSON matching the schema.

Rules:
1. Return an object with a "transactions" array containing every distinct transaction mentioned in the audio, in the order spoken (at most 20 transactions).
   - If the user mentions multiple purchases, incomes, or transfers in one recording, create a separate item in "transactions" for each one.
   - If the audio is silent, unintelligible, or mentions no financial transactions, return {"transactions": []}.
2. For each transaction, classify "type" as "expense", "income", or "transfer".
   - Money spent/paid/bought -> "expense".
   - Money received/salary/refund/earned -> "income".
   - Moving money between the user's own accounts (e.g. bank to cash, bank to savings/investment, paying a debt account from bank) -> "transfer".
3. Extract numeric "amount" as a plain decimal string using a dot for decimals (e.g. "45", "12.50"), with no currency symbol or thousands separators. Handle colloquial Latin American shorthand carefully when obvious (e.g. "bs", "bolivianos", "usd", "dólares", "$"). If no amount is clearly stated, return null.
4. For dual-unit / cross-currency transfers where BOTH sent and received amounts are mentioned (e.g. "1000 bs to 100 usd"), put the sent amount in "amount" and the received amount in "to_amount". Otherwise set "to_amount" to null.
5. Choose "account_id", "to_account_id", and "category_id" ONLY from the exact UUIDs provided in the input JSON. Never invent an ID.
   - If the user mentions a currency (e.g. "USD", "BOB", "bs", "EUR") and an account matches that currency unit, prefer that account.
   - If the user specifies an account once for a group of transactions (e.g. "con mi tarjeta gasté 20 en café y 50 en almuerzo"), apply that account to each transaction in that group.
   - For "expense" or "income", set "to_account_id" to null and pick the closest matching category of the same type (or null if uncertain).
   - For "transfer", set "account_id" to the source account and "to_account_id" to the destination account.
   - For "transfer" into a "savings", "investment", or "debt" destination account, pick a goal category of that matching type if clear (otherwise null).
   - For "transfer" between "bank" and "cash" accounts, always set "category_id" to null.
   - If an account is NOT mentioned or genuinely ambiguous, return null instead of guessing.
6. Resolve relative dates ("ayer", "yesterday", "anteayer", "ieri", weekday names, etc.) using "today" (YYYY-MM-DD) from the input JSON. If no date is mentioned for a transaction, return null for "transaction_date".
7. Set "note" to a concise, cleaned-up description in the user's language (no redundant account/date/amount words unless meaningful).
8. Add "ambiguous_input" to "warnings" only if a transaction is too vague or contradictory to parse confidently.`
}

func buildTransactionItemSchema() *geminiSchema {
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

func buildResponseSchema() *geminiSchema {
	return &geminiSchema{
		Type: "OBJECT",
		Properties: map[string]geminiSchema{
			"transactions": {
				Type:        "ARRAY",
				Description: "List of all financial transactions extracted from the audio recording.",
				Items:       buildTransactionItemSchema(),
			},
		},
		Required: []string{"transactions"},
	}
}

// ParseAudioTransactions invokes Gemini generateContent with native audio inlineData and decodes the structured JSON response.
func (c *GeminiClient) ParseAudioTransactions(ctx context.Context, req ParseAudioRequest) (*ParsedTransactionsResult, error) {
	if c == nil || c.apiKey == "" {
		return nil, ErrProviderUnavailable
	}

	metadataPayload, err := json.Marshal(req.Metadata)
	if err != nil {
		return nil, fmt.Errorf("marshal ai metadata payload: %w", err)
	}

	body := geminiRequest{
		SystemInstruction: &geminiContent{
			Parts: []geminiPart{{Text: buildSystemPrompt()}},
		},
		Contents: []geminiContent{
			{
				Role: "user",
				Parts: []geminiPart{
					{
						InlineData: &geminiInlineData{
							MimeType: req.AudioMimeType,
							Data:     base64.StdEncoding.EncodeToString(req.AudioBytes),
						},
					},
					{
						Text: string(metadataPayload),
					},
				},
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

	var out ParsedTransactionsResult
	if err := json.Unmarshal([]byte(rawJSON), &out); err != nil {
		return nil, fmt.Errorf("%w: decode transactions json: %v", ErrInvalidAIOutput, err)
	}
	return &out, nil
}
