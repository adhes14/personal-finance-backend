package admin

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/adhes14/personal-finance-backend/internal/auth"
)

var (
	ErrNotFound            = errors.New("not found")
	ErrEmailExists         = errors.New("email already exists")
	ErrRequestNotPending   = errors.New("access request is not pending")
	ErrCannotModifySelf    = errors.New("cannot perform this action on your own account")
)

const userSelectCols = `id, email, full_name, password_hash, base_currency, role, is_active, must_change_password, ai_enabled, token_version, last_login_at, last_seen_at, created_at, updated_at`

type Repository struct {
	pool *pgxpool.Pool
}

func NewRepository(pool *pgxpool.Pool) *Repository {
	return &Repository{pool: pool}
}

func scanUser(row pgx.Row) (*auth.User, error) {
	var u auth.User
	err := row.Scan(
		&u.ID,
		&u.Email,
		&u.FullName,
		&u.PasswordHash,
		&u.BaseCurrency,
		&u.Role,
		&u.IsActive,
		&u.MustChangePassword,
		&u.AIEnabled,
		&u.TokenVersion,
		&u.LastLoginAt,
		&u.LastSeenAt,
		&u.CreatedAt,
		&u.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	return &u, nil
}

func (r *Repository) GetDashboard(ctx context.Context) (*DashboardData, error) {
	var kpis DashboardKPIs
	err := r.pool.QueryRow(ctx, `
		SELECT
			COUNT(*) AS total_users,
			COUNT(*) FILTER (WHERE is_active = TRUE) AS active_users,
			COUNT(*) FILTER (WHERE is_active = FALSE) AS inactive_users,
			COUNT(*) FILTER (WHERE role = 'admin') AS admin_users,
			COUNT(*) FILTER (WHERE ai_enabled = TRUE) AS ai_enabled_users,
			COUNT(*) FILTER (WHERE must_change_password = TRUE AND is_active = TRUE) AS pending_password_change,
			(SELECT COUNT(*) FROM access_requests WHERE status = 'pending') AS pending_access_requests,
			COUNT(*) FILTER (WHERE COALESCE(last_seen_at, last_login_at) >= NOW() - INTERVAL '7 days') AS active_last_7_days,
			COUNT(*) FILTER (WHERE COALESCE(last_seen_at, last_login_at) >= NOW() - INTERVAL '30 days') AS active_last_30_days
		FROM users
	`).Scan(
		&kpis.TotalUsers,
		&kpis.ActiveUsers,
		&kpis.InactiveUsers,
		&kpis.AdminUsers,
		&kpis.AIEnabledUsers,
		&kpis.PendingPasswordChange,
		&kpis.PendingAccessRequests,
		&kpis.ActiveLast7Days,
		&kpis.ActiveLast30Days,
	)
	if err != nil {
		return nil, fmt.Errorf("query dashboard kpis: %w", err)
	}

	growthRows, err := r.pool.Query(ctx, `
		WITH months AS (
			SELECT generate_series(
				date_trunc('month', NOW() AT TIME ZONE 'UTC') - INTERVAL '5 months',
				date_trunc('month', NOW() AT TIME ZONE 'UTC'),
				INTERVAL '1 month'
			) AS month_start
		),
		new_users AS (
			SELECT date_trunc('month', created_at AT TIME ZONE 'UTC') AS month_start, COUNT(*) AS cnt
			FROM users
			WHERE created_at >= date_trunc('month', NOW() AT TIME ZONE 'UTC') - INTERVAL '5 months'
			GROUP BY 1
		),
		approved_reqs AS (
			SELECT date_trunc('month', reviewed_at AT TIME ZONE 'UTC') AS month_start, COUNT(*) AS cnt
			FROM access_requests
			WHERE status = 'approved'
			  AND reviewed_at IS NOT NULL
			  AND reviewed_at >= date_trunc('month', NOW() AT TIME ZONE 'UTC') - INTERVAL '5 months'
			GROUP BY 1
		)
		SELECT
			to_char(m.month_start, 'YYYY-MM') AS month_key,
			COALESCE(nu.cnt, 0) AS new_users,
			COALESCE(ar.cnt, 0) AS approved_requests
		FROM months m
		LEFT JOIN new_users nu ON nu.month_start = m.month_start
		LEFT JOIN approved_reqs ar ON ar.month_start = m.month_start
		ORDER BY m.month_start ASC
	`)
	if err != nil {
		return nil, fmt.Errorf("query monthly growth: %w", err)
	}
	defer growthRows.Close()

	growth := make([]MonthlyGrowthPoint, 0, 6)
	for growthRows.Next() {
		var pt MonthlyGrowthPoint
		if err := growthRows.Scan(&pt.Month, &pt.NewUsers, &pt.ApprovedRequests); err != nil {
			return nil, fmt.Errorf("scan monthly growth row: %w", err)
		}
		growth = append(growth, pt)
	}
	if err := growthRows.Err(); err != nil {
		return nil, fmt.Errorf("iterate monthly growth rows: %w", err)
	}

	recentRows, err := r.pool.Query(ctx, `
		SELECT `+userSelectCols+`
		FROM users
		ORDER BY COALESCE(last_seen_at, last_login_at, created_at) DESC, created_at DESC
		LIMIT 15
	`)
	if err != nil {
		return nil, fmt.Errorf("query recent activity: %w", err)
	}
	defer recentRows.Close()

	recent := make([]auth.User, 0, 15)
	for recentRows.Next() {
		u, err := scanUser(recentRows)
		if err != nil {
			return nil, fmt.Errorf("scan recent activity user: %w", err)
		}
		recent = append(recent, *u)
	}
	if err := recentRows.Err(); err != nil {
		return nil, fmt.Errorf("iterate recent activity rows: %w", err)
	}

	return &DashboardData{
		KPIs:           kpis,
		MonthlyGrowth:  growth,
		RecentActivity: recent,
	}, nil
}

func (r *Repository) ListAccessRequests(ctx context.Context, status string) ([]AccessRequestListItem, error) {
	status = strings.ToLower(strings.TrimSpace(status))
	var rows pgx.Rows
	var err error

	baseQuery := `
		SELECT
			ar.id, ar.email, ar.full_name, ar.base_currency, ar.locale, ar.note, ar.status,
			ar.reviewed_by, reviewer.email, ar.reviewed_at, ar.rejection_reason, ar.created_user_id,
			ar.created_at, ar.updated_at
		FROM access_requests ar
		LEFT JOIN users reviewer ON reviewer.id = ar.reviewed_by
	`

	if status == "" || status == "all" {
		rows, err = r.pool.Query(ctx, baseQuery+` ORDER BY CASE WHEN ar.status = 'pending' THEN 0 ELSE 1 END, ar.created_at DESC`)
	} else {
		rows, err = r.pool.Query(ctx, baseQuery+` WHERE ar.status = $1 ORDER BY ar.created_at DESC`, status)
	}
	if err != nil {
		return nil, fmt.Errorf("list access requests: %w", err)
	}
	defer rows.Close()

	items := make([]AccessRequestListItem, 0)
	for rows.Next() {
		var item AccessRequestListItem
		if err := rows.Scan(
			&item.ID, &item.Email, &item.FullName, &item.BaseCurrency, &item.Locale, &item.Note, &item.Status,
			&item.ReviewedBy, &item.ReviewedByEmail, &item.ReviewedAt, &item.RejectionReason, &item.CreatedUserID,
			&item.CreatedAt, &item.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan access request: %w", err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate access requests: %w", err)
	}
	return items, nil
}

func (r *Repository) ApproveAccessRequest(
	ctx context.Context,
	requestID uuid.UUID,
	reviewerID uuid.UUID,
	passwordHash string,
	role string,
) (*auth.User, *AccessRequestListItem, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("begin approve request tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var req AccessRequestListItem
	err = tx.QueryRow(ctx, `
		SELECT id, email, full_name, base_currency, locale, note, status, created_at, updated_at
		FROM access_requests
		WHERE id = $1
		FOR UPDATE
	`, requestID).Scan(
		&req.ID, &req.Email, &req.FullName, &req.BaseCurrency, &req.Locale, &req.Note, &req.Status, &req.CreatedAt, &req.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil, ErrNotFound
		}
		return nil, nil, fmt.Errorf("lock access request: %w", err)
	}
	if req.Status != "pending" {
		return nil, nil, ErrRequestNotPending
	}

	userID := uuid.New()
	u, err := scanUser(tx.QueryRow(ctx, `
		INSERT INTO users (id, email, full_name, password_hash, base_currency, role, is_active, must_change_password, created_by, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, TRUE, TRUE, $7, NOW(), NOW())
		RETURNING `+userSelectCols,
		userID, strings.ToLower(req.Email), req.FullName, passwordHash, req.BaseCurrency, role, reviewerID,
	))
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return nil, nil, ErrEmailExists
		}
		return nil, nil, fmt.Errorf("insert approved user: %w", err)
	}

	if err := auth.SeedDefaultCategoriesForLocale(ctx, tx, u.ID, u.CreatedAt.UTC(), req.Locale); err != nil {
		return nil, nil, err
	}

	now := time.Now().UTC()
	if _, err := tx.Exec(ctx, `
		UPDATE access_requests
		SET status = 'approved',
		    reviewed_by = $2,
		    reviewed_at = $3,
		    created_user_id = $4,
		    updated_at = $3
		WHERE id = $1
	`, requestID, reviewerID, now, u.ID); err != nil {
		return nil, nil, fmt.Errorf("mark access request approved: %w", err)
	}

	req.Status = "approved"
	req.ReviewedBy = &reviewerID
	req.ReviewedAt = &now
	req.CreatedUserID = &u.ID
	req.UpdatedAt = now

	if err := tx.Commit(ctx); err != nil {
		return nil, nil, fmt.Errorf("commit approve request tx: %w", err)
	}
	return u, &req, nil
}

