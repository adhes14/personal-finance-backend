package syncengine

import (
	"time"

	"github.com/google/uuid"
)

type SyncRequest struct {
	LastSyncedAt *time.Time  `json:"last_synced_at"`
	Push         SyncPayload `json:"push"`
}

type SyncResponse struct {
	ServerTime time.Time   `json:"server_time"`
	Pull       SyncPayload `json:"pull"`
	Stats      SyncStats   `json:"stats"`
}

type SyncStats struct {
	PushedAccepted int `json:"pushed_accepted"`
	PushedIgnored  int `json:"pushed_ignored"`
	PulledTotal    int `json:"pulled_total"`
}

type SyncPayload struct {
	Accounts                 []Account                 `json:"accounts"`
	ExchangeRates            []ExchangeRate            `json:"exchange_rates"`
	Categories               []Category                `json:"categories"`
	AnnualPlans              []AnnualPlan              `json:"annual_plans"`
	Transactions             []Transaction             `json:"transactions"`
	RecurringTemplates       []RecurringTemplate       `json:"recurring_templates"`
	ReconciliationCheckpoints []ReconciliationCheckpoint `json:"reconciliation_checkpoints"`
}

func newEmptyPayload() SyncPayload {
	return SyncPayload{
		Accounts:                 []Account{},
		ExchangeRates:            []ExchangeRate{},
		Categories:               []Category{},
		AnnualPlans:              []AnnualPlan{},
		Transactions:             []Transaction{},
		RecurringTemplates:       []RecurringTemplate{},
		ReconciliationCheckpoints: []ReconciliationCheckpoint{},
	}
}

type Account struct {
	ID              uuid.UUID  `json:"id"`
	UserID          uuid.UUID  `json:"user_id"`
	Name            string     `json:"name"`
	Type            string     `json:"type"`
	CurrencyUnit    string     `json:"currency_unit"`
	Precision       int16      `json:"precision"`
	InitialBalance  string     `json:"initial_balance"`
	IsArchived      bool       `json:"is_archived"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
	DeletedAt       *time.Time `json:"deleted_at"`
	ServerUpdatedAt time.Time  `json:"server_updated_at"`
}

type ExchangeRate struct {
	ID              uuid.UUID  `json:"id"`
	UserID          uuid.UUID  `json:"user_id"`
	FromUnit        string     `json:"from_unit"`
	ToUnit          string     `json:"to_unit"`
	Rate            string     `json:"rate"`
	EffectiveDate   time.Time  `json:"effective_date"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
	DeletedAt       *time.Time `json:"deleted_at"`
	ServerUpdatedAt time.Time  `json:"server_updated_at"`
}

type Category struct {
	ID              uuid.UUID  `json:"id"`
	UserID          uuid.UUID  `json:"user_id"`
	ParentID        *uuid.UUID `json:"parent_id"`
	Name            string     `json:"name"`
	Type            string     `json:"type"`
	SortOrder       int32      `json:"sort_order"`
	IsArchived      bool       `json:"is_archived"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
	DeletedAt       *time.Time `json:"deleted_at"`
	ServerUpdatedAt time.Time  `json:"server_updated_at"`
}

type AnnualPlan struct {
	ID              uuid.UUID  `json:"id"`
	UserID          uuid.UUID  `json:"user_id"`
	CategoryID      uuid.UUID  `json:"category_id"`
	Year            int16      `json:"year"`
	Month           int16      `json:"month"`
	PlannedAmount   string     `json:"planned_amount"`
	IsOverride      bool       `json:"is_override"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
	DeletedAt       *time.Time `json:"deleted_at"`
	ServerUpdatedAt time.Time  `json:"server_updated_at"`
}

type Transaction struct {
	ID                  uuid.UUID  `json:"id"`
	UserID              uuid.UUID  `json:"user_id"`
	Type                string     `json:"type"`
	AccountID           uuid.UUID  `json:"account_id"`
	ToAccountID         *uuid.UUID `json:"to_account_id"`
	CategoryID          *uuid.UUID `json:"category_id"`
	Amount              string     `json:"amount"`
	ToAmount            *string    `json:"to_amount"`
	FrozenExchangeRate  string     `json:"frozen_exchange_rate"`
	ImplicitRate        *string    `json:"implicit_rate"`
	TransactionDate     time.Time  `json:"transaction_date"`
	Note                string     `json:"note"`
	RecurringTemplateID *uuid.UUID `json:"recurring_template_id"`
	CreatedAt           time.Time  `json:"created_at"`
	UpdatedAt           time.Time  `json:"updated_at"`
	DeletedAt           *time.Time `json:"deleted_at"`
	ServerUpdatedAt     time.Time  `json:"server_updated_at"`
}

type RecurringTemplate struct {
	ID              uuid.UUID  `json:"id"`
	UserID          uuid.UUID  `json:"user_id"`
	Name            string     `json:"name"`
	Type            string     `json:"type"`
	AccountID       uuid.UUID  `json:"account_id"`
	ToAccountID     *uuid.UUID `json:"to_account_id"`
	CategoryID      *uuid.UUID `json:"category_id"`
	DefaultAmount   string     `json:"default_amount"`
	DayOfMonth      int16      `json:"day_of_month"`
	Note            string     `json:"note"`
	IsActive        bool       `json:"is_active"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
	DeletedAt       *time.Time `json:"deleted_at"`
	ServerUpdatedAt time.Time  `json:"server_updated_at"`
}

type ReconciliationCheckpoint struct {
	ID                      uuid.UUID  `json:"id"`
	UserID                  uuid.UUID  `json:"user_id"`
	AccountID               uuid.UUID  `json:"account_id"`
	ReconciledAt            time.Time  `json:"reconciled_at"`
	SystemBalance           string     `json:"system_balance"`
	ActualBalance           string     `json:"actual_balance"`
	Difference              string     `json:"difference"`
	AdjustmentTransactionID *uuid.UUID `json:"adjustment_transaction_id"`
	Note                    string     `json:"note"`
	CreatedAt               time.Time  `json:"created_at"`
	UpdatedAt               time.Time  `json:"updated_at"`
	DeletedAt               *time.Time `json:"deleted_at"`
	ServerUpdatedAt         time.Time  `json:"server_updated_at"`
}
