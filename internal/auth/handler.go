package auth

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/mail"
	"net/url"
	"strings"
	"time"
)

const RefreshCookieName = "pf_refresh_token"

type Handler struct {
	repo                  *Repository
	tokens                *TokenManager
	mailer                Mailer
	refreshTokenTTL       time.Duration
	passwordResetTokenTTL time.Duration
	cookieSecure          bool
	cookieSameSite        http.SameSite
	appPublicURL          string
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

type registerRequest struct {
	Email        string `json:"email"`
	Password     string `json:"password"`
	BaseCurrency string `json:"base_currency"`
}

type loginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

type passwordResetRequestBody struct {
	Email string `json:"email"`
}

type passwordResetConfirmBody struct {
	Token       string `json:"token"`
	NewPassword string `json:"new_password"`
}

type authResponse struct {
	AccessToken string `json:"access_token"`
	User        *User  `json:"user"`
}

func (h *Handler) Register(w http.ResponseWriter, r *http.Request) {
	var req registerRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	email := strings.ToLower(strings.TrimSpace(req.Email))
	if _, err := mail.ParseAddress(email); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid email address")
		return
	}
	if len(req.Password) < 8 {
		writeJSONError(w, http.StatusBadRequest, "password must be at least 8 characters")
		return
	}

	baseCurrency := strings.ToUpper(strings.TrimSpace(req.BaseCurrency))
	if baseCurrency == "" {
		baseCurrency = "USD"
	}
	if len(baseCurrency) > 10 {
		writeJSONError(w, http.StatusBadRequest, "invalid base currency")
		return
	}

	hash, err := HashPassword(req.Password)
	if err != nil {
		slog.Error("hash password failed", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not create account")
		return
	}

	user, err := h.repo.CreateUser(r.Context(), email, hash, baseCurrency)
	if err != nil {
		if errors.Is(err, ErrEmailExists) {
			writeJSONError(w, http.StatusConflict, "an account with this email already exists")
			return
		}
		slog.Error("create user failed", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not create account")
		return
	}

	h.issueSessionResponse(w, r, http.StatusCreated, user)
}

func (h *Handler) Login(w http.ResponseWriter, r *http.Request) {
	var req loginRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	email := strings.ToLower(strings.TrimSpace(req.Email))
	user, err := h.repo.GetUserByEmail(r.Context(), email)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			writeJSONError(w, http.StatusUnauthorized, "invalid email or password")
			return
		}
		slog.Error("login lookup failed", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "authentication error")
		return
	}

	ok, err := VerifyPassword(req.Password, user.PasswordHash)
	if err != nil || !ok {
		writeJSONError(w, http.StatusUnauthorized, "invalid email or password")
		return
	}

	h.issueSessionResponse(w, r, http.StatusOK, user)
}

