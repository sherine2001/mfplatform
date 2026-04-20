package tests

import (
	"testing"
	"time"

	"github.com/mfplatform/internal/analytics"
	"github.com/mfplatform/internal/models"
)

func seedFund(t *testing.T, d interface {
	UpsertFund(models.Fund) error
	SetBackfillStatus(int, string) error
}, code int, status string) {
	t.Helper()
	_ = d.UpsertFund(models.Fund{SchemeCode: code, SchemeName: "Fund", AMC: "AMC", Category: "Mid Cap"})
	_ = d.SetBackfillStatus(code, status)
}

// 3A — FundsNeedingBackfill returns only pending/in_progress/failed
func TestPipeline_Resumability(t *testing.T) {
	d := newDB(t)
	seedFund(t, d, 1, "completed")
	seedFund(t, d, 2, "completed")
	seedFund(t, d, 3, "completed")
	seedFund(t, d, 4, "in_progress") // crashed here
	seedFund(t, d, 5, "pending")

	needs, err := d.FundsNeedingBackfill()
	if err != nil {
		t.Fatalf("3A: %v", err)
	}
	if len(needs) != 2 {
		t.Fatalf("3A: expected 2, got %d", len(needs))
	}
	codes := make(map[int]bool)
	for _, f := range needs {
		codes[f.SchemeCode] = true
	}
	if !codes[4] || !codes[5] {
		t.Error("3A: funds 4 and 5 must be retried")
	}
	if codes[1] || codes[2] || codes[3] {
		t.Error("3A: completed funds must NOT be reprocessed")
	}
	t.Logf("3A PASS — {4,5} queued; {1,2,3} skipped")
}

// 3B — Daily sync idempotent: inserting same date twice is a no-op
func TestPipeline_DailySyncNoDuplicates(t *testing.T) {
	d := newDB(t)
	seedFund(t, d, 10, "completed")

	today := time.Now().UTC().Format("2006-01-02")
	_ = d.InsertOrIgnoreNAV(models.NAVRecord{SchemeCode: 10, Date: today, NAV: 100.00})
	_ = d.InsertOrIgnoreNAV(models.NAVRecord{SchemeCode: 10, Date: today, NAV: 999.99})

	records, _ := d.GetNAVHistory(10)
	count := 0
	for _, r := range records {
		if r.Date == today {
			count++
			if r.NAV != 100.00 {
				t.Errorf("3B: NAV overwritten — got %.2f want 100.00", r.NAV)
			}
		}
	}
	if count != 1 {
		t.Errorf("3B: expected 1 record, got %d", count)
	}
	t.Logf("3B PASS — duplicate ignored, original NAV preserved")
}

// 3C — in_progress fund is retried on restart (crash safety)
func TestPipeline_CrashRecovery(t *testing.T) {
	d := newDB(t)
	seedFund(t, d, 20, "in_progress")
	needs, _ := d.FundsNeedingBackfill()
	if len(needs) != 1 || needs[0].SchemeCode != 20 {
		t.Error("3C: in_progress fund must be retried on restart")
	}
	t.Logf("3C PASS — in_progress correctly queued for retry")
}

// 4A — All DB queries complete in <200ms (backs the <200ms HTTP target)
func TestAPI_DBQueryLatency(t *testing.T) {
	d := newDB(t)
	for i := 1; i <= 10; i++ {
		seedFund(t, d, i, "completed")
	}

	check := func(name string, fn func() error) {
		t.Helper()
		start := time.Now()
		if err := fn(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
			t.Errorf("%s: %v exceeds 200ms", name, elapsed)
		} else {
			t.Logf("4A PASS  %-30s %v", name, elapsed)
		}
	}

	check("GetAllFunds", func() error { _, e := d.GetAllFunds(); return e })
	check("GetFundsByFilter", func() error { _, e := d.GetFundsByFilter("", ""); return e })
	check("GetFundByCode", func() error { _, e := d.GetFundByCode(1); return e })
	check("GetAnalytics", func() error { _, e := d.GetAnalytics(1, "3Y"); return e })
	check("GetRankingData", func() error { _, e := d.GetRankingData("Mid Cap", "3Y"); return e })
	check("GetLastSync", func() error { _, _, _, _, e := d.GetLastSync(); return e })
}

// 4B — Pre-computing analytics for 10Y of data finishes in <5s
func TestAPI_PreComputationSpeed(t *testing.T) {
	navs := make([]float64, 3650)
	navs[0] = 100.0
	for i := 1; i < len(navs); i++ {
		navs[i] = navs[i-1] * (1 + float64(i%7-3)*0.002)
	}
	records := buildSeries(99, "2016-01-01", navs)

	start := time.Now()
	results := analytics.Compute(
		models.Fund{SchemeCode: 99, SchemeName: "Perf", AMC: "T", Category: "Mid Cap"},
		records,
	)
	elapsed := time.Since(start)

	if len(results) == 0 {
		t.Fatal("4B: no analytics produced")
	}
	if elapsed > 5*time.Second {
		t.Errorf("4B: took %v, want <5s", elapsed)
	}
	t.Logf("4B PASS — %d records, %d windows computed in %v (API queries will be DB-lookup only)",
		len(records), len(results), elapsed)
}
