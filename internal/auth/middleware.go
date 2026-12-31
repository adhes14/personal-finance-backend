package auth

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/adhes14/personal-finance-backend/internal/httpx"
)

type authStateContextKeyType struct{}

var authStateContextKey = authStateContextKeyType{}

// UserIDFromContext returns the authenticated user ID stored by RequireAuth.
func UserIDFromContext(ctx context.Context) (uuid.UUID, bool) {
	return httpx.UserIDFromContext(ctx)
}

// AuthStateFromContext returns the authenticated user's live authorization state stored by RequireAuth.
func AuthStateFromContext(ctx context.Context) (*AuthState, bool) {
	state, ok := ctx.Value(authStateContextKey).(*AuthState)
	return state, ok && state != nil
}

// RequireAuth validates the Bearer JWT access token, verifies the user is still active in Postgres,
// and attaches user_id and AuthState to the request context.
func RequireAuth(tm *TokenManager, repo *Repository) func(http.Handler) http.Handler {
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

			userID, _, tokenVersion, err := tm.ParseAccessToken(rawToken)
			if err != nil {
				httpx.WriteError(w, r, http.StatusUnauthorized, "invalid or expired access token", err)
				return
			}

			state, err := repo.GetUserAuthState(r.Context(), userID)
			if err != nil {
				if errors.Is(err, ErrNotFound) {
					httpx.WriteError(w, r, http.StatusUnauthorized, "user account not found", err)
					return
				}
				httpx.WriteError(w, r, http.StatusInternalServerError, "could not verify session", err)
				return
			}
			if !state.IsActive {
				httpx.WriteError(w, r, http.StatusForbidden, "account is deactivated", ErrAccountDeactivated)
				return
			}
			if tokenVersion != state.TokenVersion {
				httpx.WriteError(w, r, http.StatusUnauthorized, "session invalidated, please sign in again", errors.New("access token version mismatch"))
				return
			}

			ctx := httpx.WithUserID(r.Context(), userID)
			ctx = context.WithValue(ctx, authStateContextKey, state)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// RequirePasswordChanged blocks access to application/admin routes until the user replaces their temporary password.
func RequirePasswordChanged() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			state, ok := AuthStateFromContext(r.Context())
			if !ok {
				httpx.WriteError(w, r, http.StatusUnauthorized, "unauthorized", errors.New("missing auth state in context"))
				return
			}
			if state.MustChangePassword {
				httpx.WriteError(w, r, http.StatusForbidden, "password change required", errors.New("user must change temporary password"))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// RequireAdmin allows only users with the admin role.
func RequireAdmin() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			state, ok := AuthStateFromContext(r.Context())
			if !ok {
				httpx.WriteError(w, r, http.StatusUnauthorized, "unauthorized", errors.New("missing auth state in context"))
				return
			}
			if state.Role != RoleAdmin {
				httpx.WriteError(w, r, http.StatusForbidden, "administrator access required", errors.New("user lacks admin role"))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// RequireAIEnabled allows only users with ai_enabled set to true.
func RequireAIEnabled() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			state, ok := AuthStateFromContext(r.Context())
			if !ok {
				httpx.WriteError(w, r, http.StatusUnauthorized, "unauthorized", errors.New("missing auth state in context"))
				return
			}
			if !state.AIEnabled {
				httpx.WriteError(w, r, http.StatusForbidden, "AI features are not enabled for this account", errors.New("user lacks ai_enabled permission"))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
