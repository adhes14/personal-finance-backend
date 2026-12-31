package admin

import (
	"time"

	"github.com/google/uuid"

	"github.com/adhes14/personal-finance-backend/internal/auth"
)

type DashboardKPIs struct {
	TotalUsers            int64 `json:"total_users"`
	ActiveUsers           int64 `json:"active_users"`
	InactiveUsers         int64 `json:"inactive_users"`
	AdminUsers            int64 `json:"admin_users"`
	AIEnabledUsers        int64 `json:"ai_enabled_users"`
	PendingPasswordChange int64 `json:"pending_password_change"`
	PendingAccessRequests int64 `json:"pending_access_requests"`
	ActiveLast7Days       int64 `json:"active_last_7_days"`
	ActiveLast30Days      int64 `json:"active_last_30_days"`
}

type MonthlyGrowthPoint struct {
	Month            string `json:"month"`
	NewUsers         int64  `json:"new_users"`
	ApprovedRequests int64  `json:"approved_requests"`
}

type DashboardData struct {
	KPIs           DashboardKPIs        `json:"kpis"`
	MonthlyGrowth  []MonthlyGrowthPoint `json:"monthly_growth"`
	RecentActivity []auth.User          `json:"recent_activity"`
	SMTPConfigured bool                 `json:"smtp_configured"`
	AIConfigured   bool                 `json:"ai_configured"`
}

type AccessRequestListItem struct {
	ID              uuid.UUID  `json:"id"`
	Email           string     `json:"email"`
	FullName        string     `json:"full_name"`
	BaseCurrency    string     `json:"base_currency"`
	Locale          string     `json:"locale"`
	Note            string     `json:"note"`
	Status          string     `json:"status"`
	ReviewedBy      *uuid.UUID `json:"reviewed_by,omitempty"`
	ReviewedByEmail *string    `json:"reviewed_by_email,omitempty"`
	ReviewedAt      *time.Time `json:"reviewed_at,omitempty"`
	RejectionReason string     `json:"rejection_reason,omitempty"`
	CreatedUserID   *uuid.UUID `json:"created_user_id,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

type UserFilter struct {
	Query  string
	Status string // all | active | inactive | pending_password
	Role   string // all | user | admin
}

type CreateUserParams struct {
	Email        string
	FullName     string
	BaseCurrency string
	Locale       string
	Role         string
	PasswordHash string
	CreatedBy    uuid.UUID
}

type UpdateUserParams struct {
	FullName  *string
	Role      *string
	IsActive  *bool
	AIEnabled *bool
}

type TemporaryPasswordResult struct {
	User              *auth.User `json:"user"`
	TemporaryPassword string     `json:"temporary_password"`
	EmailSent         bool       `json:"email_sent"`
	SMTPConfigured    bool       `json:"smtp_configured"`
}
