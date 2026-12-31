package auth

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/mail"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/adhes14/personal-finance-backend/internal/httpx"
)

const RefreshCookieName = "pf_refresh_token"

// AIQuotaReader reports a user's remaining daily AI quota without consuming it.
type AIQuotaReader interface {
	RemainingToday(userID uuid.UUID) (remaining int, dailyLimit int)
}

// AIStatus describes server-level AI availability and per-user daily quota.
type AIStatus struct {
	Configured     bool   `json:"configured"`
	Reason         string `json:"reason,omitempty"` // "" | "server_not_configured" | "daily_limit_reached"
	RemainingToday *int   `json:"remaining_today,omitempty"`
	DailyLimit     *int   `json:"daily_limit,omitempty"`
}

type Handler struct {
	repo                  *Repository
	tokens                *TokenManager
	mailer                Mailer
	refreshTokenTTL       time.Duration
	passwordResetTokenTTL time.Duration
	cookieSecure          bool
	cookieSameSite        http.SameSite
	appPublicURL          string
	aiConfigured          bool
	aiLimiter             AIQuotaReader
}

// SetAIConfigured records whether the server has an AI provider API key configured.
func (h *Handler) SetAIConfigured(configured bool) {
	h.aiConfigured = configured
}

// SetAILimiter attaches an optional quota reader so auth endpoints can expose remaining daily AI requests.
func (h *Handler) SetAILimiter(limiter AIQuotaReader) {
	h.aiLimiter = limiter
}

func (h *Handler) buildAIStatus(userID uuid.UUID) AIStatus {
	if !h.aiConfigured {
		return AIStatus{
			Configured: false,
			Reason:     "server_not_configured",
		}
	}
	status := AIStatus{Configured: true}
	if h.aiLimiter != nil {
		rem, limit := h.aiLimiter.RemainingToday(userID)
		status.RemainingToday = &rem
		status.DailyLimit = &limit
		if rem <= 0 {
			status.Reason = "daily_limit_reached"
		}
	}
	return status
}

func NewHandler(
	repo *Repository,
	tokens *TokenManager,
	mailer Mailer,
	refreshTokenTTL time.Duration,
	passwordResetTokenTTL time.Duration,
	cookieSecure bool,
	cookieSameSite http.SameSite,
	appPublicURL string,
) *Handler {
	return &Handler{
		repo:                  repo,
		tokens:                tokens,
		mailer:                mailer,
		refreshTokenTTL:       refreshTokenTTL,
		passwordResetTokenTTL: passwordResetTokenTTL,
		cookieSecure:          cookieSecure,
		cookieSameSite:        cookieSameSite,
		appPublicURL:          strings.TrimRight(appPublicURL, "/"),
	}
}

type accessRequestBody struct {
	Email        string `json:"email"`
	FullName     string `json:"full_name"`
	BaseCurrency string `json:"base_currency"`
	Locale       string `json:"locale"`
	Note         string `json:"note"`
}

type changePasswordBody struct {
	CurrentPassword string `json:"current_password"`
	NewPassword     string `json:"new_password"`
}

type loginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

type refreshTokenRequest struct {
	RefreshToken string `json:"refresh_token"`
}

type passwordResetRequestBody struct {
	Email string `json:"email"`
}

type passwordResetConfirmBody struct {
	Token       string `json:"token"`
	NewPassword string `json:"new_password"`
}

type authResponse struct {
	AccessToken  string   `json:"access_token"`
	RefreshToken string   `json:"refresh_token,omitempty"`
	User         *User    `json:"user"`
	AIConfigured bool     `json:"ai_configured"`
	AIStatus     AIStatus `json:"ai_status"`
}

func (h *Handler) Register(w http.ResponseWriter, r *http.Request) {
	httpx.WriteError(
		w,
		r,
		http.StatusForbidden,
		"public registration is disabled; please request access",
		errors.New("public register endpoint disabled"),
	)
}

