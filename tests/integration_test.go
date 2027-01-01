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
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/adhes14/personal-finance-backend/internal/admin"
	"github.com/adhes14/personal-finance-backend/internal/auth"
	"github.com/adhes14/personal-finance-backend/internal/config"
	"github.com/adhes14/personal-finance-backend/internal/db"
	"github.com/adhes14/personal-finance-backend/internal/server"
	syncengine "github.com/adhes14/personal-finance-backend/internal/sync"
)

type captureMailer struct {
	lastEmail        string
	lastURL          string
	lastToken        string
	lastTempPassword string
}

func (m *captureMailer) SendPasswordReset(_ context.Context, toEmail, resetURL, rawToken string) error {
	m.lastEmail = toEmail
	m.lastURL = resetURL
	m.lastToken = rawToken
	return nil
}

func (m *captureMailer) SendTemporaryPassword(_ context.Context, toEmail, _ string, tempPassword, loginURL string, _ bool) error {
	m.lastEmail = toEmail
	m.lastURL = loginURL
	m.lastTempPassword = tempPassword
	return nil
}

func (m *captureMailer) IsSMTPConfigured() bool {
	return true
}

type testEnv struct {
	handler  http.Handler
	mailer   *captureMailer
	pool     *pgxpool.Pool
	authRepo *auth.Repository
	cleanup  func()
}

func setupTestEnv(t testing.TB) *testEnv {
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
			monthly_closings,
			reconciliation_checkpoints,
			recurring_templates,
			transactions,
			debt_profiles,
			annual_plans,
			categories,
			exchange_rates,
			accounts,
			access_requests,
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
	syncHandler := syncengine.NewHandler(syncRepo, authRepo)

	adminRepo := admin.NewRepository(pool)
	adminHandler := admin.NewHandler(adminRepo, mailer, cfg.AppPublicURL)

	router := server.NewRouter(cfg, pool, authHandler, syncHandler, tokens, authRepo, adminHandler)

	return &testEnv{
		handler:  router,
		mailer:   mailer,
		pool:     pool,
		authRepo: authRepo,
		cleanup:  func() { pool.Close() },
	}
}

