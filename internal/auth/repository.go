package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrEmailExists               = errors.New("email already exists")
	ErrPendingRequestExists      = errors.New("pending access request already exists")
	ErrAccountDeactivated        = errors.New("account is deactivated")
	ErrNotFound                  = errors.New("not found")
	ErrInvalidRefreshToken       = errors.New("invalid refresh token")
	ErrTokenReused               = errors.New("refresh token already revoked")
	ErrInvalidResetToken         = errors.New("invalid or expired password reset token")
)

const (
	RoleUser  = "user"
	RoleAdmin = "admin"
)

type User struct {
	ID                 uuid.UUID  `json:"id"`
	Email              string     `json:"email"`
	FullName           string     `json:"full_name"`
	PasswordHash       string     `json:"-"`
	BaseCurrency       string     `json:"base_currency"`
	Role               string     `json:"role"`
	IsActive           bool       `json:"is_active"`
	MustChangePassword bool       `json:"must_change_password"`
	AIEnabled          bool       `json:"ai_enabled"`
	TokenVersion       int        `json:"-"`
	LastLoginAt        *time.Time `json:"last_login_at"`
	LastSeenAt         *time.Time `json:"last_seen_at"`
	CreatedAt          time.Time  `json:"created_at"`
	UpdatedAt          time.Time  `json:"updated_at"`
}

type AuthState struct {
	ID                 uuid.UUID
	Role               string
	IsActive           bool
	MustChangePassword bool
	AIEnabled          bool
	TokenVersion       int
}

type AccessRequest struct {
	ID              uuid.UUID  `json:"id"`
	Email           string     `json:"email"`
	FullName        string     `json:"full_name"`
	BaseCurrency    string     `json:"base_currency"`
	Locale          string     `json:"locale"`
	Note            string     `json:"note"`
	Status          string     `json:"status"`
	ReviewedBy      *uuid.UUID `json:"reviewed_by,omitempty"`
	ReviewedAt      *time.Time `json:"reviewed_at,omitempty"`
	RejectionReason string     `json:"rejection_reason,omitempty"`
	CreatedUserID   *uuid.UUID `json:"created_user_id,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

const userSelectCols = `id, email, full_name, password_hash, base_currency, role, is_active, must_change_password, ai_enabled, token_version, last_login_at, last_seen_at, created_at, updated_at`

func scanUser(row pgx.Row) (*User, error) {
	var u User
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

type RefreshToken struct {
	ID        uuid.UUID
	UserID    uuid.UUID
	TokenHash string
	ExpiresAt time.Time
	RevokedAt *time.Time
	CreatedAt time.Time
}

type Repository struct {
	pool *pgxpool.Pool
}

func NewRepository(pool *pgxpool.Pool) *Repository {
	return &Repository{pool: pool}
}

func (r *Repository) CreateUser(ctx context.Context, email, passwordHash, baseCurrency string) (*User, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin create user tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	id := uuid.New()
	u, err := scanUser(tx.QueryRow(ctx, `
		INSERT INTO users (id, email, full_name, password_hash, base_currency, role, is_active, must_change_password, created_at, updated_at)
		VALUES ($1, $2, '', $3, $4, 'user', TRUE, FALSE, NOW(), NOW())
		RETURNING `+userSelectCols,
		id, email, passwordHash, baseCurrency,
	))
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return nil, ErrEmailExists
		}
		return nil, fmt.Errorf("insert user: %w", err)
	}

	if err := seedDefaultCategories(ctx, tx, u.ID, u.CreatedAt.UTC(), "en"); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit create user tx: %w", err)
	}

	return u, nil
}

func (r *Repository) CreateAccessRequest(ctx context.Context, email, fullName, baseCurrency, locale, note string) (*AccessRequest, error) {
	var userExists bool
	if err := r.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE LOWER(email) = LOWER($1))`, email).Scan(&userExists); err != nil {
		return nil, fmt.Errorf("check existing user email: %w", err)
	}
	if userExists {
		return nil, ErrEmailExists
	}

	normalizedLocale := NormalizeLocale(locale)
	var req AccessRequest
	err := r.pool.QueryRow(ctx, `
		INSERT INTO access_requests (id, email, full_name, base_currency, locale, note, status, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, 'pending', NOW(), NOW())
		RETURNING id, email, full_name, base_currency, locale, note, status, reviewed_by, reviewed_at, rejection_reason, created_user_id, created_at, updated_at
	`, uuid.New(), email, fullName, baseCurrency, normalizedLocale, note).Scan(
		&req.ID, &req.Email, &req.FullName, &req.BaseCurrency, &req.Locale, &req.Note, &req.Status,
		&req.ReviewedBy, &req.ReviewedAt, &req.RejectionReason, &req.CreatedUserID,
		&req.CreatedAt, &req.UpdatedAt,
	)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return nil, ErrPendingRequestExists
		}
		return nil, fmt.Errorf("insert access request: %w", err)
	}
	return &req, nil
}

