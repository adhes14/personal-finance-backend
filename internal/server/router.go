package server

import (
	"context"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/adhes14/personal-finance-backend/internal/admin"
	"github.com/adhes14/personal-finance-backend/internal/auth"
	"github.com/adhes14/personal-finance-backend/internal/config"
	"github.com/adhes14/personal-finance-backend/internal/httpx"
	syncengine "github.com/adhes14/personal-finance-backend/internal/sync"
)

// NewRouter builds the HTTP router for the Personal Finance API.
func NewRouter(
	cfg config.Config,
	pool *pgxpool.Pool,
	authHandler *auth.Handler,
	syncHandler *syncengine.Handler,
	tokens *auth.TokenManager,
	authRepo *auth.Repository,
	adminHandler ...*admin.Handler,
) http.Handler {
	r := chi.NewRouter()

	r.Use(middleware.RequestID)
	r.Use(middleware.RealIP)
	r.Use(httpx.RequestLogger)
	r.Use(httpx.Recoverer)
	r.Use(middleware.Timeout(30 * time.Second))

	r.Use(cors.Handler(cors.Options{
		AllowedOrigins:   cfg.CORSAllowedOrigins,
		AllowedMethods:   []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"},
		AllowedHeaders:   []string{"Accept", "Authorization", "Content-Type"},
		ExposedHeaders:   []string{"Link"},
		AllowCredentials: true,
		MaxAge:           300,
	}))

	r.Get("/health", func(w http.ResponseWriter, req *http.Request) {
		ctx, cancel := context.WithTimeout(req.Context(), 2*time.Second)
		defer cancel()

		if err := pool.Ping(ctx); err != nil {
			httpx.WriteError(w, req, http.StatusServiceUnavailable, "database unreachable", err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})

	r.Route("/api/v1", func(r chi.Router) {
		r.Route("/auth", func(r chi.Router) {
			r.Post("/register", authHandler.Register)
			r.Post("/access-requests", authHandler.RequestAccess)
			r.Post("/login", authHandler.Login)
			r.Post("/refresh", authHandler.Refresh)
			r.Post("/logout", authHandler.Logout)
			r.Post("/password-reset/request", authHandler.RequestPasswordReset)
			r.Post("/password-reset/confirm", authHandler.ConfirmPasswordReset)

			r.Group(func(r chi.Router) {
				r.Use(auth.RequireAuth(tokens, authRepo))
				r.Get("/me", authHandler.Me)
				r.Post("/change-password", authHandler.ChangePassword)

				r.Group(func(r chi.Router) {
					r.Use(auth.RequirePasswordChanged())
					r.Patch("/me", authHandler.UpdateMe)
				})
			})
		})

		r.Group(func(r chi.Router) {
			r.Use(auth.RequireAuth(tokens, authRepo))
			r.Use(auth.RequirePasswordChanged())
			r.Post("/sync", syncHandler.Sync)
		})

		if len(adminHandler) > 0 && adminHandler[0] != nil {
			ah := adminHandler[0]
			r.Route("/admin", func(r chi.Router) {
				r.Use(auth.RequireAuth(tokens, authRepo))
				r.Use(auth.RequirePasswordChanged())
				r.Use(auth.RequireAdmin())

				r.Get("/dashboard", ah.GetDashboard)
				r.Get("/access-requests", ah.ListAccessRequests)
				r.Post("/access-requests/{id}/approve", ah.ApproveAccessRequest)
				r.Post("/access-requests/{id}/reject", ah.RejectAccessRequest)
				r.Get("/users", ah.ListUsers)
				r.Post("/users", ah.CreateUser)
				r.Patch("/users/{id}", ah.UpdateUser)
				r.Post("/users/{id}/reset-password", ah.ResetUserPassword)
			})
		}
	})

	return r
}
