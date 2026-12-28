package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/adhes14/personal-finance-backend/internal/auth"
	"github.com/adhes14/personal-finance-backend/internal/config"
	"github.com/adhes14/personal-finance-backend/internal/db"
	"github.com/adhes14/personal-finance-backend/internal/server"
	syncengine "github.com/adhes14/personal-finance-backend/internal/sync"
)

type captureMailer struct {
	lastEmail string
	lastURL   string
	lastToken string
}

func (m *captureMailer) SendPasswordReset(_ context.Context, toEmail, resetURL, rawToken string) error {
	m.lastEmail = toEmail
	m.lastURL = resetURL
	m.lastToken = rawToken
	return nil
}

type testEnv struct {
	handler http.Handler
	mailer  *captureMailer
	cleanup func()
}

func setupTestEnv(t *testing.T) *testEnv {
	t.Helper()

	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		dbURL = "postgres://postgres:postgres@localhost:5432/personal_finance?sslmode=disable"
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	pool, err := db.Connect(ctx, dbURL)
	if err != nil {
		t.Fatalf("failed to connect to test database (%s): %v", dbURL, err)
	}

	if err := db.RunMigrations(ctx, pool); err != nil {
		pool.Close()
		t.Fatalf("failed to run migrations: %v", err)
	}

	// Clean tables for isolated test run.
	_, err = pool.Exec(ctx, `
		TRUNCATE TABLE
			reconciliation_checkpoints,
			recurring_templates,
			transactions,
			annual_plans,
			categories,
			exchange_rates,
			accounts,
			password_reset_tokens,
			refresh_tokens,
			users
		CASCADE
	`)
	if err != nil {
		pool.Close()
		t.Fatalf("failed to truncate tables: %v", err)
	}

	mailer := &captureMailer{}
	cfg := config.Config{
		Port:                  "0",
		DatabaseURL:           dbURL,
		JWTSecret:             "test-secret-key-for-integration-tests",
		AccessTokenTTL:        15 * time.Minute,
		RefreshTokenTTL:       30 * 24 * time.Hour,
		PasswordResetTokenTTL: 15 * time.Minute,
		CORSAllowedOrigins:    []string{"http://localhost:5173"},
		CookieSecure:          false,
		CookieSameSite:        http.SameSiteLaxMode,
		AppPublicURL:          "http://localhost:5173",
	}

	tokens := auth.NewTokenManager(cfg.JWTSecret, cfg.AccessTokenTTL)
	authRepo := auth.NewRepository(pool)
	authHandler := auth.NewHandler(
		authRepo, tokens, mailer,
		cfg.RefreshTokenTTL, cfg.PasswordResetTokenTTL,
		cfg.CookieSecure, cfg.CookieSameSite, cfg.AppPublicURL,
	)

	syncRepo := syncengine.NewRepository(pool)
	syncHandler := syncengine.NewHandler(syncRepo)

	router := server.NewRouter(cfg, pool, authHandler, syncHandler, tokens)

	return &testEnv{
		handler: router,
		mailer:  mailer,
		cleanup: func() { pool.Close() },
	}
}

