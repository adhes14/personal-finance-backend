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
	"github.com/adhes14/personal-finance-backend/internal/ai"
	"github.com/adhes14/personal-finance-backend/internal/auth"
	"github.com/adhes14/personal-finance-backend/internal/config"
	"github.com/adhes14/personal-finance-backend/internal/httpx"
	syncengine "github.com/adhes14/personal-finance-backend/internal/sync"
)

// RouterOptions holds optional feature handlers mounted by NewRouter.
type RouterOptions struct {
	AIHandler *ai.Handler
}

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
	var ah *admin.Handler
	if len(adminHandler) > 0 {
		ah = adminHandler[0]
	}
	return NewRouterWithOptions(cfg, pool, authHandler, syncHandler, tokens, authRepo, ah, RouterOptions{})
}

// NewRouterWithOptions builds the HTTP router including optional handlers such as AI endpoints.
func NewRouterWithOptions(
	cfg config.Config,
	pool *pgxpool.Pool,
	authHandler *auth.Handler,
	syncHandler *syncengine.Handler,
	tokens *auth.TokenManager,
	authRepo *auth.Repository,
	adminHandler *admin.Handler,
	opts RouterOptions,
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

		if opts.AIHandler != nil {
			r.Route("/ai", func(r chi.Router) {
				r.Use(auth.RequireAuth(tokens, authRepo))
				r.Use(auth.RequirePasswordChanged())
				r.Use(auth.RequireAIEnabled())
				r.Post("/parse-transaction", opts.AIHandler.ParseTransaction)
			})
		}

		if adminHandler != nil {
			r.Route("/admin", func(r chi.Router) {
				r.Use(auth.RequireAuth(tokens, authRepo))
				r.Use(auth.RequirePasswordChanged())
				r.Use(auth.RequireAdmin())

				r.Get("/dashboard", adminHandler.GetDashboard)
				r.Get("/access-requests", adminHandler.ListAccessRequests)
				r.Post("/access-requests/{id}/approve", adminHandler.ApproveAccessRequest)
				r.Post("/access-requests/{id}/reject", adminHandler.RejectAccessRequest)
				r.Get("/users", adminHandler.ListUsers)
				r.Post("/users", adminHandler.CreateUser)
				r.Patch("/users/{id}", adminHandler.UpdateUser)
				r.Post("/users/{id}/reset-password", adminHandler.ResetUserPassword)
			})
		}
	})

	return r
}