func doJSONRequest(t testing.TB, h http.Handler, method, path string, body any, bearer string, cookies []*http.Cookie) *httptest.ResponseRecorder {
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
		AccessToken  string    `json:"access_token"`
		RefreshToken string    `json:"refresh_token"`
		User         auth.User `json:"user"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &regResp); err != nil {
		t.Fatalf("unmarshal register response: %v", err)
	}
	if regResp.AccessToken == "" || regResp.RefreshToken == "" || regResp.User.BaseCurrency != "BOB" {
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

	// Refresh rotation via cookie
	rr = doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/auth/refresh", nil, "", []*http.Cookie{refreshCookie1})
	if rr.Code != http.StatusOK {
		t.Fatalf("refresh failed: %d %s", rr.Code, rr.Body.String())
	}
	var refreshResp1 struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &refreshResp1); err != nil {
		t.Fatalf("unmarshal refresh response: %v", err)
	}
	if refreshResp1.RefreshToken == "" || refreshResp1.RefreshToken == regResp.RefreshToken {
		t.Fatal("expected rotated refresh_token in body")
	}
	refreshCookie2 := findRefreshCookie(rr)
	if refreshCookie2 == nil || refreshCookie2.Value == refreshCookie1.Value {
		t.Fatal("expected rotated refresh cookie")
	}

	// Refresh rotation via JSON body fallback (no cookie)
	rr = doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/auth/refresh", map[string]string{
		"refresh_token": refreshResp1.RefreshToken,
	}, "", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("body refresh failed: %d %s", rr.Code, rr.Body.String())
	}
	var refreshResp2 struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &refreshResp2); err != nil {
		t.Fatalf("unmarshal body refresh response: %v", err)
	}
	if refreshResp2.RefreshToken == "" || refreshResp2.RefreshToken == refreshResp1.RefreshToken {
		t.Fatal("expected rotated refresh_token in body fallback response")
	}
	refreshCookie2 = findRefreshCookie(rr)
	if refreshCookie2 == nil || refreshCookie2.Value == "" {
		t.Fatal("expected refreshed cookie on body fallback")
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

	// Logout via JSON body fallback
	rr = doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/auth/login", map[string]string{
		"email":    "alice@example.com",
		"password": "NewStrongPassword456!",
	}, "", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected re-login to succeed, got %d", rr.Code)
	}
	var bodyLoginResp struct {
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &bodyLoginResp); err != nil || bodyLoginResp.RefreshToken == "" {
		t.Fatalf("expected refresh_token on login, err=%v", err)
	}
	rr = doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/auth/logout", map[string]string{
		"refresh_token": bodyLoginResp.RefreshToken,
	}, "", nil)
	if rr.Code != http.StatusNoContent {
		t.Fatalf("expected 204 on body logout, got %d", rr.Code)
	}
	rr = doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/auth/refresh", map[string]string{
		"refresh_token": bodyLoginResp.RefreshToken,
	}, "", nil)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after body logout, got %d", rr.Code)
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

func TestRegisterSeedsDefaultCategoriesAndUpdateBaseCurrency(t *testing.T) {
	env := setupTestEnv(t)
	defer env.cleanup()

	rr := doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/auth/register", map[string]string{
		"email":         "seeduser@example.com",
		"password":      "SeedPass123!",
		"base_currency": "USD",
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

	// Register a second user to verify isolation of seeded categories.
	rr2 := doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/auth/register", map[string]string{
		"email":    "other@example.com",
		"password": "OtherPass123!",
	}, "", nil)
	if rr2.Code != http.StatusCreated {
		t.Fatalf("register second user failed: %d %s", rr2.Code, rr2.Body.String())
	}

	// Initial sync pulls seeded categories for the first user only.
	rr = doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/sync", syncengine.SyncRequest{}, regResp.AccessToken, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("initial sync failed: %d %s", rr.Code, rr.Body.String())
	}

	var syncResp syncengine.SyncResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &syncResp); err != nil {
		t.Fatalf("unmarshal sync response: %v", err)
	}

	if len(syncResp.Pull.Categories) == 0 {
		t.Fatal("expected default starter categories to be seeded on register")
	}

	typesSeen := map[string]bool{}
	parentIDs := map[uuid.UUID]bool{}
	subCount := 0
	for _, cat := range syncResp.Pull.Categories {
		if cat.UserID != regResp.User.ID {
			t.Fatalf("category %s leaked across users: got %s want %s", cat.ID, cat.UserID, regResp.User.ID)
		}
		typesSeen[cat.Type] = true
		if cat.ParentID == nil {
			parentIDs[cat.ID] = true
		} else {
			subCount++
		}
	}

	for _, typ := range []string{"income", "expense", "savings", "investment", "debt"} {
		if !typesSeen[typ] {
			t.Fatalf("expected seeded category type %q", typ)
		}
	}
	if subCount == 0 {
		t.Fatal("expected seeded subcategories with parent_id")
	}
	for _, cat := range syncResp.Pull.Categories {
		if cat.ParentID != nil && !parentIDs[*cat.ParentID] {
			t.Fatalf("subcategory %q references missing or non-root parent %s", cat.Name, *cat.ParentID)
		}
	}

	// PATCH /api/v1/auth/me updates base_currency
	rr = doJSONRequest(t, env.handler, http.MethodPatch, "/api/v1/auth/me", map[string]string{
		"base_currency": "bob",
	}, regResp.AccessToken, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("PATCH /me failed: %d %s", rr.Code, rr.Body.String())
	}
	var patchResp struct {
		User auth.User `json:"user"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &patchResp); err != nil {
		t.Fatalf("unmarshal PATCH /me response: %v", err)
	}
	if patchResp.User.BaseCurrency != "BOB" {
		t.Fatalf("expected normalized BOB base_currency, got %q", patchResp.User.BaseCurrency)
	}

	// GET /api/v1/auth/me reflects updated base_currency
	rr = doJSONRequest(t, env.handler, http.MethodGet, "/api/v1/auth/me", nil, regResp.AccessToken, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /me failed: %d %s", rr.Code, rr.Body.String())
	}
	var meResp struct {
		User auth.User `json:"user"`
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &meResp)
	if meResp.User.BaseCurrency != "BOB" {
		t.Fatalf("expected GET /me base_currency BOB, got %q", meResp.User.BaseCurrency)
	}

	// Invalid values rejected with 400
	for _, bad := range []string{"", "INVALID_CURRENCY_TOO_LONG", "U"} {
		rr = doJSONRequest(t, env.handler, http.MethodPatch, "/api/v1/auth/me", map[string]string{
			"base_currency": bad,
		}, regResp.AccessToken, nil)
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for base_currency %q, got %d: %s", bad, rr.Code, rr.Body.String())
		}
	}
}

