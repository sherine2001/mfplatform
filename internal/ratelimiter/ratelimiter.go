package ratelimiter

import (
	"log"
	"sync"
	"time"

	"github.com/mfplatform/config"
	"github.com/mfplatform/internal/db"
	"github.com/mfplatform/internal/models"
)

// RateLimiter enforces all three mfapi.in limits simultaneously:
//
//	2  req/sec  → HTTP 429
//	50 req/min  → 5-minute block
//	300 req/hour → quota exhausted
//
// State is persisted to DB after every request so it survives restarts.
type RateLimiter struct {
	mu    sync.Mutex
	db    *db.DB
	state *models.RateLimiterState
}

// New loads the persisted state from DB and adjusts stale counters.
func New(database *db.DB) (*RateLimiter, error) {
	state, err := database.LoadRateLimiterState()
	if err != nil {
		return nil, err
	}
	rl := &RateLimiter{db: database, state: state}
	rl.adjustForElapsedTime()
	return rl, nil
}

// Wait blocks until all three limits allow one more request, then records it.
// This is the only function callers invoke — all limit logic lives here.
func (rl *RateLimiter) Wait() {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	for {
		now := time.Now().UTC()
		rl.rollWindows(now)

		secOK := rl.state.RequestsThisSecond < config.MaxPerSecond
		minOK := rl.state.RequestsThisMinute < config.MaxPerMinute
		hrOK := rl.state.RequestsThisHour < config.MaxPerHour

		if secOK && minOK && hrOK {
			break
		}

		wait := rl.waitDuration(now, secOK, minOK, hrOK)
		log.Printf("[RL] waiting %v  (sec=%v min=%v hr=%v)",
			wait.Round(time.Millisecond), secOK, minOK, hrOK)

		rl.mu.Unlock()
		time.Sleep(wait)
		rl.mu.Lock()
	}

	now := time.Now().UTC()
	rl.state.RequestsThisSecond++
	rl.state.RequestsThisMinute++
	rl.state.RequestsThisHour++
	rl.state.LastRequestTime = now

	today := now.Format("2006-01-02")
	if rl.state.TodayDate != today {
		rl.state.APICallsToday = 0
		rl.state.TodayDate = today
	}
	rl.state.APICallsToday++

	// Persist immediately — if we crash after this, counter is still saved
	if err := rl.db.SaveRateLimiterState(rl.state); err != nil {
		log.Printf("[RL] WARN: failed to persist state: %v", err)
	}
}

// State returns a snapshot for /sync/status.
func (rl *RateLimiter) State() models.RateLimiterState {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	return *rl.state
}

// ── internal ──────────────────────────────────────────────────────────────────

func (rl *RateLimiter) rollWindows(now time.Time) {
	s := rl.state
	// Per-second
	if !s.LastRequestTime.IsZero() && now.Sub(s.LastRequestTime) >= time.Second {
		s.RequestsThisSecond = 0
	}
	// Per-minute
	if s.MinuteWindowStart.IsZero() {
		s.MinuteWindowStart = now
	} else if now.Sub(s.MinuteWindowStart) >= time.Minute {
		s.RequestsThisMinute = 0
		s.MinuteWindowStart = now
	}
	// Per-hour
	if s.HourWindowStart.IsZero() {
		s.HourWindowStart = now
	} else if now.Sub(s.HourWindowStart) >= time.Hour {
		s.RequestsThisHour = 0
		s.HourWindowStart = now
	}
}

func (rl *RateLimiter) waitDuration(now time.Time, secOK, minOK, hrOK bool) time.Duration {
	var max time.Duration
	pick := func(d time.Duration) {
		if d > max {
			max = d
		}
	}
	if !secOK {
		pick(rl.state.LastRequestTime.Add(time.Second).Sub(now))
	}
	if !minOK {
		pick(rl.state.MinuteWindowStart.Add(time.Minute).Sub(now))
	}
	if !hrOK {
		pick(rl.state.HourWindowStart.Add(time.Hour).Sub(now))
	}
	if max <= 0 {
		max = 100 * time.Millisecond
	}
	return max
}

// adjustForElapsedTime zeroes counters whose windows expired while the
// process was down, preventing unnecessary waits after a restart.
func (rl *RateLimiter) adjustForElapsedTime() {
	if rl.state.LastRequestTime.IsZero() {
		return
	}
	now := time.Now().UTC()
	elapsed := now.Sub(rl.state.LastRequestTime)

	if elapsed >= time.Second {
		rl.state.RequestsThisSecond = 0
	}
	if elapsed >= time.Minute {
		rl.state.RequestsThisMinute = 0
		rl.state.MinuteWindowStart = now
	}
	if elapsed >= time.Hour {
		rl.state.RequestsThisHour = 0
		rl.state.HourWindowStart = now
	}
	log.Printf("[RL] state restored after restart — elapsed=%v sec=%d min=%d hr=%d today=%d",
		elapsed.Round(time.Second),
		rl.state.RequestsThisSecond, rl.state.RequestsThisMinute,
		rl.state.RequestsThisHour, rl.state.APICallsToday)
}
