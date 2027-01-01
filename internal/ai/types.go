package ai

// AccountContext carries minimal structural metadata about an active user account.
// No balances or transaction history are ever sent to the AI provider.
type AccountContext struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Type         string `json:"type"`          // cash | bank | savings | investment | debt
	CurrencyUnit string `json:"currency_unit"` // e.g. BOB, USD, BTC
}

// CategoryContext carries minimal structural metadata about an active user category.
type CategoryContext struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	ParentName string `json:"parent_name,omitempty"`
	Type       string `json:"type"` // income | expense | savings | investment | debt
}

// ParseAudioMetadata carries non-sensitive user context sent alongside audio in POST /api/v1/ai/parse-audio.
type ParseAudioMetadata struct {
	Today        string            `json:"today"`         // YYYY-MM-DD in the user's local timezone
	Locale       string            `json:"locale"`        // e.g. es-419, en, it
	BaseCurrency string            `json:"base_currency"` // e.g. BOB, USD
	Accounts     []AccountContext  `json:"accounts"`
	Categories   []CategoryContext `json:"categories"`
}

// ParseAudioRequest holds the raw audio payload and metadata passed to the AI parser.
type ParseAudioRequest struct {
	AudioBytes    []byte
	AudioMimeType string
	Metadata      ParseAudioMetadata
}

// ParsedTransaction is a single structured transaction returned by the AI parser before server sanitization.
type ParsedTransaction struct {
	Type            string   `json:"type"`
	Amount          *string  `json:"amount,omitempty"`
	ToAmount        *string  `json:"to_amount,omitempty"`
	AccountID       *string  `json:"account_id,omitempty"`
	ToAccountID     *string  `json:"to_account_id,omitempty"`
	CategoryID      *string  `json:"category_id,omitempty"`
	TransactionDate *string  `json:"transaction_date,omitempty"`
	Note            string   `json:"note"`
	Warnings        []string `json:"warnings,omitempty"`
}

// ParsedTransactionsResult is the structured multi-transaction payload returned by the AI parser.
type ParsedTransactionsResult struct {
	Transactions []ParsedTransaction `json:"transactions"`
}

// SanitizedTransaction is a single server-validated transaction draft returned to the client.
type SanitizedTransaction struct {
	Type            string   `json:"type"`
	Amount          *string  `json:"amount,omitempty"`
	ToAmount        *string  `json:"to_amount,omitempty"`
	AccountID       *string  `json:"account_id,omitempty"`
	ToAccountID     *string  `json:"to_account_id,omitempty"`
	CategoryID      *string  `json:"category_id,omitempty"`
	TransactionDate *string  `json:"transaction_date,omitempty"`
	Note            string   `json:"note"`
	Warnings        []string `json:"warnings,omitempty"`
}

// ParseAudioResponse is the sanitized HTTP response returned by POST /api/v1/ai/parse-audio.
type ParseAudioResponse struct {
	Transactions   []SanitizedTransaction `json:"transactions"`
	RemainingToday int                    `json:"remaining_today"`
}

const (
	WarningMissingAmount       = "missing_amount"
	WarningMissingAccount      = "missing_account"
	WarningMissingToAccount    = "missing_to_account"
	WarningMissingToAmount     = "missing_to_amount"
	WarningMissingCategory     = "missing_category"
	WarningSameAccountTransfer = "same_account_transfer"
	WarningAmbiguousInput      = "ambiguous_input"
)
