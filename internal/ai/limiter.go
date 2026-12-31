package ai

import (
	"sync"
	"time"

	"github.com/google/uuid"
)

// RateLimitResult describes the outcome of a rate limit check for a user.
type RateLimitResult struct {
	Allowed        bool
	RetryAfter     time.Duration
	RemainingToday int
	LimitType      string // "minute" | "day" | ""
}

type userBucket struct {
	minuteHits []time.Time
	dayKey     string
	dayCount   int
}

// RateLimiter enforces per-user sliding-window minute limits and UTC daily quotas in memory.
type RateLimiter struct {
	mu        sync.Mutex
	perMinute int
	perDay    int
	now       func() time.Time
	buckets   map[uuid.UUID]*userBucket
}

// NewRateLimiter constructs a RateLimiter with positive per-minute and per-day caps.
func NewRateLimiter(perMinute, perDay int) *RateLimiter {
	if perMinute <= 0 {
		perMinute = 10
	}
	if perDay <= 0 {
		perDay = 50
	}
	return &RateLimiter{
		perMinute: perMinute,
		perDay:    perDay,
		now:       func() time.Time { return time.Now().UTC() },
		buckets:   make(map[uuid.UUID]*userBucket),
	}
}

// Allow checks and records one request for userID.
func (l *RateLimiter) Allow(userID uuid.UUID) RateLimitResult {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now().UTC()
	dayKey := now.Format("2006-01-02")
	cutoff := now.Add(-1 * time.Minute)

	// Opportunistically purge stale buckets when map grows large.
	if len(l.buckets) > 1024 {
		for id, b := range l.buckets {
			if b.dayKey != dayKey && len(b.minuteHits) == 0 {
				delete(l.buckets, id)
				continue
			}
			if b.dayKey != dayKey && b.minuteHits[len(b.minuteHits)-1].Before(cutoff) {
				delete(l.buckets, id)
			}
		}
	}

	b, ok := l.buckets[userID]
	if !ok {
		b = &userBucket{dayKey: dayKey}
		l.buckets[userID] = b
	}

	if b.dayKey != dayKey {
		b.dayKey = dayKey
		b.dayCount = 0
	}

	// Keep only timestamps within the trailing 60-second window.
	kept := b.minuteHits[:0]
	for _, ts := range b.minuteHits {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	b.minuteHits = kept

	if b.dayCount >= l.perDay {
		nextMidnight := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, time.UTC)
		return RateLimitResult{
			Allowed:        false,
			RetryAfter:     nextMidnight.Sub(now),
			RemainingToday: 0,
			LimitType:      "day",
		}
	}

	if len(b.minuteHits) >= l.perMinute {
		retryAfter := b.minuteHits[0].Add(1 * time.Minute).Sub(now)
		if retryAfter < time.Second {
			retryAfter = time.Second
		}
		return RateLimitResult{
			Allowed:        false,
			RetryAfter:     retryAfter,
			RemainingToday: l.perDay - b.dayCount,
			LimitType:      "minute",
		}
	}

	b.minuteHits = append(b.minuteHits, now)
	b.dayCount++

	return RateLimitResult{
		Allowed:        true,
		RetryAfter:     0,
		RemainingToday: l.perDay - b.dayCount,
	}
}

// RemainingToday returns the user's remaining requests for the current UTC day and the configured daily cap.
func (l *RateLimiter) RemainingToday(userID uuid.UUID) (remaining int, dailyLimit int) {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now().UTC()
	dayKey := now.Format("2006-01-02")

	b, ok := l.buckets[userID]
	if !ok || b.dayKey != dayKey {
		return l.perDay, l.perDay
	}

	rem := l.perDay - b.dayCount
	if rem < 0 {
		rem = 0
	}
	return rem, l.perDay
}

