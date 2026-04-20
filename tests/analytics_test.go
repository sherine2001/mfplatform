package tests

import (
	"math"
	"testing"
	"time"

	"github.com/mfplatform/internal/analytics"
	"github.com/mfplatform/internal/models"
)

// buildSeries creates a daily NAV series from startDate with given values.
func buildSeries(code int, startDate string, navs []float64) []models.NAVRecord {
	start, _ := time.Parse("2006-01-02", startDate)
	out := make([]models.NAVRecord, len(navs))
	for i, nav := range navs {
		out[i] = models.NAVRecord{
			SchemeCode: code,
			Date:       start.AddDate(0, 0, i).Format("2006-01-02"),
			NAV:        nav,
		}
	}
	return out
}

func fund(code int) models.Fund {
	return models.Fund{SchemeCode: code, SchemeName: "Test", AMC: "TestAMC", Category: "Mid Cap"}
}

// padToYears forward-fills a series to reach at least N years of data.
func padToYears(records []models.NAVRecord, years int) []models.NAVRecord {
	if len(records) == 0 {
		return nil
	}
	last, _ := time.Parse("2006-01-02", records[len(records)-1].Date)
	first, _ := time.Parse("2006-01-02", records[0].Date)
	need := int(float64(years)*365) - int(last.Sub(first).Hours()/24)
	lastNAV := records[len(records)-1].NAV
	code := records[0].SchemeCode
	for i := 1; i <= need; i++ {
		records = append(records, models.NAVRecord{
			SchemeCode: code,
			Date:       last.AddDate(0, 0, i).Format("2006-01-02"),
			NAV:        lastNAV,
			IsFilled:   true,
		})
	}
	return records
}

// ─────────────────────────────────────────────────────────────────────────────
// 2D — Forward fill: weekends and holidays filled with last known NAV
// ─────────────────────────────────────────────────────────────────────────────
func TestAnalytics_ForwardFill(t *testing.T) {
	// Fri 11-Apr real, Sat/Sun/Mon(holiday) missing, Tue 15-Apr real
	raw := []models.NAVRecord{
		{SchemeCode: 1, Date: "2026-04-11", NAV: 212.10},
		{SchemeCode: 1, Date: "2026-04-15", NAV: 213.80},
	}
	filled := analytics.ForwardFillGaps(1, raw)

	want := map[string]struct {
		nav      float64
		isFilled bool
	}{
		"2026-04-11": {212.10, false},
		"2026-04-12": {212.10, true}, // Saturday
		"2026-04-13": {212.10, true}, // Sunday
		"2026-04-14": {212.10, true}, // Holiday
		"2026-04-15": {213.80, false},
	}

	got := make(map[string]models.NAVRecord, len(filled))
	for _, r := range filled {
		got[r.Date] = r
	}

	for date, exp := range want {
		r, ok := got[date]
		if !ok {
			t.Errorf("2D: missing date %s", date)
			continue
		}
		if math.Abs(r.NAV-exp.nav) > 0.001 {
			t.Errorf("2D: %s NAV=%.3f want=%.3f", date, r.NAV, exp.nav)
		}
		if r.IsFilled != exp.isFilled {
			t.Errorf("2D: %s IsFilled=%v want=%v", date, r.IsFilled, exp.isFilled)
		}
	}
	t.Logf("2D PASS — 3 weekend/holiday gaps correctly forward-filled")
}

// ─────────────────────────────────────────────────────────────────────────────
// 2B — Max drawdown: worst peak-to-trough decline
// ─────────────────────────────────────────────────────────────────────────────
func TestAnalytics_MaxDrawdown(t *testing.T) {
	// NAV: 100 → 120 (peak) → 80 → 130 (new peak) → 100
	// Drawdown at 80:  (80-120)/120  = -33.33%
	// Drawdown at 100: (100-130)/130 = -23.08%
	// Max drawdown = -33.33%
	expected := (80.0 - 120.0) / 120.0 * 100

	// Pad to >3Y so analytics.Compute produces results
	navs := []float64{100, 110, 120, 90, 80, 85, 100, 120, 130, 115, 100}
	records := padToYears(buildSeries(2, "2013-01-01", navs), 4)

	results := analytics.Compute(fund(2), records)
	if len(results) == 0 {
		t.Fatal("2B: no analytics produced")
	}

	// Max drawdown is the same across all windows
	got := results[0].MaxDrawdown
	if math.Abs(got-expected) > 1.0 { // 1% tolerance
		t.Errorf("2B: max drawdown=%.2f, expected≈%.2f", got, expected)
	} else {
		t.Logf("2B PASS — max drawdown=%.2f%% (expected≈%.2f%%)", got, expected)
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// 2C — CAGR: annualised compound return
// ─────────────────────────────────────────────────────────────────────────────
func TestAnalytics_CAGR(t *testing.T) {
	// NAV doubles 100→200 over 3 years:
	// CAGR = 2^(1/3) - 1 ≈ 25.99%
	start, _ := time.Parse("2006-01-02", "2013-01-01")
	days := 3*365 + 40 // slightly more than 3 years
	expectedYears := float64(days) / 365.0
	expectedCAGR := (math.Pow(200.0/100.0, 1.0/expectedYears) - 1) * 100

	navs := make([]float64, days)
	for i := range navs {
		navs[i] = 100 + 100.0*float64(i)/float64(days-1)
	}
	records := buildSeries(3, start.Format("2006-01-02"), navs)

	results := analytics.Compute(fund(3), records)
	var r3y *models.Analytics
	for i := range results {
		if results[i].Window == "3Y" {
			r3y = &results[i]
			break
		}
	}
	if r3y == nil {
		t.Fatal("2C: 3Y analytics not found")
	}
	if math.Abs(r3y.CAGR.Median-expectedCAGR) > 3.0 {
		t.Errorf("2C: CAGR median=%.2f, expected≈%.2f", r3y.CAGR.Median, expectedCAGR)
	} else {
		t.Logf("2C PASS — 3Y CAGR median=%.2f%% (expected≈%.2f%%)", r3y.CAGR.Median, expectedCAGR)
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// 2A — Rolling returns distribution: min ≤ p25 ≤ median ≤ p75 ≤ max
// ─────────────────────────────────────────────────────────────────────────────
func TestAnalytics_RollingReturnsDistribution(t *testing.T) {
	navs := make([]float64, 1500)
	navs[0] = 100.0
	for i := 1; i < len(navs); i++ {
		navs[i] = navs[i-1] * 1.0003
	}
	records := buildSeries(4, "2015-01-01", navs)
	results := analytics.Compute(fund(4), records)

	var r3y *models.Analytics
	for i := range results {
		if results[i].Window == "3Y" {
			r3y = &results[i]
			break
		}
	}
	if r3y == nil {
		t.Fatal("2A: 3Y analytics not found")
	}
	rr := r3y.RollingReturns
	if rr.Min > rr.P25 || rr.P25 > rr.Median || rr.Median > rr.P75 || rr.P75 > rr.Max {
		t.Errorf("2A: order violation — min=%.2f p25=%.2f median=%.2f p75=%.2f max=%.2f",
			rr.Min, rr.P25, rr.Median, rr.P75, rr.Max)
	} else {
		t.Logf("2A PASS — min=%.2f p25=%.2f median=%.2f p75=%.2f max=%.2f",
			rr.Min, rr.P25, rr.Median, rr.P75, rr.Max)
	}
}
