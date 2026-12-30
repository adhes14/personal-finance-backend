package tests

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/adhes14/personal-finance-backend/internal/admin"
	"github.com/adhes14/personal-finance-backend/internal/auth"
)

func TestAdminAndAccessRequestWorkflow(t *testing.T) {
	env := setupTestEnv(t)
	defer env.cleanup()

	// 1. Public registration must be disabled.
	rr := doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/auth/register", map[string]string{
		"email":         "blocked@example.com",
		"password":      "StrongPass1!",
		"base_currency": "USD",
	}, "", nil)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("expected /register to return 403, got %d: %s", rr.Code, rr.Body.String())
	}

	// 2. Seed an admin user via DB promotion (matching production onboarding flow).
	ctx := context.Background()
	adminHash, err := auth.HashPassword("AdminPass1!")
	if err != nil {
		t.Fatalf("hash admin password: %v", err)
	}
	adminUser, err := env.authRepo.CreateUser(ctx, "admin@example.com", adminHash, "USD")
	if err != nil {
		t.Fatalf("create admin seed user: %v", err)
	}
	if _, err := env.pool.Exec(ctx, `UPDATE users SET role = 'admin', full_name = 'System Admin' WHERE id = $1`, adminUser.ID); err != nil {
		t.Fatalf("promote admin: %v", err)
	}

	rr = doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/auth/login", map[string]string{
		"email":    "admin@example.com",
		"password": "AdminPass1!",
	}, "", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("admin login failed: %d %s", rr.Code, rr.Body.String())
	}
	var adminLogin struct {
		AccessToken string    `json:"access_token"`
		User        auth.User `json:"user"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &adminLogin); err != nil {
		t.Fatalf("unmarshal admin login: %v", err)
	}
	if adminLogin.User.Role != auth.RoleAdmin {
		t.Fatalf("expected admin role, got %q", adminLogin.User.Role)
	}

	// 3. New user submits an access request.
	rr = doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/auth/access-requests", map[string]string{
		"email":         "newuser@example.com",
		"full_name":     "New User",
		"base_currency": "BOB",
		"note":          "I want to manage my budget",
	}, "", nil)
	if rr.Code != http.StatusCreated {
		t.Fatalf("submit access request failed: %d %s", rr.Code, rr.Body.String())
	}
	var reqResp struct {
		Request auth.AccessRequest `json:"request"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &reqResp); err != nil {
		t.Fatalf("unmarshal access request: %v", err)
	}

	// Duplicate pending request must be rejected with 409.
	rr = doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/auth/access-requests", map[string]string{
		"email":         "newuser@example.com",
		"full_name":     "New User",
		"base_currency": "BOB",
	}, "", nil)
	if rr.Code != http.StatusConflict {
		t.Fatalf("expected 409 for duplicate pending request, got %d: %s", rr.Code, rr.Body.String())
	}

	// 4. Admin checks dashboard KPIs (1 pending request, 1 active user).
	rr = doJSONRequest(t, env.handler, http.MethodGet, "/api/v1/admin/dashboard", nil, adminLogin.AccessToken, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("get admin dashboard failed: %d %s", rr.Code, rr.Body.String())
	}
	var dash admin.DashboardData
	if err := json.Unmarshal(rr.Body.Bytes(), &dash); err != nil {
		t.Fatalf("unmarshal dashboard: %v", err)
	}
	if dash.KPIs.TotalUsers != 1 || dash.KPIs.ActiveUsers != 1 || dash.KPIs.PendingAccessRequests != 1 {
		t.Fatalf("unexpected dashboard KPIs: %+v", dash.KPIs)
	}

	// 5. Admin approves the access request with an auto-generated temporary password.
	rr = doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/admin/access-requests/"+reqResp.Request.ID.String()+"/approve", map[string]string{}, adminLogin.AccessToken, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("approve access request failed: %d %s", rr.Code, rr.Body.String())
	}
	var approveResp admin.TemporaryPasswordResult
	if err := json.Unmarshal(rr.Body.Bytes(), &approveResp); err != nil {
		t.Fatalf("unmarshal approve response: %v", err)
	}
	if approveResp.TemporaryPassword == "" || !approveResp.User.MustChangePassword {
		t.Fatalf("expected temp password and must_change_password=true, got %+v", approveResp)
	}

	// 6. New user logs in with temporary password -> sync & admin endpoints must return 403.
	rr = doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/auth/login", map[string]string{
		"email":    "newuser@example.com",
		"password": approveResp.TemporaryPassword,
	}, "", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("new user login with temp password failed: %d %s", rr.Code, rr.Body.String())
	}
	var userLogin struct {
		AccessToken string    `json:"access_token"`
		User        auth.User `json:"user"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &userLogin); err != nil {
		t.Fatalf("unmarshal new user login: %v", err)
	}
	if !userLogin.User.MustChangePassword {
		t.Fatal("expected must_change_password=true on first login")
	}

	rr = doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/sync", map[string]any{}, userLogin.AccessToken, nil)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("expected /sync 403 while must_change_password=true, got %d: %s", rr.Code, rr.Body.String())
	}

	// Weak password change must be rejected.
	rr = doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/auth/change-password", map[string]string{
		"current_password": approveResp.TemporaryPassword,
		"new_password":     "weakpass",
	}, userLogin.AccessToken, nil)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for weak password, got %d: %s", rr.Code, rr.Body.String())
	}

	// Strong password change succeeds and clears must_change_password.
	rr = doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/auth/change-password", map[string]string{
		"current_password": approveResp.TemporaryPassword,
		"new_password":     "MyNewSecure1!",
	}, userLogin.AccessToken, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("change password failed: %d %s", rr.Code, rr.Body.String())
	}
	var changedLogin struct {
		AccessToken string    `json:"access_token"`
		User        auth.User `json:"user"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &changedLogin); err != nil {
		t.Fatalf("unmarshal change password response: %v", err)
	}
	if changedLogin.User.MustChangePassword {
		t.Fatal("expected must_change_password=false after password change")
	}

	// Regular user can now sync, but cannot access admin routes.
	rr = doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/sync", map[string]any{}, changedLogin.AccessToken, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected /sync 200 after password change, got %d: %s", rr.Code, rr.Body.String())
	}
	rr = doJSONRequest(t, env.handler, http.MethodGet, "/api/v1/admin/dashboard", nil, changedLogin.AccessToken, nil)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("expected /admin/dashboard 403 for standard user, got %d: %s", rr.Code, rr.Body.String())
	}

	// 7. Admin deactivates the user -> existing JWT is immediately rejected with 403.
	inactive := false
	rr = doJSONRequest(t, env.handler, http.MethodPatch, "/api/v1/admin/users/"+userLogin.User.ID.String(), map[string]any{
		"is_active": inactive,
	}, adminLogin.AccessToken, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("deactivate user failed: %d %s", rr.Code, rr.Body.String())
	}
	rr = doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/sync", map[string]any{}, changedLogin.AccessToken, nil)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("expected deactivated user /sync to return 403, got %d: %s", rr.Code, rr.Body.String())
	}

	// Admin cannot deactivate self.
	rr = doJSONRequest(t, env.handler, http.MethodPatch, "/api/v1/admin/users/"+adminUser.ID.String(), map[string]any{
		"is_active": false,
	}, adminLogin.AccessToken, nil)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when admin tries to deactivate self, got %d", rr.Code)
	}

	// 8. Admin creates a user directly and rejects a separate request.
	rr = doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/admin/users", map[string]string{
		"email":         "direct@example.com",
		"full_name":     "Direct User",
		"base_currency": "USD",
		"role":          "user",
	}, adminLogin.AccessToken, nil)
	if rr.Code != http.StatusCreated {
		t.Fatalf("admin create user failed: %d %s", rr.Code, rr.Body.String())
	}

	// Admin resets password of direct user -> must_change_password stays true.
	var directResp admin.TemporaryPasswordResult
	if err := json.Unmarshal(rr.Body.Bytes(), &directResp); err != nil {
		t.Fatalf("unmarshal direct create response: %v", err)
	}
	rr = doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/admin/users/"+directResp.User.ID.String()+"/reset-password", map[string]string{}, adminLogin.AccessToken, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("admin reset password failed: %d %s", rr.Code, rr.Body.String())
	}

	// Verify reject flow with a second access request.
	rr = doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/auth/access-requests", map[string]string{
		"email":         "rejectme@example.com",
		"full_name":     "Reject Me",
		"base_currency": "USD",
	}, "", nil)
	if rr.Code != http.StatusCreated {
		t.Fatalf("submit rejectable request failed: %d %s", rr.Code, rr.Body.String())
	}
	var rejectReq struct {
		Request struct {
			ID uuid.UUID `json:"id"`
		} `json:"request"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &rejectReq); err != nil {
		t.Fatalf("unmarshal reject request: %v", err)
	}
	rr = doJSONRequest(t, env.handler, http.MethodPost, "/api/v1/admin/access-requests/"+rejectReq.Request.ID.String()+"/reject", map[string]string{
		"reason": "Unknown applicant",
	}, adminLogin.AccessToken, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("reject access request failed: %d %s", rr.Code, rr.Body.String())
	}
}
