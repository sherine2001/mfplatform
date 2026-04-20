package tests

import (
	"os"
	"sync"
	"testing"
	"time"

	"github.com/mfplatform/internal/db"
	"github.com/mfplatform/internal/ratelimiter"
)

func newDB(t *testing.T) *db.DB {
	t.Helper()
	d, err := db.New(t.TempDir() + "/test.db")
	if err != nil {
		t.Fatalf("newDB: %v", err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

// ─────────────────────────────────────────────────────────────────────────────
// 1A — Per-second limit: 3rd request must be held until next second
// ─────────────────────────────────────────────────────────────────────────────
func TestRateLimit_PerSecond(t *testing.T) {
	rl, _ := ratelimiter.New(newDB(t))

	ts := make([]time.Time, 3)
	for i := range ts {
		rl.Wait()
		ts[i] = time.Now()
	}

	gap12 := ts[1].Sub(ts[0])
	gap23 := ts[2].Sub(ts[1])

	// Requests 1 and 2 land in the same second window
	if gap12 > 200*time.Millisecond {
		t.Errorf("1A: req1→req2 gap %v, want <200ms", gap12)
	}
	// Request 3 must be delayed ~1 second
	if gap23 < 900*time.Millisecond {
		t.Errorf("1A: req3 fired too soon — gap %v, want ≥900ms", gap23)
	}
	t.Logf("1A PASS — gap1→2=%v  gap2→3=%v", gap12.Round(time.Millisecond), gap23.Round(time.Millisecond))
}

// ─────────────────────────────────────────────────────────────────────────────
// 1D — All three counters must stay within limits after N requests
// ─────────────────────────────────────────────────────────────────────────────
func TestRateLimit_AllThreeLimits(t *testing.T) {
	rl, _ := ratelimiter.New(newDB(t))

	rl.Wait()
	rl.Wait()

	s := rl.State()
	if s.RequestsThisSecond > 2 {
		t.Errorf("1D: second counter %d > limit 2", s.RequestsThisSecond)
	}
	if s.RequestsThisMinute > 50 {
		t.Errorf("1D: minute counter %d > limit 50", s.RequestsThisMinute)
	}
	if s.RequestsThisHour > 300 {
		t.Errorf("1D: hour counter %d > limit 300", s.RequestsThisHour)
	}
	t.Logf("1D PASS — sec=%d  min=%d  hr=%d",
		s.RequestsThisSecond, s.RequestsThisMinute, s.RequestsThisHour)
}

// ─────────────────────────────────────────────────────────────────────────────
// 1E — Concurrent goroutines must never exceed 2 req/sec
// ─────────────────────────────────────────────────────────────────────────────
func TestRateLimit_ConcurrentAccess(t *testing.T) {
	rl, _ := ratelimiter.New(newDB(t))

	const n = 6
	var mu sync.Mutex
	var stamps []time.Time

	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rl.Wait()
			mu.Lock()
			stamps = append(stamps, time.Now())
			mu.Unlock()
		}()
	}
	wg.Wait()

	// Sort
	for i := 0; i < len(stamps)-1; i++ {
		for j := i + 1; j < len(stamps); j++ {
			if stamps[j].Before(stamps[i]) {
				stamps[i], stamps[j] = stamps[j], stamps[i]
			}
		}
	}

	// No 1-second window may contain more than 2 timestamps
	for i, anchor := range stamps {
		count := 0
		for _, ts := range stamps {
			diff := ts.Sub(anchor)
			if diff >= 0 && diff < time.Second {
				count++
			}
		}
		if count > 2 {
			t.Errorf("1E: stamp[%d] window has %d requests (limit 2)", i, count)
		}
	}
	t.Logf("1E PASS — no per-second violations across %d concurrent requests", n)
}

// ─────────────────────────────────────────────────────────────────────────────
// 1F — State survives restart (DB save + reload)
// ─────────────────────────────────────────────────────────────────────────────
func TestRateLimit_StatePersistence(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/rl.db"

	// First process: send 3 requests
	d1, _ := db.New(path)
	rl1, _ := ratelimiter.New(d1)
	for i := 0; i < 3; i++ {
		rl1.Wait()
	}
	before := rl1.State()
	d1.Close()

	// Simulated restart: new process reads same DB
	d2, _ := db.New(path)
	defer d2.Close()
	defer os.RemoveAll(dir)

	rl2, _ := ratelimiter.New(d2)
	after := rl2.State()

	if after.APICallsToday != before.APICallsToday {
		t.Errorf("1F: APICallsToday — before=%d after=%d",
			before.APICallsToday, after.APICallsToday)
	}
	if after.RequestsThisHour > before.RequestsThisHour {
		t.Errorf("1F: hour counter grew on reload — before=%d after=%d",
			before.RequestsThisHour, after.RequestsThisHour)
	}
	t.Logf("1F PASS — APICallsToday=%d  hr=%d→%d",
		after.APICallsToday, before.RequestsThisHour, after.RequestsThisHour)
}