func (h *Handler) RequestAccess(w http.ResponseWriter, r *http.Request) {
	var req accessRequestBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "invalid request body", err)
		return
	}

	email := strings.ToLower(strings.TrimSpace(req.Email))
	if _, err := mail.ParseAddress(email); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "invalid email address", err)
		return
	}

	fullName := strings.TrimSpace(req.FullName)
	if len(fullName) < 2 || len(fullName) > 120 {
		httpx.WriteError(w, r, http.StatusBadRequest, "full name must be between 2 and 120 characters", errors.New("invalid full_name length"))
		return
	}

	baseCurrency := strings.ToUpper(strings.TrimSpace(req.BaseCurrency))
	if baseCurrency == "" {
		baseCurrency = "USD"
	}
	if !isValidCurrencyCode(baseCurrency) {
		httpx.WriteError(w, r, http.StatusBadRequest, "base currency must be 2 to 10 characters (A-Z, 0-9, -, _)", errors.New("invalid base_currency format"))
		return
	}

	note := strings.TrimSpace(req.Note)
	if len(note) > 500 {
		httpx.WriteError(w, r, http.StatusBadRequest, "note must be 500 characters or fewer", errors.New("note exceeds max length"))
		return
	}

	locale := NormalizeLocale(req.Locale)
	created, err := h.repo.CreateAccessRequest(r.Context(), email, fullName, baseCurrency, locale, note)
	if err != nil {
		if errors.Is(err, ErrEmailExists) {
			httpx.WriteError(w, r, http.StatusConflict, "an account with this email already exists", err)
			return
		}
		if errors.Is(err, ErrPendingRequestExists) {
			httpx.WriteError(w, r, http.StatusConflict, "a pending access request already exists for this email", err)
			return
		}
		httpx.WriteError(w, r, http.StatusInternalServerError, "could not submit access request", err)
		return
	}

	httpx.WriteJSON(w, http.StatusCreated, map[string]any{
		"message": "Your access request has been submitted. An administrator will review it.",
		"request": created,
	})
}

func (h *Handler) Login(w http.ResponseWriter, r *http.Request) {
	var req loginRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "invalid request body", err)
		return
	}

	email := strings.ToLower(strings.TrimSpace(req.Email))
	user, err := h.repo.GetUserByEmail(r.Context(), email)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			httpx.WriteError(w, r, http.StatusUnauthorized, "invalid email or password", errors.New("user email not found"))
			return
		}
		httpx.WriteError(w, r, http.StatusInternalServerError, "authentication error", err)
		return
	}

	ok, err := VerifyPassword(req.Password, user.PasswordHash)
	if err != nil || !ok {
		reason := err
		if reason == nil {
			reason = errors.New("password verification mismatch")
		}
		httpx.WriteError(w, r, http.StatusUnauthorized, "invalid email or password", reason)
		return
	}

	if !user.IsActive {
		httpx.WriteError(w, r, http.StatusForbidden, "account is deactivated", ErrAccountDeactivated)
		return
	}

	if err := h.repo.TouchUserLogin(r.Context(), user.ID); err != nil {
		slog.Warn("failed to update last_login_at", "user_id", user.ID.String(), "reason", err.Error())
	} else {
		now := time.Now().UTC()
		user.LastLoginAt = &now
		user.LastSeenAt = &now
	}

	h.issueSessionResponse(w, r, http.StatusOK, user)
}