func (r *Repository) RejectAccessRequest(
	ctx context.Context,
	requestID uuid.UUID,
	reviewerID uuid.UUID,
	reason string,
) (*AccessRequestListItem, error) {
	var item AccessRequestListItem
	err := r.pool.QueryRow(ctx, `
		UPDATE access_requests
		SET status = 'rejected',
		    reviewed_by = $2,
		    reviewed_at = NOW(),
		    rejection_reason = $3,
		    updated_at = NOW()
		WHERE id = $1 AND status = 'pending'
		RETURNING id, email, full_name, base_currency, locale, note, status, reviewed_by, reviewed_at, rejection_reason, created_user_id, created_at, updated_at
	`, requestID, reviewerID, reason).Scan(
		&item.ID, &item.Email, &item.FullName, &item.BaseCurrency, &item.Locale, &item.Note, &item.Status,
		&item.ReviewedBy, &item.ReviewedAt, &item.RejectionReason, &item.CreatedUserID,
		&item.CreatedAt, &item.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			var exists bool
			if checkErr := r.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM access_requests WHERE id = $1)`, requestID).Scan(&exists); checkErr == nil && exists {
				return nil, ErrRequestNotPending
			}
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("reject access request: %w", err)
	}
	return &item, nil
}

func (r *Repository) ListUsers(ctx context.Context, filter UserFilter) ([]auth.User, error) {
	var conditions []string
	var args []any

	if q := strings.TrimSpace(filter.Query); q != "" {
		args = append(args, "%"+q+"%")
		conditions = append(conditions, fmt.Sprintf("(email ILIKE $%d OR full_name ILIKE $%d)", len(args), len(args)))
	}

	switch strings.ToLower(strings.TrimSpace(filter.Status)) {
	case "active":
		conditions = append(conditions, "is_active = TRUE")
	case "inactive":
		conditions = append(conditions, "is_active = FALSE")
	case "pending_password":
		conditions = append(conditions, "is_active = TRUE AND must_change_password = TRUE")
	}

	switch strings.ToLower(strings.TrimSpace(filter.Role)) {
	case "admin":
		conditions = append(conditions, "role = 'admin'")
	case "user":
		conditions = append(conditions, "role = 'user'")
	}

	query := `SELECT ` + userSelectCols + ` FROM users`
	if len(conditions) > 0 {
		query += ` WHERE ` + strings.Join(conditions, " AND ")
	}
	query += ` ORDER BY created_at DESC`

	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list users: %w", err)
	}
	defer rows.Close()

	users := make([]auth.User, 0)
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, fmt.Errorf("scan user: %w", err)
		}
		users = append(users, *u)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate users: %w", err)
	}
	return users, nil
}

func (r *Repository) CreateUser(ctx context.Context, p CreateUserParams) (*auth.User, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin admin create user tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	u, err := scanUser(tx.QueryRow(ctx, `
		INSERT INTO users (id, email, full_name, password_hash, base_currency, role, is_active, must_change_password, created_by, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, TRUE, TRUE, $7, NOW(), NOW())
		RETURNING `+userSelectCols,
		uuid.New(), p.Email, p.FullName, p.PasswordHash, p.BaseCurrency, p.Role, p.CreatedBy,
	))
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return nil, ErrEmailExists
		}
		return nil, fmt.Errorf("insert admin user: %w", err)
	}

	if err := auth.SeedDefaultCategoriesForLocale(ctx, tx, u.ID, u.CreatedAt.UTC(), p.Locale); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit admin create user tx: %w", err)
	}
	return u, nil
}

func (r *Repository) UpdateUser(ctx context.Context, targetID uuid.UUID, p UpdateUserParams) (*auth.User, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin update user tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var setClauses []string
	args := []any{targetID}

	if p.FullName != nil {
		args = append(args, *p.FullName)
		setClauses = append(setClauses, fmt.Sprintf("full_name = $%d", len(args)))
	}
	if p.Role != nil {
		args = append(args, *p.Role)
		setClauses = append(setClauses, fmt.Sprintf("role = $%d", len(args)))
	}
	if p.IsActive != nil {
		args = append(args, *p.IsActive)
		setClauses = append(setClauses, fmt.Sprintf("is_active = $%d", len(args)))
	}
	if p.AIEnabled != nil {
		args = append(args, *p.AIEnabled)
		setClauses = append(setClauses, fmt.Sprintf("ai_enabled = $%d", len(args)))
	}

	if len(setClauses) == 0 {
		u, err := scanUser(tx.QueryRow(ctx, `SELECT `+userSelectCols+` FROM users WHERE id = $1`, targetID))
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, ErrNotFound
			}
			return nil, fmt.Errorf("load user: %w", err)
		}
		return u, nil
	}

	setClauses = append(setClauses, "updated_at = NOW()")
	query := `UPDATE users SET ` + strings.Join(setClauses, ", ") + ` WHERE id = $1 RETURNING ` + userSelectCols

	u, err := scanUser(tx.QueryRow(ctx, query, args...))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("update user: %w", err)
	}

	// Revoke all refresh tokens immediately if deactivated.
	if p.IsActive != nil && !*p.IsActive {
		if _, err := tx.Exec(ctx, `
			UPDATE refresh_tokens
			SET revoked_at = NOW()
			WHERE user_id = $1 AND revoked_at IS NULL
		`, targetID); err != nil {
			return nil, fmt.Errorf("revoke sessions for deactivated user: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit update user tx: %w", err)
	}
	return u, nil
}

func (r *Repository) ResetUserPassword(ctx context.Context, targetID uuid.UUID, newPasswordHash string) (*auth.User, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin admin reset password tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	u, err := scanUser(tx.QueryRow(ctx, `
		UPDATE users
		SET password_hash = $2,
		    must_change_password = TRUE,
		    token_version = token_version + 1,
		    updated_at = NOW()
		WHERE id = $1
		RETURNING `+userSelectCols,
		targetID, newPasswordHash,
	))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("reset user password: %w", err)
	}

	if _, err := tx.Exec(ctx, `
		UPDATE refresh_tokens
		SET revoked_at = NOW()
		WHERE user_id = $1 AND revoked_at IS NULL
	`, targetID); err != nil {
		return nil, fmt.Errorf("revoke refresh tokens on admin reset: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit admin reset password tx: %w", err)
	}
	return u, nil
}
