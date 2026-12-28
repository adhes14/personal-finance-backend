package syncengine

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/adhes14/personal-finance-backend/internal/auth"
	"github.com/adhes14/personal-finance-backend/internal/httpx"
)

const maxSyncBodyBytes = 5 << 20 // 5 MB

type Handler struct {
	repo *Repository
}

func NewHandler(repo *Repository) *Handler {
	return &Handler{repo: repo}
}

func (h *Handler) Sync(w http.ResponseWriter, r *http.Request) {
	userID, ok := auth.UserIDFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, r, http.StatusUnauthorized, "unauthorized", errors.New("missing authenticated user_id in context"))
		return
	}

	var req SyncRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxSyncBodyBytes))
	if err := dec.Decode(&req); err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "invalid sync payload", err)
		return
	}

	resp, err := h.repo.ProcessSync(r.Context(), userID, req)
	if err != nil {
		httpx.WriteError(w, r, http.StatusInternalServerError, "synchronization failed", err)
		return
	}

	httpx.WriteJSON(w, http.StatusOK, resp)
}