func (r *Repository) GetUserAuthState(ctx context.Context, userID uuid.UUID) (*AuthState, error) {
	var s AuthState
	err := r.pool.QueryRow(ctx, `
		SELECT id, role, is_active, must_change_password, ai_enabled, token_version
		FROM users
		WHERE id = $1
	`, userID).Scan(&s.ID, &s.Role, &s.IsActive, &s.MustChangePassword, &s.AIEnabled, &s.TokenVersion)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("get user auth state: %w", err)
	}
	return &s, nil
}

func (r *Repository) TouchUserLogin(ctx context.Context, userID uuid.UUID) error {
	_, err := r.pool.Exec(ctx, `
		UPDATE users
		SET last_login_at = NOW(), last_seen_at = NOW()
		WHERE id = $1
	`, userID)
	if err != nil {
		return fmt.Errorf("touch user login: %w", err)
	}
	return nil
}

func (r *Repository) TouchUserSeen(ctx context.Context, userID uuid.UUID) error {
	_, err := r.pool.Exec(ctx, `
		UPDATE users
		SET last_seen_at = NOW()
		WHERE id = $1
		  AND (last_seen_at IS NULL OR last_seen_at < NOW() - INTERVAL '5 minutes')
	`, userID)
	if err != nil {
		return fmt.Errorf("touch user seen: %w", err)
	}
	return nil
}

func (r *Repository) UpdateUserBaseCurrency(ctx context.Context, userID uuid.UUID, baseCurrency string) (*User, error) {
	u, err := scanUser(r.pool.QueryRow(ctx, `
		UPDATE users
		SET base_currency = $2, updated_at = NOW()
		WHERE id = $1
		RETURNING `+userSelectCols,
		userID, baseCurrency,
	))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("update user base currency: %w", err)
	}
	return u, nil
}

func (r *Repository) ChangePassword(ctx context.Context, userID uuid.UUID, newPasswordHash string) (*User, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin change password tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	u, err := scanUser(tx.QueryRow(ctx, `
		UPDATE users
		SET password_hash = $2,
		    must_change_password = FALSE,
		    token_version = token_version + 1,
		    updated_at = NOW()
		WHERE id = $1 AND is_active = TRUE
		RETURNING `+userSelectCols,
		userID, newPasswordHash,
	))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("update user password: %w", err)
	}

	if _, err := tx.Exec(ctx, `
		UPDATE refresh_tokens
		SET revoked_at = NOW()
		WHERE user_id = $1 AND revoked_at IS NULL
	`, userID); err != nil {
		return nil, fmt.Errorf("revoke refresh tokens on password change: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit change password tx: %w", err)
	}
	return u, nil
}

func (r *Repository) GetUserByEmail(ctx context.Context, email string) (*User, error) {
	u, err := scanUser(r.pool.QueryRow(ctx, `
		SELECT `+userSelectCols+`
		FROM users
		WHERE LOWER(email) = LOWER($1)
	`, email))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("get user by email: %w", err)
	}
	return u, nil
}

