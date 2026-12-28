package auth

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/adhes14/personal-finance-backend/internal/httpx"
)

// UserIDFromContext returns the authenticated user ID stored by RequireAuth.
func UserIDFromContext(ctx context.Context) (uuid.UUID, bool) {
	return httpx.UserIDFromContext(ctx)
}

// RequireAuth validates the Bearer JWT access token and attaches user_id to the request context.
func RequireAuth(tm *TokenManager) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			authHeader := r.Header.Get("Authorization")
			if authHeader == "" || !strings.HasPrefix(authHeader, "Bearer ") {
				httpx.WriteError(w, r, http.StatusUnauthorized, "missing or invalid authorization header", errors.New("authorization header missing or lacks Bearer prefix"))
				return
			}

			rawToken := strings.TrimSpace(strings.TrimPrefix(authHeader, "Bearer "))
			if rawToken == "" {
				httpx.WriteError(w, r, http.StatusUnauthorized, "empty bearer token", errors.New("bearer token is empty after trimming"))
				return
			}

			userID, _, err := tm.ParseAccessToken(rawToken)
			if err != nil {
				httpx.WriteError(w, r, http.StatusUnauthorized, "invalid or expired access token", err)
				return
			}

			ctx := httpx.WithUserID(r.Context(), userID)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}
