package admin

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/mail"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/adhes14/personal-finance-backend/internal/auth"
	"github.com/adhes14/personal-finance-backend/internal/httpx"
)

type Handler struct {
	repo         *Repository
	mailer       auth.Mailer
	appPublicURL string
	aiConfigured bool
}

// SetAIConfigured records whether the server has an AI provider API key configured.
func (h *Handler) SetAIConfigured(configured bool) {
	h.aiConfigured = configured
}

func NewHandler(repo *Repository, mailer auth.Mailer, appPublicURL string) *Handler {
	return &Handler{
		repo:         repo,
		mailer:       mailer,
		appPublicURL: strings.TrimRight(appPublicURL, "/"),
	}
}

type approveRequestBody struct {
	TemporaryPassword string `json:"temporary_password"`
	Role              string `json:"role"`
}

type rejectRequestBody struct {
	Reason string `json:"reason"`
}

type createUserBody struct {
	Email             string `json:"email"`
	FullName          string `json:"full_name"`
	BaseCurrency      string `json:"base_currency"`
	Locale            string `json:"locale"`
	Role              string `json:"role"`
	TemporaryPassword string `json:"temporary_password"`
}

type updateUserBody struct {
	FullName  *string `json:"full_name"`
	Role      *string `json:"role"`
	IsActive  *bool   `json:"is_active"`
	AIEnabled *bool   `json:"ai_enabled"`
}

type resetPasswordBody struct {
	TemporaryPassword string `json:"temporary_password"`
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

func resolveTemporaryPassword(provided string) (string, error) {
	trimmed := strings.TrimSpace(provided)
	if trimmed == "" {
		return auth.GenerateTemporaryPassword()
	}
	if err := auth.ValidateStrongPassword(trimmed); err != nil {
		return "", err
	}
	return trimmed, nil
}

func normalizeRole(role string) (string, error) {
	trimmed := strings.ToLower(strings.TrimSpace(role))
	if trimmed == "" {
		return auth.RoleUser, nil
	}
	if trimmed != auth.RoleUser && trimmed != auth.RoleAdmin {
		return "", errors.New("role must be 'user' or 'admin'")
	}
	return trimmed, nil
}

func (h *Handler) trySendTempPassword(r *http.Request, toEmail, fullName, tempPassword string, isReset bool) bool {
	if !h.mailer.IsSMTPConfigured() {
		return false
	}
	loginURL := h.appPublicURL + "/login"
	if err := h.mailer.SendTemporaryPassword(r.Context(), toEmail, fullName, tempPassword, loginURL, isReset); err != nil {
		slog.Error("failed to send temporary password email", "to", toEmail, "is_reset", isReset, "reason", err.Error())
		return false
	}
	return true
}

func (h *Handler) GetDashboard(w http.ResponseWriter, r *http.Request) {
	data, err := h.repo.GetDashboard(r.Context())
	if err != nil {
		httpx.WriteError(w, r, http.StatusInternalServerError, "could not load admin dashboard", err)
		return
	}
	data.SMTPConfigured = h.mailer.IsSMTPConfigured()
	data.AIConfigured = h.aiConfigured
	httpx.WriteJSON(w, http.StatusOK, data)
}

func (h *Handler) ListAccessRequests(w http.ResponseWriter, r *http.Request) {
	status := r.URL.Query().Get("status")
	items, err := h.repo.ListAccessRequests(r.Context(), status)
	if err != nil {
		httpx.WriteError(w, r, http.StatusInternalServerError, "could not load access requests", err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"requests": items})
}

func (h *Handler) ApproveAccessRequest(w http.ResponseWriter, r *http.Request) {
	adminID, ok := auth.UserIDFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, r, http.StatusUnauthorized, "unauthorized", errors.New("missing admin user_id"))
		return
	}

	reqID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "invalid access request id", err)
		return
	}

	var body approveRequestBody
	if r.Body != nil && r.ContentLength != 0 {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
			httpx.WriteError(w, r, http.StatusBadRequest, "invalid request body", err)
			return
		}
	}

	role, err := normalizeRole(body.Role)
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, err.Error(), err)
		return
	}

	tempPassword, err := resolveTemporaryPassword(body.TemporaryPassword)
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, err.Error(), err)
		return
	}

	hash, err := auth.HashPassword(tempPassword)
	if err != nil {
		httpx.WriteError(w, r, http.StatusInternalServerError, "could not hash temporary password", err)
		return
	}

	user, updatedReq, err := h.repo.ApproveAccessRequest(r.Context(), reqID, adminID, hash, role)
	if err != nil {
		switch {
		case errors.Is(err, ErrNotFound):
			httpx.WriteError(w, r, http.StatusNotFound, "access request not found", err)
		case errors.Is(err, ErrRequestNotPending):
			httpx.WriteError(w, r, http.StatusConflict, "access request has already been reviewed", err)
		case errors.Is(err, ErrEmailExists):
			httpx.WriteError(w, r, http.StatusConflict, "an account with this email already exists", err)
		default:
			httpx.WriteError(w, r, http.StatusInternalServerError, "could not approve access request", err)
		}
		return
	}

	emailSent := h.trySendTempPassword(r, user.Email, user.FullName, tempPassword, false)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"user":               user,
		"request":            updatedReq,
		"temporary_password": tempPassword,
		"email_sent":         emailSent,
		"smtp_configured":    h.mailer.IsSMTPConfigured(),
	})
}