func (h *Handler) Refresh(w http.ResponseWriter, r *http.Request) {
	rawRefresh, source, err := h.extractRefreshToken(w, r)
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "invalid request body", err)
		return
	}
	if rawRefresh == "" {
		httpx.WriteError(w, r, http.StatusUnauthorized, "missing refresh token", errors.New("no refresh token in cookie or request body"))
		return
	}

	newRawRefresh, err := generateOpaqueToken()
	if err != nil {
		httpx.WriteError(w, r, http.StatusInternalServerError, "could not refresh session", err)
		return
	}

	newExpires := time.Now().UTC().Add(h.refreshTokenTTL)
	user, err := h.repo.RotateRefreshToken(r.Context(), rawRefresh, newRawRefresh, newExpires)
	if err != nil {
		if errors.Is(err, ErrAccountDeactivated) {
			h.clearRefreshCookie(w)
			httpx.WriteError(w, r, http.StatusForbidden, "account is deactivated", err)
			return
		}
		if errors.Is(err, ErrTokenReused) || errors.Is(err, ErrInvalidRefreshToken) {
			h.clearRefreshCookie(w)
			httpx.WriteError(w, r, http.StatusUnauthorized, "invalid or expired refresh token", err)
			return
		}
		httpx.WriteError(w, r, http.StatusInternalServerError, "could not refresh session", err)
		return
	}

	accessToken, _, err := h.tokens.IssueAccessToken(user.ID, user.Email, user.TokenVersion)
	if err != nil {
		httpx.WriteError(w, r, http.StatusInternalServerError, "could not refresh session", err)
		return
	}

	slog.Info("refresh token rotated", "user_id", user.ID.String(), "source", source)
	h.setRefreshCookie(w, newRawRefresh, newExpires)
	httpx.WriteJSON(w, http.StatusOK, authResponse{
		AccessToken:  accessToken,
		RefreshToken: newRawRefresh,
		User:         user,
		AIConfigured: h.aiConfigured,
		AIStatus:     h.buildAIStatus(user.ID),
	})
}

func (h *Handler) Logout(w http.ResponseWriter, r *http.Request) {
	rawRefresh, _, err := h.extractRefreshToken(w, r)
	if err != nil {
		slog.Warn("parse logout body failed", "reason", err.Error())
	} else if rawRefresh != "" {
		if err := h.repo.RevokeRefreshToken(r.Context(), rawRefresh); err != nil {
			slog.Warn("revoke refresh token on logout failed", "reason", err.Error())
		}
	}
	h.clearRefreshCookie(w)
	w.WriteHeader(http.StatusNoContent)
}

type updateMeRequest struct {
	BaseCurrency string `json:"base_currency"`
}

func isValidCurrencyCode(code string) bool {
	if len(code) < 2 || len(code) > 10 {
		return false
	}
	for i := 0; i < len(code); i++ {
		c := code[i]
		isAlpha := c >= 'A' && c <= 'Z'
		isDigit := c >= '0' && c <= '9'
		isSep := c == '_' || c == '-'
		if !isAlpha && !isDigit && !isSep {
			return false
		}
	}
	return true
}

func (h *Handler) Me(w http.ResponseWriter, r *http.Request) {
	userID, ok := UserIDFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, r, http.StatusUnauthorized, "unauthorized", errors.New("missing authenticated user_id in context"))
		return
	}

	user, err := h.repo.GetUserByID(r.Context(), userID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			httpx.WriteError(w, r, http.StatusNotFound, "user not found", err)
			return
		}
		httpx.WriteError(w, r, http.StatusInternalServerError, "could not load user", err)
		return
	}

	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"user":          user,
		"ai_configured": h.aiConfigured,
		"ai_status":     h.buildAIStatus(user.ID),
	})
}

func (h *Handler) UpdateMe(w http.ResponseWriter, r *http.Request) {
	userID, ok := UserIDFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, r, http.StatusUnauthorized, "unauthorized", errors.New("missing authenticated user_id in context"))
		return
	}

	var req updateMeRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "invalid request body", err)
		return
	}

	baseCurrency := strings.ToUpper(strings.TrimSpace(req.BaseCurrency))
	if !isValidCurrencyCode(baseCurrency) {
		httpx.WriteError(w, r, http.StatusBadRequest, "base currency must be 2 to 10 characters (A-Z, 0-9, -, _)", errors.New("invalid base_currency format"))
		return
	}

	user, err := h.repo.UpdateUserBaseCurrency(r.Context(), userID, baseCurrency)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			httpx.WriteError(w, r, http.StatusNotFound, "user not found", err)
			return
		}
		httpx.WriteError(w, r, http.StatusInternalServerError, "could not update base currency", err)
		return
	}

	httpx.WriteJSON(w, http.StatusOK, map[string]*User{"user": user})
}

