package auth

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

type stubQuotaReader struct {
	remaining int
	limit     int
}

func (s stubQuotaReader) RemainingToday(uuid.UUID) (int, int) {
	return s.remaining, s.limit
}

func TestTokenManagerTokenVersionRoundTrip(t *testing.T) {
	tm := NewTokenManager("super-secret-test-key", 15*time.Minute)
	userID := uuid.New()

	tokenStr, _, err := tm.IssueAccessToken(userID, "user@example.com", 3)
	if err != nil {
		t.Fatalf("IssueAccessToken error: %v", err)
	}

	gotID, gotEmail, gotVersion, err := tm.ParseAccessToken(tokenStr)
	if err != nil {
		t.Fatalf("ParseAccessToken error: %v", err)
	}
	if gotID != userID || gotEmail != "user@example.com" || gotVersion != 3 {
		t.Fatalf("got (%s, %q, %d), want (%s, %q, %d)", gotID, gotEmail, gotVersion, userID, "user@example.com", 3)
	}
}

func TestHandlerBuildAIStatus(t *testing.T) {
	h := &Handler{}
	userID := uuid.New()

	// Unconfigured server.
	st := h.buildAIStatus(userID)
	if st.Configured || st.Reason != "server_not_configured" {
		t.Fatalf("unconfigured status = %+v, want configured=false reason=server_not_configured", st)
	}

	// Configured server with remaining quota.
	h.SetAIConfigured(true)
	h.SetAILimiter(stubQuotaReader{remaining: 7, limit: 50})
	st = h.buildAIStatus(userID)
	if !st.Configured || st.Reason != "" || st.RemainingToday == nil || *st.RemainingToday != 7 || st.DailyLimit == nil || *st.DailyLimit != 50 {
		t.Fatalf("available status = %+v", st)
	}

	// Configured server with exhausted daily quota.
	h.SetAILimiter(stubQuotaReader{remaining: 0, limit: 50})
	st = h.buildAIStatus(userID)
	if !st.Configured || st.Reason != "daily_limit_reached" || st.RemainingToday == nil || *st.RemainingToday != 0 {
		t.Fatalf("exhausted status = %+v", st)
	}
}
