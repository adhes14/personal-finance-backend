package config

import (
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config holds runtime configuration loaded from environment variables.
type Config struct {
	Port                  string
	DatabaseURL           string
	JWTSecret             string
	AccessTokenTTL        time.Duration
	RefreshTokenTTL       time.Duration
	PasswordResetTokenTTL time.Duration
	CORSAllowedOrigins    []string
	CookieSecure          bool
	CookieSameSite        http.SameSite
	AppPublicURL          string
	SMTPHost              string
	SMTPPort              string
	SMTPUser              string
	SMTPPass              string
	SMTPFrom              string
	EnablePprof           bool
	PprofAddr             string
}

// Load reads configuration from the environment with safe local defaults.
func Load() Config {
	port := getEnv("PORT", "8080")
	dbURL := getEnv("DATABASE_URL", "postgres://postgres:postgres@localhost:5432/personal_finance?sslmode=disable")
	jwtSecret := os.Getenv("JWT_SECRET")
	if jwtSecret == "" {
		jwtSecret = "dev-insecure-change-me"
		slog.Warn("JWT_SECRET is not set; using insecure development fallback")
	}

	accessTTLMinutes := getEnvInt("ACCESS_TOKEN_TTL_MINUTES", 2880)
	refreshTTLDays := getEnvInt("REFRESH_TOKEN_TTL_DAYS", 30)
	resetTTLMinutes := getEnvInt("PASSWORD_RESET_TTL_MINUTES", 15)

	rawOrigins := getEnv("CORS_ALLOWED_ORIGINS", "http://localhost:5173,http://127.0.0.1:5173")
	var origins []string
	for _, o := range strings.Split(rawOrigins, ",") {
		trimmed := strings.TrimSpace(o)
		if trimmed != "" {
			origins = append(origins, trimmed)
		}
	}

	cookieSecure := getEnvBool("COOKIE_SECURE", false)
	sameSiteStr := strings.ToLower(getEnv("COOKIE_SAMESITE", "lax"))
	var sameSite http.SameSite
	switch sameSiteStr {
	case "none":
		sameSite = http.SameSiteNoneMode
	case "strict":
		sameSite = http.SameSiteStrictMode
	default:
		sameSite = http.SameSiteLaxMode
	}

	if sameSite == http.SameSiteNoneMode && !cookieSecure {
		slog.Warn("COOKIE_SAMESITE=none requires COOKIE_SECURE=true in modern browsers")
	}

	return Config{
		Port:                  port,
		DatabaseURL:           dbURL,
		JWTSecret:             jwtSecret,
		AccessTokenTTL:        time.Duration(accessTTLMinutes) * time.Minute,
		RefreshTokenTTL:       time.Duration(refreshTTLDays) * 24 * time.Hour,
		PasswordResetTokenTTL: time.Duration(resetTTLMinutes) * time.Minute,
		CORSAllowedOrigins:    origins,
		CookieSecure:          cookieSecure,
		CookieSameSite:        sameSite,
		AppPublicURL:          strings.TrimRight(getEnv("APP_PUBLIC_URL", "http://localhost:5173"), "/"),
		SMTPHost:              os.Getenv("SMTP_HOST"),
		SMTPPort:              getEnv("SMTP_PORT", "587"),
		SMTPUser:              os.Getenv("SMTP_USER"),
		SMTPPass:              os.Getenv("SMTP_PASS"),
		SMTPFrom:              getEnv("SMTP_FROM", "noreply@personal-finance.local"),
		EnablePprof:           getEnvBool("ENABLE_PPROF", false),
		PprofAddr:             getEnv("PPROF_ADDR", "127.0.0.1:6060"),
	}
}

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func getEnvInt(key string, fallback int) int {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return fallback
	}
	return n
}

func getEnvBool(key string, fallback bool) bool {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return fallback
	}
	return b
}