func TestSyncPhase3PlanningTransactionsAndRecurring(t *testing.T) {
	env := setupTestEnv(t)
	defer env.cleanup()

	rr := doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/auth/register", map[string]string{
		"email":         "phase3@example.com",
		"password":      "StrongPass123!",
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

	now := time.Now().UTC().Truncate(time.Millisecond)
	catID := uuid.New()
	fromAccID := uuid.New()
	toAccID := uuid.New()
	planDefaultID := uuid.New()
	planOverrideID := uuid.New()
	tplID := uuid.New()
	txDualID := uuid.New()
	txRecID := uuid.New()
	toAmount := "100.00000000"
	implicitRate := "10.00000000"

	pushReq := syncengine.SyncRequest{
		Push: syncengine.SyncPayload{
			AnnualPlans: []syncengine.AnnualPlan{
				{
					ID:            planDefaultID,
					UserID:        regResp.User.ID,
					CategoryID:    catID,
					Year:          2026,
					Month:         1,
					PlannedAmount: "1200.00000000",
					IsOverride:    false,
					CreatedAt:     now,
					UpdatedAt:     now,
				},
				{
					ID:            planOverrideID,
					UserID:        regResp.User.ID,
					CategoryID:    catID,
					Year:          2026,
					Month:         6,
					PlannedAmount: "1500.00000000",
					IsOverride:    true,
					CreatedAt:     now,
					UpdatedAt:     now,
				},
			},
			RecurringTemplates: []syncengine.RecurringTemplate{
				{
					ID:            tplID,
					UserID:        regResp.User.ID,
					Name:          "Monthly Rent",
					Type:          "expense",
					AccountID:     fromAccID,
					CategoryID:    &catID,
					DefaultAmount: "1200.00000000",
					DayOfMonth:    31,
					Note:          "Apartment",
					IsActive:      true,
					CreatedAt:     now,
					UpdatedAt:     now,
				},
			},
			Transactions: []syncengine.Transaction{
				{
					ID:                 txDualID,
					UserID:             regResp.User.ID,
					Type:               "transfer",
					AccountID:          fromAccID,
					ToAccountID:        &toAccID,
					Amount:             "1000.00000000",
					ToAmount:           &toAmount,
					FrozenExchangeRate: "1.00000000",
					ImplicitRate:       &implicitRate,
					TransactionDate:    now,
					Note:               "Buy USDC",
					CreatedAt:          now,
					UpdatedAt:          now,
				},
				{
					ID:                  txRecID,
					UserID:              regResp.User.ID,
					Type:                "expense",
					AccountID:           fromAccID,
					CategoryID:          &catID,
					Amount:              "1250.00000000",
					FrozenExchangeRate:  "1.00000000",
					TransactionDate:     now,
					Note:                "Apartment",
					RecurringTemplateID: &tplID,
					CreatedAt:           now,
					UpdatedAt:           now,
				},
			},
		},
	}

	rr = doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/sync", pushReq, regResp.AccessToken, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("phase 3 push sync failed: %d %s", rr.Code, rr.Body.String())
	}
	var syncResp syncengine.SyncResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &syncResp); err != nil {
		t.Fatalf("unmarshal sync response: %v", err)
	}
	if syncResp.Stats.PushedAccepted != 5 {
		t.Fatalf("expected 5 accepted pushes, got %d", syncResp.Stats.PushedAccepted)
	}
	if len(syncResp.Pull.AnnualPlans) != 2 {
		t.Fatalf("expected 2 annual plans, got %d", len(syncResp.Pull.AnnualPlans))
	}
	if len(syncResp.Pull.RecurringTemplates) != 1 {
		t.Fatalf("expected 1 recurring template, got %d", len(syncResp.Pull.RecurringTemplates))
	}
	if len(syncResp.Pull.Transactions) != 2 {
		t.Fatalf("expected 2 transactions, got %d", len(syncResp.Pull.Transactions))
	}

	var foundDual bool
	for _, tx := range syncResp.Pull.Transactions {
		if tx.ID == txDualID {
			foundDual = true
			if tx.ImplicitRate == nil || *tx.ImplicitRate != "10.00000000" {
				t.Fatalf("expected implicit_rate 10.00000000, got %v", tx.ImplicitRate)
			}
			if tx.ToAmount == nil || *tx.ToAmount != "100.00000000" {
				t.Fatalf("expected to_amount 100.00000000, got %v", tx.ToAmount)
			}
		}
	}
	if !foundDual {
		t.Fatal("dual-unit transfer not returned in pull")
	}

	// Verify LWW soft-delete on annual plan override
	deletedAt := now.Add(5 * time.Second)
	delReq := syncengine.SyncRequest{
		LastSyncedAt: &syncResp.ServerTime,
		Push: syncengine.SyncPayload{
			AnnualPlans: []syncengine.AnnualPlan{
				{
					ID:            planOverrideID,
					UserID:        regResp.User.ID,
					CategoryID:    catID,
					Year:          2026,
					Month:         6,
					PlannedAmount: "1500.00000000",
					IsOverride:    true,
					CreatedAt:     now,
					UpdatedAt:     deletedAt,
					DeletedAt:     &deletedAt,
				},
			},
		},
	}
	rr = doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/sync", delReq, regResp.AccessToken, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("soft-delete sync failed: %d %s", rr.Code, rr.Body.String())
	}
	var delResp syncengine.SyncResponse
	_ = json.Unmarshal(rr.Body.Bytes(), &delResp)
	if len(delResp.Pull.AnnualPlans) != 1 || delResp.Pull.AnnualPlans[0].DeletedAt == nil {
		t.Fatalf("expected soft-deleted annual plan in delta pull, got %+v", delResp.Pull.AnnualPlans)
	}
}