func (h *Handler) RejectAccessRequest(w http.ResponseWriter, r *http.Request) {
	adminID, ok := auth.UserIDFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, r, http.StatusUnauthorized, "unauthorized", errors.New("missing admin user_id"))
		return
	}

	reqID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "invalid access request id", err)
		return
	}

	var body rejectRequestBody
	if r.Body != nil && r.ContentLength != 0 {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
			httpx.WriteError(w, r, http.StatusBadRequest, "invalid request body", err)
			return
		}
	}

	reason := strings.TrimSpace(body.Reason)
	if len(reason) > 500 {
		httpx.WriteError(w, r, http.StatusBadRequest, "rejection reason must be 500 characters or fewer", errors.New("reason too long"))
		return
	}

	updated, err := h.repo.RejectAccessRequest(r.Context(), reqID, adminID, reason)
	if err != nil {
		switch {
		case errors.Is(err, ErrNotFound):
			httpx.WriteError(w, r, http.StatusNotFound, "access request not found", err)
		case errors.Is(err, ErrRequestNotPending):
			httpx.WriteError(w, r, http.StatusConflict, "access request has already been reviewed", err)
		default:
			httpx.WriteError(w, r, http.StatusInternalServerError, "could not reject access request", err)
		}
		return
	}

	httpx.WriteJSON(w, http.StatusOK, map[string]any{"request": updated})
}

func (h *Handler) ListUsers(w http.ResponseWriter, r *http.Request) {
	filter := UserFilter{
		Query:  r.URL.Query().Get("q"),
		Status: r.URL.Query().Get("status"),
		Role:   r.URL.Query().Get("role"),
	}

	users, err := h.repo.ListUsers(r.Context(), filter)
	if err != nil {
		httpx.WriteError(w, r, http.StatusInternalServerError, "could not load users", err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"users": users})
}

func (h *Handler) CreateUser(w http.ResponseWriter, r *http.Request) {
	adminID, ok := auth.UserIDFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, r, http.StatusUnauthorized, "unauthorized", errors.New("missing admin user_id"))
		return
	}

	var body createUserBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "invalid request body", err)
		return
	}

	email := strings.ToLower(strings.TrimSpace(body.Email))
	if _, err := mail.ParseAddress(email); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "invalid email address", err)
		return
	}

	fullName := strings.TrimSpace(body.FullName)
	if len(fullName) < 2 || len(fullName) > 120 {
		httpx.WriteError(w, r, http.StatusBadRequest, "full name must be between 2 and 120 characters", errors.New("invalid full_name length"))
		return
	}

	baseCurrency := strings.ToUpper(strings.TrimSpace(body.BaseCurrency))
	if baseCurrency == "" {
		baseCurrency = "USD"
	}
	if !isValidCurrencyCode(baseCurrency) {
		httpx.WriteError(w, r, http.StatusBadRequest, "base currency must be 2 to 10 characters (A-Z, 0-9, -, _)", errors.New("invalid base_currency"))
		return
	}

	role, err := normalizeRole(body.Role)
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, err.Error(), err)
		return
	}

	tempPassword, err := resolveTemporaryPassword(body.TemporaryPassword)
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, err.Error(), err)
		return
	}

	hash, err := auth.HashPassword(tempPassword)
	if err != nil {
		httpx.WriteError(w, r, http.StatusInternalServerError, "could not hash temporary password", err)
		return
	}

	user, err := h.repo.CreateUser(r.Context(), CreateUserParams{
		Email:        email,
		FullName:     fullName,
		BaseCurrency: baseCurrency,
		Locale:       auth.NormalizeLocale(body.Locale),
		Role:         role,
		PasswordHash: hash,
		CreatedBy:    adminID,
	})
	if err != nil {
		if errors.Is(err, ErrEmailExists) {
			httpx.WriteError(w, r, http.StatusConflict, "an account with this email already exists", err)
			return
		}
		httpx.WriteError(w, r, http.StatusInternalServerError, "could not create user", err)
		return
	}

	emailSent := h.trySendTempPassword(r, user.Email, user.FullName, tempPassword, false)
	httpx.WriteJSON(w, http.StatusCreated, TemporaryPasswordResult{
		User:              user,
		TemporaryPassword: tempPassword,
		EmailSent:         emailSent,
		SMTPConfigured:    h.mailer.IsSMTPConfigured(),
	})
}