func doJSONRequest(t *testing.T, h http.Handler, method, path string, body any, bearer string, cookies []*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("marshal body: %v", err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

func findRefreshCookie(rr *httptest.ResponseRecorder) *http.Cookie {
	for _, c := range rr.Result().Cookies() {
		if c.Name == auth.RefreshCookieName {
			return c
		}
	}
	return nil
}

func TestAuthLifecycleAndPasswordReset(t *testing.T) {
	env := setupTestEnv(t)
	defer env.cleanup()

	// Healthcheck
	rr := doJSONRequest(t, env.handler, http.MethodGet, "/health", nil, "", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected /health 200, got %d: %s", rr.Code, rr.Body.String())
	}

	// Register
	rr = doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/auth/register", map[string]string{
		"email":         "alice@example.com",
		"password":      "InitialPass123!",
		"base_currency": "BOB",
	}, "", nil)
	if rr.Code != http.StatusCreated {
		t.Fatalf("register failed: %d %s", rr.Code, rr.Body.String())
	}
	var regResp struct {
		AccessToken string    `json:"access_token"`
		User        auth.User `json:"user"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &regResp); err != nil {
		t.Fatalf("unmarshal register response: %v", err)
	}
	if regResp.AccessToken == "" || regResp.User.BaseCurrency != "BOB" {
		t.Fatalf("unexpected register response: %+v", regResp)
	}
	refreshCookie1 := findRefreshCookie(rr)
	if refreshCookie1 == nil || refreshCookie1.Value == "" {
		t.Fatal("expected refresh cookie on register")
	}

	// /me
	rr = doJSONRequest(t, env.handler, http.MethodGet, "/api/v1/auth/me", nil, regResp.AccessToken, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("/me failed: %d %s", rr.Code, rr.Body.String())
	}

	// Refresh rotation
	rr = doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/auth/refresh", nil, "", []*http.Cookie{refreshCookie1})
	if rr.Code != http.StatusOK {
		t.Fatalf("refresh failed: %d %s", rr.Code, rr.Body.String())
	}
	refreshCookie2 := findRefreshCookie(rr)
	if refreshCookie2 == nil || refreshCookie2.Value == refreshCookie1.Value {
		t.Fatal("expected rotated refresh cookie")
	}

	// Reuse of revoked refresh token must fail and revoke active sessions
	rr = doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/auth/refresh", nil, "", []*http.Cookie{refreshCookie1})
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on reused refresh token, got %d", rr.Code)
	}
	rr = doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/auth/refresh", nil, "", []*http.Cookie{refreshCookie2})
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on revoked session after reuse detection, got %d", rr.Code)
	}

	// Login again
	rr = doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/auth/login", map[string]string{
		"email":    "alice@example.com",
		"password": "InitialPass123!",
	}, "", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", rr.Code, rr.Body.String())
	}
	loginCookie := findRefreshCookie(rr)

	// Password reset request + confirm
	rr = doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/auth/password-reset/request", map[string]string{
		"email": "alice@example.com",
	}, "", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("password reset request failed: %d", rr.Code)
	}
	if env.mailer.lastToken == "" {
		t.Fatal("expected mailer to capture reset token")
	}

	rr = doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/auth/password-reset/confirm", map[string]string{
		"token":        env.mailer.lastToken,
		"new_password": "NewStrongPassword456!",
	}, "", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("password reset confirm failed: %d %s", rr.Code, rr.Body.String())
	}

	// Old refresh cookie should be revoked after reset
	rr = doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/auth/refresh", nil, "", []*http.Cookie{loginCookie})
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected old session revoked after password reset, got %d", rr.Code)
	}

	// Single-use token cannot be reused
	rr = doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/auth/password-reset/confirm", map[string]string{
		"token":        env.mailer.lastToken,
		"new_password": "AnotherPassword789!",
	}, "", nil)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 reusing reset token, got %d", rr.Code)
	}

	// Old password fails, new password succeeds
	rr = doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/auth/login", map[string]string{
		"email":    "alice@example.com",
		"password": "InitialPass123!",
	}, "", nil)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected old password to fail, got %d", rr.Code)
	}
	rr = doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/auth/login", map[string]string{
		"email":    "alice@example.com",
		"password": "NewStrongPassword456!",
	}, "", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected new password to succeed, got %d", rr.Code)
	}

	// Logout
	logoutCookie := findRefreshCookie(rr)
	rr = doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/auth/logout", nil, "", []*http.Cookie{logoutCookie})
	if rr.Code != http.StatusNoContent {
		t.Fatalf("expected 204 on logout, got %d", rr.Code)
	}
	rr = doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/auth/refresh", nil, "", []*http.Cookie{logoutCookie})
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after logout, got %d", rr.Code)
	}
}

func TestSyncLWWSoftDeleteAndUserIsolation(t *testing.T) {
	env := setupTestEnv(t)
	defer env.cleanup()

	registerUser := func(email string) (string, uuid.UUID) {
		rr := doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/auth/register", map[string]string{
			"email":    email,
			"password": "Password123!",
		}, "", nil)
		if rr.Code != http.StatusCreated {
			t.Fatalf("register %s failed: %d %s", email, rr.Code, rr.Body.String())
		}
		var out struct {
			AccessToken string    `json:"access_token"`
			User        auth.User `json:"user"`
		}
		if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
			t.Fatalf("unmarshal register: %v", err)
		}
		return out.AccessToken, out.User.ID
	}

	tokenA, _ := registerUser("usera@example.com")
	tokenB, _ := registerUser("userb@example.com")

	acctID := uuid.New()
	t1 := time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)
	t2 := t1.Add(5 * time.Minute)
	tOlder := t1.Add(-5 * time.Minute)
	tDelete := t2.Add(5 * time.Minute)

	// 1. User A pushes new account (with 8-decimal crypto precision)
	req1 := syncengine.SyncRequest{
		Push: syncengine.SyncPayload{
			Accounts: []syncengine.Account{{
				ID:             acctID,
				Name:           "Bitcoin Wallet",
				Type:           "investment",
				CurrencyUnit:   "BTC",
				Precision:      8,
				InitialBalance: "0.12345678",
				CreatedAt:      t1,
				UpdatedAt:      t1,
			}},
		},
	}
	rr := doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/sync", req1, tokenA, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("sync 1 failed: %d %s", rr.Code, rr.Body.String())
	}
	var resp1 syncengine.SyncResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp1); err != nil {
		t.Fatalf("unmarshal sync 1: %v", err)
	}
	if resp1.Stats.PushedAccepted != 1 || len(resp1.Pull.Accounts) != 1 {
		t.Fatalf("unexpected sync 1 stats/pull: %+v", resp1.Stats)
	}
	if resp1.Pull.Accounts[0].InitialBalance != "0.12345678" {
		t.Fatalf("expected 8-decimal precision preserved, got %s", resp1.Pull.Accounts[0].InitialBalance)
	}

	// 2. Incremental pull with no new writes returns 0 records
	reqPullEmpty := syncengine.SyncRequest{LastSyncedAt: &resp1.ServerTime}
	rr = doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/sync", reqPullEmpty, tokenA, nil)
	var respPullEmpty syncengine.SyncResponse
	_ = json.Unmarshal(rr.Body.Bytes(), &respPullEmpty)
	if respPullEmpty.Stats.PulledTotal != 0 {
		t.Fatalf("expected 0 pulled records, got %d", respPullEmpty.Stats.PulledTotal)
	}

	// 3. Stale update (tOlder < t1) must be ignored
	reqStale := syncengine.SyncRequest{
		LastSyncedAt: &resp1.ServerTime,
		Push: syncengine.SyncPayload{
			Accounts: []syncengine.Account{{
				ID:             acctID,
				Name:           "Stale Name",
				Type:           "investment",
				CurrencyUnit:   "BTC",
				Precision:      8,
				InitialBalance: "9.99999999",
				CreatedAt:      t1,
				UpdatedAt:      tOlder,
			}},
		},
	}
	rr = doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/sync", reqStale, tokenA, nil)
	var respStale syncengine.SyncResponse
	_ = json.Unmarshal(rr.Body.Bytes(), &respStale)
	if respStale.Stats.PushedIgnored != 1 || respStale.Stats.PushedAccepted != 0 {
		t.Fatalf("expected stale write ignored, got stats %+v", respStale.Stats)
	}

	// 4. Newer update (t2 > t1) wins
	reqNewer := syncengine.SyncRequest{
		LastSyncedAt: &resp1.ServerTime,
		Push: syncengine.SyncPayload{
			Accounts: []syncengine.Account{{
				ID:             acctID,
				Name:           "Cold Storage BTC",
				Type:           "investment",
				CurrencyUnit:   "BTC",
				Precision:      8,
				InitialBalance: "0.25000000",
				CreatedAt:      t1,
				UpdatedAt:      t2,
			}},
		},
	}
	rr = doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/sync", reqNewer, tokenA, nil)
	var respNewer syncengine.SyncResponse
	_ = json.Unmarshal(rr.Body.Bytes(), &respNewer)
	if respNewer.Stats.PushedAccepted != 1 || len(respNewer.Pull.Accounts) != 1 || respNewer.Pull.Accounts[0].Name != "Cold Storage BTC" {
		t.Fatalf("expected newer write accepted, got %+v", respNewer)
	}

	// 5. User B cannot see User A's account and cannot overwrite it even with a newer timestamp
	reqUserB := syncengine.SyncRequest{
		Push: syncengine.SyncPayload{
			Accounts: []syncengine.Account{{
				ID:             acctID,
				Name:           "Hijacked",
				Type:           "cash",
				CurrencyUnit:   "USD",
				Precision:      2,
				InitialBalance: "0",
				CreatedAt:      t1,
				UpdatedAt:      tDelete.Add(time.Hour),
			}},
		},
	}
	rr = doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/sync", reqUserB, tokenB, nil)
	var respUserB syncengine.SyncResponse
	_ = json.Unmarshal(rr.Body.Bytes(), &respUserB)
	if respUserB.Stats.PushedIgnored != 1 || len(respUserB.Pull.Accounts) != 0 {
		t.Fatalf("expected cross-user overwrite blocked and isolated, got %+v", respUserB)
	}

	// 6. Soft delete propagates via deleted_at
	reqDelete := syncengine.SyncRequest{
		LastSyncedAt: &respNewer.ServerTime,
		Push: syncengine.SyncPayload{
			Accounts: []syncengine.Account{{
				ID:             acctID,
				Name:           "Cold Storage BTC",
				Type:           "investment",
				CurrencyUnit:   "BTC",
				Precision:      8,
				InitialBalance: "0.25000000",
				CreatedAt:      t1,
				UpdatedAt:      tDelete,
				DeletedAt:      &tDelete,
			}},
		},
	}
	rr = doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/sync", reqDelete, tokenA, nil)
	var respDelete syncengine.SyncResponse
	_ = json.Unmarshal(rr.Body.Bytes(), &respDelete)
	if len(respDelete.Pull.Accounts) != 1 || respDelete.Pull.Accounts[0].DeletedAt == nil {
		t.Fatalf("expected soft delete to propagate, got %+v", respDelete)
	}
}
