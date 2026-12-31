package ai

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestRateLimiterPerMinuteAndDay(t *testing.T) {
	now := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	limiter := NewRateLimiter(2, 3)
	limiter.now = func() time.Time { return now }

	userA := uuid.New()
	userB := uuid.New()

	// First two requests succeed.
	r1 := limiter.Allow(userA)
	if !r1.Allowed || r1.RemainingToday != 2 {
		t.Fatalf("r1 = %+v, want allowed=true remaining=2", r1)
	}
	r2 := limiter.Allow(userA)
	if !r2.Allowed || r2.RemainingToday != 1 {
		t.Fatalf("r2 = %+v, want allowed=true remaining=1", r2)
	}

	// Third within the same minute is blocked by minute cap.
	r3 := limiter.Allow(userA)
	if r3.Allowed || r3.LimitType != "minute" {
		t.Fatalf("r3 = %+v, want blocked minute", r3)
	}

	// Different user is independent.
	rb := limiter.Allow(userB)
	if !rb.Allowed || rb.RemainingToday != 2 {
		t.Fatalf("rb = %+v, want allowed=true remaining=2", rb)
	}

	// Advance past 1 minute: third daily request succeeds, fourth hits daily cap.
	now = now.Add(61 * time.Second)
	r4 := limiter.Allow(userA)
	if !r4.Allowed || r4.RemainingToday != 0 {
		t.Fatalf("r4 = %+v, want allowed=true remaining=0", r4)
	}

	now = now.Add(61 * time.Second)
	r5 := limiter.Allow(userA)
	if r5.Allowed || r5.LimitType != "day" {
		t.Fatalf("r5 = %+v, want blocked day", r5)
	}

	// Next UTC day resets quota.
	now = time.Date(2027, 1, 1, 0, 0, 1, 0, time.UTC)
	r6 := limiter.Allow(userA)
	if !r6.Allowed || r6.RemainingToday != 2 {
		t.Fatalf("r6 = %+v, want allowed=true remaining=2 after day reset", r6)
	}
}

func TestRateLimiterRemainingToday(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	limiter := NewRateLimiter(5, 2)
	limiter.now = func() time.Time { return now }

	userID := uuid.New()

	rem, capVal := limiter.RemainingToday(userID)
	if rem != 2 || capVal != 2 {
		t.Fatalf("initial RemainingToday = (%d, %d), want (2, 2)", rem, capVal)
	}

	limiter.Allow(userID)
	rem, capVal = limiter.RemainingToday(userID)
	if rem != 1 || capVal != 2 {
		t.Fatalf("after 1 Allow RemainingToday = (%d, %d), want (1, 2)", rem, capVal)
	}

	limiter.Allow(userID)
	rem, capVal = limiter.RemainingToday(userID)
	if rem != 0 || capVal != 2 {
		t.Fatalf("after 2 Allow RemainingToday = (%d, %d), want (0, 2)", rem, capVal)
	}

	// Next UTC day resets remaining count.
	now = time.Date(2027, 1, 1, 0, 0, 5, 0, time.UTC)
	rem, capVal = limiter.RemainingToday(userID)
	if rem != 2 || capVal != 2 {
		t.Fatalf("next day RemainingToday = (%d, %d), want (2, 2)", rem, capVal)
	}
}