func (h *Handler) Refresh(w http.ResponseWriter, r *http.Request) {
	cookie, err := r.Cookie(RefreshCookieName)
	if err != nil || strings.TrimSpace(cookie.Value) == "" {
		writeJSONError(w, http.StatusUnauthorized, "missing refresh token")
		return
	}

	newRawRefresh, err := generateOpaqueToken()
	if err != nil {
		slog.Error("generate refresh token failed", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not refresh session")
		return
	}

	newExpires := time.Now().UTC().Add(h.refreshTokenTTL)
	user, err := h.repo.RotateRefreshToken(r.Context(), cookie.Value, newRawRefresh, newExpires)
	if err != nil {
		if errors.Is(err, ErrTokenReused) || errors.Is(err, ErrInvalidRefreshToken) {
			h.clearRefreshCookie(w)
			writeJSONError(w, http.StatusUnauthorized, "invalid or expired refresh token")
			return
		}
		slog.Error("rotate refresh token failed", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not refresh session")
		return
	}

	accessToken, _, err := h.tokens.IssueAccessToken(user.ID, user.Email)
	if err != nil {
		slog.Error("issue access token failed", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not refresh session")
		return
	}

	h.setRefreshCookie(w, newRawRefresh, newExpires)
	writeJSON(w, http.StatusOK, authResponse{
		AccessToken: accessToken,
		User:        user,
	})
}

func (h *Handler) Logout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(RefreshCookieName); err == nil && cookie.Value != "" {
		if err := h.repo.RevokeRefreshToken(r.Context(), cookie.Value); err != nil {
			slog.Warn("revoke refresh token on logout failed", "error", err)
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
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	user, err := h.repo.GetUserByID(r.Context(), userID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			writeJSONError(w, http.StatusNotFound, "user not found")
			return
		}
		slog.Error("get current user failed", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not load user")
		return
	}

	writeJSON(w, http.StatusOK, map[string]*User{"user": user})
}

func (h *Handler) UpdateMe(w http.ResponseWriter, r *http.Request) {
	userID, ok := UserIDFromContext(r.Context())
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	var req updateMeRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	baseCurrency := strings.ToUpper(strings.TrimSpace(req.BaseCurrency))
	if !isValidCurrencyCode(baseCurrency) {
		writeJSONError(w, http.StatusBadRequest, "base currency must be 2 to 10 characters (A-Z, 0-9, -, _)")
		return
	}

	user, err := h.repo.UpdateUserBaseCurrency(r.Context(), userID, baseCurrency)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			writeJSONError(w, http.StatusNotFound, "user not found")
			return
		}
		slog.Error("update base currency failed", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not update base currency")
		return
	}

	writeJSON(w, http.StatusOK, map[string]*User{"user": user})
}

func (h *Handler) RequestPasswordReset(w http.ResponseWriter, r *http.Request) {
	var req passwordResetRequestBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	email := strings.ToLower(strings.TrimSpace(req.Email))
	if _, err := mail.ParseAddress(email); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid email address")
		return
	}

	// Always return a generic success message to avoid account enumeration.
	genericMsg := map[string]string{
		"message": "If an account exists for this email, a password reset link has been sent.",
	}

	user, err := h.repo.GetUserByEmail(r.Context(), email)
	if err != nil {
		if !errors.Is(err, ErrNotFound) {
			slog.Error("password reset lookup failed", "error", err)
		}
		writeJSON(w, http.StatusOK, genericMsg)
		return
	}

	rawToken, err := generateOpaqueToken()
	if err != nil {
		slog.Error("generate reset token failed", "error", err)
		writeJSON(w, http.StatusOK, genericMsg)
		return
	}

	expiresAt := time.Now().UTC().Add(h.passwordResetTokenTTL)
	if err := h.repo.CreatePasswordResetToken(r.Context(), user.ID, rawToken, expiresAt); err != nil {
		slog.Error("store reset token failed", "error", err)
		writeJSON(w, http.StatusOK, genericMsg)
		return
	}

	resetURL := h.appPublicURL + "/reset-password?token=" + url.QueryEscape(rawToken)
	if err := h.mailer.SendPasswordReset(r.Context(), user.Email, resetURL, rawToken); err != nil {
		slog.Error("send password reset email failed", "error", err)
	}

	writeJSON(w, http.StatusOK, genericMsg)
}

func (h *Handler) ConfirmPasswordReset(w http.ResponseWriter, r *http.Request) {
	var req passwordResetConfirmBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	if strings.TrimSpace(req.Token) == "" {
		writeJSONError(w, http.StatusBadRequest, "reset token is required")
		return
	}
	if len(req.NewPassword) < 8 {
		writeJSONError(w, http.StatusBadRequest, "new password must be at least 8 characters")
		return
	}

	hash, err := HashPassword(req.NewPassword)
	if err != nil {
		slog.Error("hash new password failed", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not reset password")
		return
	}

	if err := h.repo.ConsumePasswordResetToken(r.Context(), req.Token, hash); err != nil {
		if errors.Is(err, ErrInvalidResetToken) {
			writeJSONError(w, http.StatusBadRequest, "invalid or expired reset token")
			return
		}
		slog.Error("consume reset token failed", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not reset password")
		return
	}

	h.clearRefreshCookie(w)
	writeJSON(w, http.StatusOK, map[string]string{"message": "Password has been updated. Please sign in again."})
}

func (h *Handler) issueSessionResponse(w http.ResponseWriter, r *http.Request, status int, user *User) {
	accessToken, _, err := h.tokens.IssueAccessToken(user.ID, user.Email)
	if err != nil {
		slog.Error("issue access token failed", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not issue session")
		return
	}

	rawRefresh, err := generateOpaqueToken()
	if err != nil {
		slog.Error("generate refresh token failed", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not issue session")
		return
	}

	expiresAt := time.Now().UTC().Add(h.refreshTokenTTL)
	if err := h.repo.CreateRefreshToken(r.Context(), user.ID, rawRefresh, expiresAt); err != nil {
		slog.Error("store refresh token failed", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not issue session")
		return
	}

	h.setRefreshCookie(w, rawRefresh, expiresAt)
	writeJSON(w, status, authResponse{
		AccessToken: accessToken,
		User:        user,
	})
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