func (h *Handler) UpdateUser(w http.ResponseWriter, r *http.Request) {
	adminID, ok := auth.UserIDFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, r, http.StatusUnauthorized, "unauthorized", errors.New("missing admin user_id"))
		return
	}

	targetID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "invalid user id", err)
		return
	}

	var body updateUserBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "invalid request body", err)
		return
	}

	var params UpdateUserParams
	if body.FullName != nil {
		trimmed := strings.TrimSpace(*body.FullName)
		if len(trimmed) < 2 || len(trimmed) > 120 {
			httpx.WriteError(w, r, http.StatusBadRequest, "full name must be between 2 and 120 characters", errors.New("invalid full_name length"))
			return
		}
		params.FullName = &trimmed
	}
	if body.Role != nil {
		normalized, err := normalizeRole(*body.Role)
		if err != nil {
			httpx.WriteError(w, r, http.StatusBadRequest, err.Error(), err)
			return
		}
		if targetID == adminID && normalized != auth.RoleAdmin {
			httpx.WriteError(w, r, http.StatusBadRequest, "you cannot remove your own administrator role", ErrCannotModifySelf)
			return
		}
		params.Role = &normalized
	}
	if body.IsActive != nil {
		if targetID == adminID && !*body.IsActive {
			httpx.WriteError(w, r, http.StatusBadRequest, "you cannot deactivate your own account", ErrCannotModifySelf)
			return
		}
		params.IsActive = body.IsActive
	}
	if body.AIEnabled != nil {
		params.AIEnabled = body.AIEnabled
	}

	user, err := h.repo.UpdateUser(r.Context(), targetID, params)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			httpx.WriteError(w, r, http.StatusNotFound, "user not found", err)
			return
		}
		httpx.WriteError(w, r, http.StatusInternalServerError, "could not update user", err)
		return
	}

	httpx.WriteJSON(w, http.StatusOK, map[string]any{"user": user})
}

func (h *Handler) ResetUserPassword(w http.ResponseWriter, r *http.Request) {
	targetID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "invalid user id", err)
		return
	}

	var body resetPasswordBody
	if r.Body != nil && r.ContentLength != 0 {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
			httpx.WriteError(w, r, http.StatusBadRequest, "invalid request body", err)
			return
		}
	}

	tempPassword, err := resolveTemporaryPassword(body.TemporaryPassword)
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, err.Error(), err)
		return
	}

	hash, err := auth.HashPassword(tempPassword)
	if err != nil {
		httpx.WriteError(w, r, http.StatusInternalServerError, "could not hash temporary password", err)
		return
	}

	user, err := h.repo.ResetUserPassword(r.Context(), targetID, hash)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			httpx.WriteError(w, r, http.StatusNotFound, "user not found", err)
			return
		}
		httpx.WriteError(w, r, http.StatusInternalServerError, "could not reset user password", err)
		return
	}

	emailSent := h.trySendTempPassword(r, user.Email, user.FullName, tempPassword, true)
	httpx.WriteJSON(w, http.StatusOK, TemporaryPasswordResult{
		User:              user,
		TemporaryPassword: tempPassword,
		EmailSent:         emailSent,
		SMTPConfigured:    h.mailer.IsSMTPConfigured(),
	})
}