func TestPhase4ReconciliationSync(t *testing.T) {
	env := setupTestEnv(t)
	defer env.cleanup()

	rr := doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/auth/register", map[string]string{
		"email":         "phase4@example.com",
		"password":      "StrongPass123!",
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

	now := time.Now().UTC().Truncate(time.Millisecond)
	bankAccID := uuid.New()
	invAccID := uuid.New()
	adjTxID := uuid.New()
	valTxID := uuid.New()
	cpExactID := uuid.New()
	cpAdjID := uuid.New()
	cpValID := uuid.New()

	pushReq := syncengine.SyncRequest{
		Push: syncengine.SyncPayload{
			Transactions: []syncengine.Transaction{
				{
					ID:                 adjTxID,
					UserID:             regResp.User.ID,
					Type:               "adjustment",
					AccountID:          bankAccID,
					Amount:             "-54.50000000",
					FrozenExchangeRate: "1.00000000",
					TransactionDate:    now,
					Note:               "Bank fee adjustment",
					CreatedAt:          now,
					UpdatedAt:          now,
				},
				{
					ID:                 valTxID,
					UserID:             regResp.User.ID,
					Type:               "valuation",
					AccountID:          invAccID,
					Amount:             "0.00250000",
					FrozenExchangeRate: "660000.00000000",
					TransactionDate:    now,
					Note:               "Portfolio valuation gain",
					CreatedAt:          now,
					UpdatedAt:          now,
				},
			},
			ReconciliationCheckpoints: []syncengine.ReconciliationCheckpoint{
				{
					ID:            cpExactID,
					UserID:        regResp.User.ID,
					AccountID:     bankAccID,
					ReconciledAt:  now,
					SystemBalance: "1000.00000000",
					ActualBalance: "1000.00000000",
					Difference:    "0.00000000",
					Note:          "Exact match",
					CreatedAt:     now,
					UpdatedAt:     now,
				},
				{
					ID:                      cpAdjID,
					UserID:                  regResp.User.ID,
					AccountID:               bankAccID,
					ReconciledAt:            now,
					SystemBalance:           "1000.00000000",
					ActualBalance:           "945.50000000",
					Difference:              "-54.50000000",
					AdjustmentTransactionID: &adjTxID,
					Note:                    "Bank fee",
					CreatedAt:               now,
					UpdatedAt:               now,
				},
				{
					ID:                      cpValID,
					UserID:                  regResp.User.ID,
					AccountID:               invAccID,
					ReconciledAt:            now,
					SystemBalance:           "0.10000000",
					ActualBalance:           "0.10250000",
					Difference:              "0.00250000",
					AdjustmentTransactionID: &valTxID,
					Note:                    "BTC mark-to-market",
					CreatedAt:               now,
					UpdatedAt:               now,
				},
			},
		},
	}

	rr = doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/sync", pushReq, regResp.AccessToken, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("phase 4 push sync failed: %d %s", rr.Code, rr.Body.String())
	}
	var syncResp syncengine.SyncResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &syncResp); err != nil {
		t.Fatalf("unmarshal sync response: %v", err)
	}
	if syncResp.Stats.PushedAccepted != 5 {
		t.Fatalf("expected 5 accepted pushes, got %d", syncResp.Stats.PushedAccepted)
	}
	if len(syncResp.Pull.Transactions) != 2 {
		t.Fatalf("expected 2 adjustment/valuation transactions, got %d", len(syncResp.Pull.Transactions))
	}
	if len(syncResp.Pull.ReconciliationCheckpoints) != 3 {
		t.Fatalf("expected 3 reconciliation checkpoints, got %d", len(syncResp.Pull.ReconciliationCheckpoints))
	}

	var foundAdj, foundVal bool
	for _, tx := range syncResp.Pull.Transactions {
		if tx.ID == adjTxID && tx.Type == "adjustment" && tx.Amount == "-54.50000000" {
			foundAdj = true
		}
		if tx.ID == valTxID && tx.Type == "valuation" && tx.Amount == "0.00250000" {
			foundVal = true
		}
	}
	if !foundAdj || !foundVal {
		t.Fatalf("missing expected adjustment/valuation transactions in pull: %+v", syncResp.Pull.Transactions)
	}

	var foundLinkedCP bool
	for _, cp := range syncResp.Pull.ReconciliationCheckpoints {
		if cp.ID == cpAdjID && cp.AdjustmentTransactionID != nil && *cp.AdjustmentTransactionID == adjTxID {
			foundLinkedCP = true
		}
	}
	if !foundLinkedCP {
		t.Fatal("expected checkpoint linked to adjustment transaction ID")
	}

	// Verify LWW soft-delete on reconciliation checkpoint
	deletedAt := now.Add(5 * time.Second)
	delReq := syncengine.SyncRequest{
		LastSyncedAt: &syncResp.ServerTime,
		Push: syncengine.SyncPayload{
			ReconciliationCheckpoints: []syncengine.ReconciliationCheckpoint{
				{
					ID:            cpExactID,
					UserID:        regResp.User.ID,
					AccountID:     bankAccID,
					ReconciledAt:  now,
					SystemBalance: "1000.00000000",
					ActualBalance: "1000.00000000",
					Difference:    "0.00000000",
					Note:          "Exact match",
					CreatedAt:     now,
					UpdatedAt:     deletedAt,
					DeletedAt:     &deletedAt,
				},
			},
		},
	}
	rr = doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/sync", delReq, regResp.AccessToken, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("phase 4 soft-delete sync failed: %d %s", rr.Code, rr.Body.String())
	}
	var delResp syncengine.SyncResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &delResp); err != nil {
		t.Fatalf("unmarshal delete sync response: %v", err)
	}
	if len(delResp.Pull.ReconciliationCheckpoints) != 1 || delResp.Pull.ReconciliationCheckpoints[0].DeletedAt == nil {
		t.Fatalf("expected soft-deleted checkpoint in delta pull, got %+v", delResp.Pull.ReconciliationCheckpoints)
	}
}