func (h *Handler) RequestPasswordReset(w http.ResponseWriter, r *http.Request) {
	var req passwordResetRequestBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "invalid request body", err)
		return
	}

	email := strings.ToLower(strings.TrimSpace(req.Email))
	if _, err := mail.ParseAddress(email); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "invalid email address", err)
		return
	}

	// Always return a generic success message to avoid account enumeration.
	genericMsg := map[string]string{
		"message": "If an account exists for this email, a password reset link has been sent.",
	}

	user, err := h.repo.GetUserByEmail(r.Context(), email)
	if err != nil {
		if !errors.Is(err, ErrNotFound) {
			slog.Error("password reset lookup failed", "reason", err.Error())
		}
		httpx.WriteJSON(w, http.StatusOK, genericMsg)
		return
	}

	rawToken, err := generateOpaqueToken()
	if err != nil {
		slog.Error("generate reset token failed", "reason", err.Error())
		httpx.WriteJSON(w, http.StatusOK, genericMsg)
		return
	}

	expiresAt := time.Now().UTC().Add(h.passwordResetTokenTTL)
	if err := h.repo.CreatePasswordResetToken(r.Context(), user.ID, rawToken, expiresAt); err != nil {
		slog.Error("store reset token failed", "reason", err.Error())
		httpx.WriteJSON(w, http.StatusOK, genericMsg)
		return
	}

	resetURL := h.appPublicURL + "/reset-password?token=" + url.QueryEscape(rawToken)
	if err := h.mailer.SendPasswordReset(r.Context(), user.Email, resetURL, rawToken); err != nil {
		slog.Error("send password reset email failed", "reason", err.Error())
	}

	httpx.WriteJSON(w, http.StatusOK, genericMsg)
}

func (h *Handler) ConfirmPasswordReset(w http.ResponseWriter, r *http.Request) {
	var req passwordResetConfirmBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "invalid request body", err)
		return
	}

	if strings.TrimSpace(req.Token) == "" {
		httpx.WriteError(w, r, http.StatusBadRequest, "reset token is required", errors.New("empty reset token"))
		return
	}
	if err := ValidateStrongPassword(req.NewPassword); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, err.Error(), err)
		return
	}

	hash, err := HashPassword(req.NewPassword)
	if err != nil {
		httpx.WriteError(w, r, http.StatusInternalServerError, "could not reset password", err)
		return
	}

	if err := h.repo.ConsumePasswordResetToken(r.Context(), req.Token, hash); err != nil {
		if errors.Is(err, ErrAccountDeactivated) {
			httpx.WriteError(w, r, http.StatusForbidden, "account is deactivated", err)
			return
		}
		if errors.Is(err, ErrInvalidResetToken) {
			httpx.WriteError(w, r, http.StatusBadRequest, "invalid or expired reset token", err)
			return
		}
		httpx.WriteError(w, r, http.StatusInternalServerError, "could not reset password", err)
		return
	}

	h.clearRefreshCookie(w)
	httpx.WriteJSON(w, http.StatusOK, map[string]string{"message": "Password has been updated. Please sign in again."})
}