func (r *Repository) GetUserByID(ctx context.Context, userID uuid.UUID) (*User, error) {
	u, err := scanUser(r.pool.QueryRow(ctx, `
		SELECT `+userSelectCols+`
		FROM users
		WHERE id = $1
	`, userID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("get user by id: %w", err)
	}
	return u, nil
}

func (r *Repository) CreateRefreshToken(ctx context.Context, userID uuid.UUID, rawToken string, expiresAt time.Time) error {
	_, err := r.pool.Exec(ctx, `
		INSERT INTO refresh_tokens (id, user_id, token_hash, expires_at, created_at)
		VALUES ($1, $2, $3, $4, NOW())
	`, uuid.New(), userID, hashToken(rawToken), expiresAt)
	if err != nil {
		return fmt.Errorf("insert refresh token: %w", err)
	}
	return nil
}

// RotateRefreshToken atomically verifies an existing refresh token, detects token reuse,
// checks that the account is active, revokes the old token, and inserts a replacement refresh token.
func (r *Repository) RotateRefreshToken(ctx context.Context, oldRawToken, newRawToken string, newExpiresAt time.Time) (*User, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin rotate tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var rt RefreshToken
	err = tx.QueryRow(ctx, `
		SELECT id, user_id, token_hash, expires_at, revoked_at, created_at
		FROM refresh_tokens
		WHERE token_hash = $1
		FOR UPDATE
	`, hashToken(oldRawToken)).Scan(&rt.ID, &rt.UserID, &rt.TokenHash, &rt.ExpiresAt, &rt.RevokedAt, &rt.CreatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("refresh token hash not found: %w", ErrInvalidRefreshToken)
		}
		return nil, fmt.Errorf("query refresh token: %w", err)
	}

	if rt.RevokedAt != nil {
		// Reuse of a revoked token: revoke all active sessions for this user and commit.
		if _, err := tx.Exec(ctx, `
			UPDATE refresh_tokens
			SET revoked_at = NOW()
			WHERE user_id = $1 AND revoked_at IS NULL
		`, rt.UserID); err != nil {
			return nil, fmt.Errorf("revoke all user sessions: %w", err)
		}
		if err := tx.Commit(ctx); err != nil {
			return nil, fmt.Errorf("commit reuse revocation: %w", err)
		}
		return nil, fmt.Errorf("token_id=%s user_id=%s revoked_at=%s: %w", rt.ID, rt.UserID, rt.RevokedAt.UTC().Format(time.RFC3339), ErrTokenReused)
	}

	if time.Now().UTC().After(rt.ExpiresAt) {
		return nil, fmt.Errorf("token_id=%s expired_at=%s: %w", rt.ID, rt.ExpiresAt.UTC().Format(time.RFC3339), ErrInvalidRefreshToken)
	}

	u, err := scanUser(tx.QueryRow(ctx, `
		SELECT `+userSelectCols+`
		FROM users
		WHERE id = $1
	`, rt.UserID))
	if err != nil {
		return nil, fmt.Errorf("load user for refresh: %w", err)
	}
	if !u.IsActive {
		if _, err := tx.Exec(ctx, `
			UPDATE refresh_tokens
			SET revoked_at = NOW()
			WHERE user_id = $1 AND revoked_at IS NULL
		`, rt.UserID); err != nil {
			return nil, fmt.Errorf("revoke deactivated user sessions: %w", err)
		}
		if err := tx.Commit(ctx); err != nil {
			return nil, fmt.Errorf("commit deactivated revocation: %w", err)
		}
		return nil, ErrAccountDeactivated
	}

	if _, err := tx.Exec(ctx, `UPDATE refresh_tokens SET revoked_at = NOW() WHERE id = $1`, rt.ID); err != nil {
		return nil, fmt.Errorf("revoke old refresh token: %w", err)
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO refresh_tokens (id, user_id, token_hash, expires_at, created_at)
		VALUES ($1, $2, $3, $4, NOW())
	`, uuid.New(), rt.UserID, hashToken(newRawToken), newExpiresAt); err != nil {
		return nil, fmt.Errorf("insert rotated refresh token: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit rotate tx: %w", err)
	}

	return u, nil
}

func (r *Repository) RevokeRefreshToken(ctx context.Context, rawToken string) error {
	_, err := r.pool.Exec(ctx, `
		UPDATE refresh_tokens
		SET revoked_at = NOW()
		WHERE token_hash = $1 AND revoked_at IS NULL
	`, hashToken(rawToken))
	if err != nil {
		return fmt.Errorf("revoke refresh token: %w", err)
	}
	return nil
}

func (r *Repository) CreatePasswordResetToken(ctx context.Context, userID uuid.UUID, rawToken string, expiresAt time.Time) error {
	_, err := r.pool.Exec(ctx, `
		INSERT INTO password_reset_tokens (id, user_id, token_hash, expires_at, created_at)
		VALUES ($1, $2, $3, $4, NOW())
	`, uuid.New(), userID, hashToken(rawToken), expiresAt)
	if err != nil {
		return fmt.Errorf("insert password reset token: %w", err)
	}
	return nil
}

// ConsumePasswordResetToken atomically verifies and consumes a single-use reset token,
// updates the user's password hash, clears must_change_password, and revokes all active refresh tokens.
func (r *Repository) ConsumePasswordResetToken(ctx context.Context, rawToken, newPasswordHash string) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin reset tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var tokenID uuid.UUID
	var userID uuid.UUID
	var expiresAt time.Time
	var usedAt *time.Time

	err = tx.QueryRow(ctx, `
		SELECT id, user_id, expires_at, used_at
		FROM password_reset_tokens
		WHERE token_hash = $1
		FOR UPDATE
	`, hashToken(rawToken)).Scan(&tokenID, &userID, &expiresAt, &usedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrInvalidResetToken
		}
		return fmt.Errorf("query reset token: %w", err)
	}

	if usedAt != nil || time.Now().UTC().After(expiresAt) {
		return ErrInvalidResetToken
	}

	var isActive bool
	if err := tx.QueryRow(ctx, `SELECT is_active FROM users WHERE id = $1`, userID).Scan(&isActive); err != nil {
		return fmt.Errorf("check user active status: %w", err)
	}
	if !isActive {
		return ErrAccountDeactivated
	}

	if _, err := tx.Exec(ctx, `UPDATE password_reset_tokens SET used_at = NOW() WHERE id = $1`, tokenID); err != nil {
		return fmt.Errorf("mark reset token used: %w", err)
	}

	if _, err := tx.Exec(ctx, `
		UPDATE users
		SET password_hash = $2,
		    must_change_password = FALSE,
		    token_version = token_version + 1,
		    updated_at = NOW()
		WHERE id = $1
	`, userID, newPasswordHash); err != nil {
		return fmt.Errorf("update user password: %w", err)
	}

	if _, err := tx.Exec(ctx, `
		UPDATE refresh_tokens
		SET revoked_at = NOW()
		WHERE user_id = $1 AND revoked_at IS NULL
	`, userID); err != nil {
		return fmt.Errorf("revoke user refresh tokens: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit reset tx: %w", err)
	}
	return nil
}

func generateOpaqueToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate random token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func hashToken(rawToken string) string {
	sum := sha256.Sum256([]byte(rawToken))
	return hex.EncodeToString(sum[:])
}