func TestDebtManagementSync(t *testing.T) {
	env := setupTestEnv(t)
	defer env.cleanup()

	rr := doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/auth/register", map[string]string{
		"email":         "debtuser@example.com",
		"password":      "strong-password-123",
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
		t.Fatalf("unmarshal register: %v", err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	debtAccID := uuid.New()
	bankAccID := uuid.New()
	catPrincipalID := uuid.New()
	catInterestID := uuid.New()
	debtProfileID := uuid.New()
	groupID := uuid.New()
	txPrincipalID := uuid.New()
	txInterestID := uuid.New()
	compPrincipal := "principal"
	compInterest := "interest"

	pushReq := syncengine.SyncRequest{
		Push: syncengine.SyncPayload{
			Accounts: []syncengine.Account{
				{
					ID:             debtAccID,
					UserID:         regResp.User.ID,
					Name:           "Personal Loan",
					Type:           "debt",
					CurrencyUnit:   "BOB",
					Precision:      2,
					InitialBalance: "8500.00000000",
					CreatedAt:      now,
					UpdatedAt:      now,
				},
				{
					ID:             bankAccID,
					UserID:         regResp.User.ID,
					Name:           "Main Bank",
					Type:           "bank",
					CurrencyUnit:   "BOB",
					Precision:      2,
					InitialBalance: "10000.00000000",
					CreatedAt:      now,
					UpdatedAt:      now,
				},
			},
			DebtProfiles: []syncengine.DebtProfile{
				{
					ID:                    debtProfileID,
					UserID:                regResp.User.ID,
					AccountID:             debtAccID,
					Name:                  "Short Term Loan",
					Status:                "active",
					PrincipalAmount:       "8500.00000000",
					AnnualInterestRate:    "12.000000",
					TermMonths:            6,
					ScheduleType:          "french",
					InsuranceMode:         "fixed_monthly",
					InsuranceValue:        "25.00000000",
					PrepaymentMode:        "reduce_installment",
					DisbursementDate:      now,
					FirstPaymentDate:      now.AddDate(0, 1, 0),
					DisbursementAccountID: &bankAccID,
					PrincipalCategoryID:   catPrincipalID,
					InterestCategoryID:    &catInterestID,
					LinkGoalOnPayment:     true,
					AutoSyncPlan:          true,
					Note:                  "Bank loan",
					CreatedAt:             now,
					UpdatedAt:             now,
				},
			},
			Transactions: []syncengine.Transaction{
				{
					ID:                 txPrincipalID,
					UserID:             regResp.User.ID,
					Type:               "transfer",
					AccountID:          bankAccID,
					ToAccountID:        &debtAccID,
					CategoryID:         &catPrincipalID,
					Amount:             "1400.00000000",
					FrozenExchangeRate: "1.00000000",
					TransactionDate:    now,
					Note:               "Installment 1 principal",
					DebtProfileID:      &debtProfileID,
					DebtPaymentGroupID: &groupID,
					DebtComponent:      &compPrincipal,
					CreatedAt:          now,
					UpdatedAt:          now,
				},
				{
					ID:                 txInterestID,
					UserID:             regResp.User.ID,
					Type:               "expense",
					AccountID:          bankAccID,
					CategoryID:         &catInterestID,
					Amount:             "85.00000000",
					FrozenExchangeRate: "1.00000000",
					TransactionDate:    now,
					Note:               "Installment 1 interest",
					DebtProfileID:      &debtProfileID,
					DebtPaymentGroupID: &groupID,
					DebtComponent:      &compInterest,
					CreatedAt:          now,
					UpdatedAt:          now,
				},
			},
		},
	}

	rr = doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/sync", pushReq, regResp.AccessToken, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("debt push sync failed: %d %s", rr.Code, rr.Body.String())
	}
	var syncResp syncengine.SyncResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &syncResp); err != nil {
		t.Fatalf("unmarshal debt sync response: %v", err)
	}
	if len(syncResp.Pull.DebtProfiles) != 1 {
		t.Fatalf("expected 1 debt_profile in pull, got %d", len(syncResp.Pull.DebtProfiles))
	}
	dp := syncResp.Pull.DebtProfiles[0]
	if dp.ID != debtProfileID || dp.ScheduleType != "french" || dp.InsuranceMode != "fixed_monthly" {
		t.Fatalf("unexpected debt_profile pulled: %+v", dp)
	}
	if len(syncResp.Pull.Transactions) != 2 {
		t.Fatalf("expected 2 linked debt transactions, got %d", len(syncResp.Pull.Transactions))
	}
	for _, tx := range syncResp.Pull.Transactions {
		if tx.DebtProfileID == nil || *tx.DebtProfileID != debtProfileID {
			t.Fatalf("expected debt_profile_id on tx %s, got %+v", tx.ID, tx)
		}
		if tx.DebtPaymentGroupID == nil || *tx.DebtPaymentGroupID != groupID {
			t.Fatalf("expected debt_payment_group_id on tx %s, got %+v", tx.ID, tx)
		}
		if tx.DebtComponent == nil || (*tx.DebtComponent != "principal" && *tx.DebtComponent != "interest") {
			t.Fatalf("unexpected debt_component on tx %s: %+v", tx.ID, tx.DebtComponent)
		}
	}
}