func (h *Handler) ChangePassword(w http.ResponseWriter, r *http.Request) {
	userID, ok := UserIDFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, r, http.StatusUnauthorized, "unauthorized", errors.New("missing authenticated user_id in context"))
		return
	}

	var req changePasswordBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "invalid request body", err)
		return
	}

	if req.CurrentPassword == "" {
		httpx.WriteError(w, r, http.StatusBadRequest, "current password is required", errors.New("empty current_password"))
		return
	}
	if err := ValidateStrongPassword(req.NewPassword); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, err.Error(), err)
		return
	}
	if req.CurrentPassword == req.NewPassword {
		httpx.WriteError(w, r, http.StatusBadRequest, "new password must be different from your current password", errors.New("new password matches current password"))
		return
	}

	user, err := h.repo.GetUserByID(r.Context(), userID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			httpx.WriteError(w, r, http.StatusNotFound, "user not found", err)
			return
		}
		httpx.WriteError(w, r, http.StatusInternalServerError, "could not load user", err)
		return
	}

	if !user.IsActive {
		httpx.WriteError(w, r, http.StatusForbidden, "account is deactivated", ErrAccountDeactivated)
		return
	}

	matches, err := VerifyPassword(req.CurrentPassword, user.PasswordHash)
	if err != nil || !matches {
		httpx.WriteError(w, r, http.StatusUnauthorized, "current password is incorrect", errors.New("current password mismatch"))
		return
	}

	newHash, err := HashPassword(req.NewPassword)
	if err != nil {
		httpx.WriteError(w, r, http.StatusInternalServerError, "could not update password", err)
		return
	}

	updatedUser, err := h.repo.ChangePassword(r.Context(), userID, newHash)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			httpx.WriteError(w, r, http.StatusForbidden, "account is deactivated", err)
			return
		}
		httpx.WriteError(w, r, http.StatusInternalServerError, "could not update password", err)
		return
	}

	h.issueSessionResponse(w, r, http.StatusOK, updatedUser)
}

func (h *Handler) issueSessionResponse(w http.ResponseWriter, r *http.Request, status int, user *User) {
	accessToken, _, err := h.tokens.IssueAccessToken(user.ID, user.Email, user.TokenVersion)
	if err != nil {
		httpx.WriteError(w, r, http.StatusInternalServerError, "could not issue session", err)
		return
	}

	rawRefresh, err := generateOpaqueToken()
	if err != nil {
		httpx.WriteError(w, r, http.StatusInternalServerError, "could not issue session", err)
		return
	}

	expiresAt := time.Now().UTC().Add(h.refreshTokenTTL)
	if err := h.repo.CreateRefreshToken(r.Context(), user.ID, rawRefresh, expiresAt); err != nil {
		httpx.WriteError(w, r, http.StatusInternalServerError, "could not issue session", err)
		return
	}

	h.setRefreshCookie(w, rawRefresh, expiresAt)
	httpx.WriteJSON(w, status, authResponse{
		AccessToken:  accessToken,
		RefreshToken: rawRefresh,
		User:         user,
		AIConfigured: h.aiConfigured,
		AIStatus:     h.buildAIStatus(user.ID),
	})
}

func (h *Handler) extractRefreshToken(w http.ResponseWriter, r *http.Request) (token string, source string, err error) {
	if cookie, cookieErr := r.Cookie(RefreshCookieName); cookieErr == nil {
		if trimmed := strings.TrimSpace(cookie.Value); trimmed != "" {
			return trimmed, "cookie", nil
		}
	}

	if r.Body == nil {
		return "", "", nil
	}

	var body refreshTokenRequest
	if decodeErr := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); decodeErr != nil {
		if errors.Is(decodeErr, io.EOF) {
			return "", "", nil
		}
		return "", "", decodeErr
	}

	if trimmed := strings.TrimSpace(body.RefreshToken); trimmed != "" {
		return trimmed, "body", nil
	}
	return "", "", nil
}

func (h *Handler) setRefreshCookie(w http.ResponseWriter, rawToken string, expiresAt time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name:     RefreshCookieName,
		Value:    rawToken,
		Path:     "/api/v1/auth",
		HttpOnly: true,
		Secure:   h.cookieSecure,
		SameSite: h.cookieSameSite,
		Expires:  expiresAt,
		MaxAge:   int(time.Until(expiresAt).Seconds()),
	})
}

func (h *Handler) clearRefreshCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     RefreshCookieName,
		Value:    "",
		Path:     "/api/v1/auth",
		HttpOnly: true,
		Secure:   h.cookieSecure,
		SameSite: h.cookieSameSite,
		Expires:  time.Unix(0, 0),
		MaxAge:   -1,
	})
}
