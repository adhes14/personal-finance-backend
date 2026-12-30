package syncengine

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/google/uuid"

	"github.com/adhes14/personal-finance-backend/internal/auth"
	"github.com/adhes14/personal-finance-backend/internal/httpx"
)

const maxSyncBodyBytes = 5 << 20 // 5 MB

type ActivityTracker interface {
	TouchUserSeen(ctx context.Context, userID uuid.UUID) error
}

type Handler struct {
	repo     *Repository
	activity ActivityTracker
}

func NewHandler(repo *Repository, activity ...ActivityTracker) *Handler {
	var tracker ActivityTracker
	if len(activity) > 0 {
		tracker = activity[0]
	}
	return &Handler{repo: repo, activity: tracker}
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

	if h.activity != nil {
		if err := h.activity.TouchUserSeen(r.Context(), userID); err != nil {
			slog.Warn("failed to update last_seen_at on sync", "user_id", userID.String(), "reason", err.Error())
		}
	}

	httpx.WriteJSON(w, http.StatusOK, resp)
}