func TestCashflowClosingAndPlanDirectionSync(t *testing.T) {
	env := setupTestEnv(t)
	defer env.cleanup()

	ctx := context.Background()
	pwHash, err := auth.HashPassword("StrongPass1!")
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	if _, err := env.authRepo.CreateUser(ctx, "closeuser@example.com", pwHash, "BOB"); err != nil {
		t.Fatalf("create user: %v", err)
	}

	rr := doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/auth/login", map[string]string{
		"email":    "closeuser@example.com",
		"password": "StrongPass1!",
	}, "", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", rr.Code, rr.Body.String())
	}
	var regResp struct {
		AccessToken string    `json:"access_token"`
		User        auth.User `json:"user"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &regResp); err != nil {
		t.Fatalf("unmarshal login: %v", err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	invCatID := uuid.New()
	planOutID := uuid.New()
	planInID := uuid.New()
	closingID := uuid.New()
	orphanTxID := uuid.New() // Verify no cross-table FK error on monthly_closings

	pushReq := syncengine.SyncRequest{
		Push: syncengine.SyncPayload{
			AnnualPlans: []syncengine.AnnualPlan{
				{
					ID:            planOutID,
					UserID:        regResp.User.ID,
					CategoryID:    invCatID,
					Year:          2026,
					Month:         3,
					PlannedAmount: "1500.00000000",
					IsOverride:    false,
					FlowDirection: "default",
					CreatedAt:     now,
					UpdatedAt:     now,
				},
				{
					ID:            planInID,
					UserID:        regResp.User.ID,
					CategoryID:    invCatID,
					Year:          2026,
					Month:         8,
					PlannedAmount: "5000.00000000",
					IsOverride:    true,
					FlowDirection: "inflow",
					CreatedAt:     now,
					UpdatedAt:     now,
				},
			},
			MonthlyClosings: []syncengine.MonthlyClosing{
				{
					ID:                      closingID,
					UserID:                  regResp.User.ID,
					Year:                    2026,
					Month:                   3,
					BaseCurrency:            "BOB",
					SchemaVersion:           3,
					OpeningSavings:          "10000.00000000",
					IncomeActual:            "8000.00000000",
					ExpenseActual:           "4500.00000000",
					DebtInflowActual:        "2000.00000000",
					DebtOutflowActual:       "1000.00000000",
					InvestmentInflowActual:  "500.00000000",
					InvestmentOutflowActual: "1500.00000000",
					AdjustmentsActual:       "0.00000000",
					ClosingSavings:          "13500.00000000",
					ReconciledAtClose:       true,
					TotalSavedFromBudget:    "0.00000000",
					TotalRolledOver:         "350.00000000",
					TotalDrawnFromSavings:   "0.00000000",
					NetResult:               "3500.00000000",
					ItemsJSON:               json.RawMessage(`[{"category_id":"` + invCatID.String() + `","category_type":"investment","action":"rollover","to_rollover_amount":"350.00"}]`),
					SavingsTransactionID:    &orphanTxID,
					Note:                    "March V3 close",
					ClosedAt:                now,
					CreatedAt:               now,
					UpdatedAt:               now,
				},
			},
		},
	}

	rr = doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/sync", pushReq, regResp.AccessToken, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("v3 closing push sync failed: %d %s", rr.Code, rr.Body.String())
	}
	var syncResp syncengine.SyncResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &syncResp); err != nil {
		t.Fatalf("unmarshal v3 sync response: %v", err)
	}

	if len(syncResp.Pull.AnnualPlans) != 2 {
		t.Fatalf("expected 2 annual plans in pull, got %d", len(syncResp.Pull.AnnualPlans))
	}
	dirs := map[uuid.UUID]string{}
	for _, p := range syncResp.Pull.AnnualPlans {
		dirs[p.ID] = p.FlowDirection
	}
	if dirs[planOutID] != "default" || dirs[planInID] != "inflow" {
		t.Fatalf("unexpected annual plan flow directions: %+v", dirs)
	}

	if len(syncResp.Pull.MonthlyClosings) != 1 {
		t.Fatalf("expected 1 monthly closing in pull, got %d", len(syncResp.Pull.MonthlyClosings))
	}
	mc := syncResp.Pull.MonthlyClosings[0]
	if mc.SchemaVersion != 3 || !mc.ReconciledAtClose {
		t.Fatalf("expected schema_version=3 and reconciled_at_close=true, got %+v", mc)
	}
	if mc.OpeningSavings != "10000.00000000" || mc.ClosingSavings != "13500.00000000" || mc.DebtInflowActual != "2000.00000000" || mc.InvestmentInflowActual != "500.00000000" {
		t.Fatalf("unexpected monthly closing cashflow fields: %+v", mc)
	}
}



