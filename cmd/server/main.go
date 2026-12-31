package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/pprof"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/adhes14/personal-finance-backend/internal/admin"
	"github.com/adhes14/personal-finance-backend/internal/ai"
	"github.com/adhes14/personal-finance-backend/internal/auth"
	"github.com/adhes14/personal-finance-backend/internal/config"
	"github.com/adhes14/personal-finance-backend/internal/db"
	"github.com/adhes14/personal-finance-backend/internal/server"
	syncengine "github.com/adhes14/personal-finance-backend/internal/sync"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	cfg := config.Load()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	pool, err := db.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		slog.Error("failed to connect to database", "error", err)
		os.Exit(1)
	}
	defer pool.Close()

	if err := db.RunMigrations(ctx, pool); err != nil {
		slog.Error("failed to run database migrations", "error", err)
		os.Exit(1)
	}

	var mailer auth.Mailer = auth.ConsoleMailer{}
	if cfg.SMTPHost != "" {
		mailer = auth.NewSMTPMailer(cfg.SMTPHost, cfg.SMTPPort, cfg.SMTPUser, cfg.SMTPPass, cfg.SMTPFrom)
	}

	aiConfigured := cfg.IsAIConfigured()
	var aiParser ai.Parser
	if aiConfigured {
		aiParser = ai.NewGeminiClient(cfg.GeminiAPIKey, cfg.GeminiModel)
		slog.Info("gemini ai enabled", "model", cfg.GeminiModel, "per_minute", cfg.AIRateLimitPerMinute, "per_day", cfg.AIRateLimitPerDay)
	} else {
		slog.Info("gemini ai disabled (GEMINI_API_KEY not set)")
	}
	aiLimiter := ai.NewRateLimiter(cfg.AIRateLimitPerMinute, cfg.AIRateLimitPerDay)
	aiHandler := ai.NewHandler(aiParser, aiLimiter)

	tokens := auth.NewTokenManager(cfg.JWTSecret, cfg.AccessTokenTTL)
	authRepo := auth.NewRepository(pool)
	authHandler := auth.NewHandler(
		authRepo,
		tokens,
		mailer,
		cfg.RefreshTokenTTL,
		cfg.PasswordResetTokenTTL,
		cfg.CookieSecure,
		cfg.CookieSameSite,
		cfg.AppPublicURL,
	)
	authHandler.SetAIConfigured(aiConfigured)
	authHandler.SetAILimiter(aiLimiter)

	syncRepo := syncengine.NewRepository(pool)
	syncHandler := syncengine.NewHandler(syncRepo, authRepo)

	adminRepo := admin.NewRepository(pool)
	adminHandler := admin.NewHandler(adminRepo, mailer, cfg.AppPublicURL)
	adminHandler.SetAIConfigured(aiConfigured)

	router := server.NewRouterWithOptions(
		cfg,
		pool,
		authHandler,
		syncHandler,
		tokens,
		authRepo,
		adminHandler,
		server.RouterOptions{AIHandler: aiHandler},
	)

	srv := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           router,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	var pprofSrv *http.Server
	if cfg.EnablePprof {
		mux := http.NewServeMux()
		mux.HandleFunc("/debug/pprof/", pprof.Index)
		mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
		mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
		mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
		mux.HandleFunc("/debug/pprof/trace", pprof.Trace)

		pprofSrv = &http.Server{
			Addr:              cfg.PprofAddr,
			Handler:           mux,
			ReadHeaderTimeout: 5 * time.Second,
		}
		go func() {
			slog.Info("starting isolated pprof server", "addr", cfg.PprofAddr)
			if err := pprofSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				slog.Error("pprof server error", "error", err)
			}
		}()
	}

	go func() {
		slog.Info("starting server", "port", cfg.Port, "cors_origins", cfg.CORSAllowedOrigins)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("server error", "error", err)
			os.Exit(1)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop

	slog.Info("shutting down server")
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutdownCancel()
	if pprofSrv != nil {
		if err := pprofSrv.Shutdown(shutdownCtx); err != nil {
			slog.Error("pprof shutdown failed", "error", err)
		}
	}
	if err := srv.Shutdown(shutdownCtx); err != nil {
		slog.Error("graceful shutdown failed", "error", err)
	}
	slog.Info("server stopped")
}
