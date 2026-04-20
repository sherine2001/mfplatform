package analytics

import (
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/mfplatform/internal/models"
)

type windowDef struct {
	name string
	days int
}

var windows = []windowDef{
	{"1Y", 365},
	{"3Y", 3 * 365},
	{"5Y", 5 * 365},
	{"10Y", 10 * 365},
}

func ForwardFillGaps(schemeCode int, records []models.NAVRecord) []models.NAVRecord {
	if len(records) == 0 {
		return nil
	}
	byDate := make(map[string]float64, len(records))
	for _, r := range records {
		byDate[r.Date] = r.NAV
	}
	start, _ := time.Parse("2006-01-02", records[0].Date)
	end, _ := time.Parse("2006-01-02", records[len(records)-1].Date)

	var filled []models.NAVRecord
	lastNAV := records[0].NAV
	for d := start; !d.After(end); d = d.AddDate(0, 0, 1) {
		dateStr := d.Format("2006-01-02")
		if nav, ok := byDate[dateStr]; ok {
			lastNAV = nav
			filled = append(filled, models.NAVRecord{SchemeCode: schemeCode, Date: dateStr, NAV: nav, IsFilled: false})
		} else {
			filled = append(filled, models.NAVRecord{SchemeCode: schemeCode, Date: dateStr, NAV: lastNAV, IsFilled: true})
		}
	}
	return filled
}

func Compute(fund models.Fund, records []models.NAVRecord) []models.Analytics {
	if len(records) < 2 {
		return nil
	}

	dates := make([]time.Time, len(records))
	navs := make([]float64, len(records))
	for i, r := range records {
		t, err := time.Parse("2006-01-02", r.Date)
		if err != nil {
			continue
		}
		dates[i] = t
		navs[i] = r.NAV
	}

	startDate := dates[0]
	endDate := dates[len(dates)-1]
	totalDays := int(endDate.Sub(startDate).Hours() / 24)

	navDataPoints := 0
	for _, r := range records {
		if !r.IsFilled {
			navDataPoints++
		}
	}

	maxDD := computeMaxDrawdown(navs)

	var results []models.Analytics

	for _, w := range windows {
		if totalDays < w.days+30 {
			continue
		}

		rollingReturns := computeRollingReturns(dates, navs, w.days)
		if len(rollingReturns) == 0 {
			continue
		}

		sort.Float64s(rollingReturns)

		rr := models.RollingStats{
			Min:    round2(rollingReturns[0]),
			Max:    round2(rollingReturns[len(rollingReturns)-1]),
			Median: round2(percentile(rollingReturns, 50)),
			P25:    round2(percentile(rollingReturns, 25)),
			P75:    round2(percentile(rollingReturns, 75)),
		}

		cagr := models.CAGRStats{
			Min:    round2(rollingReturns[0]),
			Max:    round2(rollingReturns[len(rollingReturns)-1]),
			Median: round2(percentile(rollingReturns, 50)),
		}

		results = append(results, models.Analytics{
			FundCode: fmt.Sprintf("%d", fund.SchemeCode),
			FundName: fund.SchemeName,
			Category: fund.Category,
			AMC:      fund.AMC,
			Window:   w.name,
			DataAvailability: models.DataAvailability{
				StartDate:     startDate.Format("2006-01-02"),
				EndDate:       endDate.Format("2006-01-02"),
				TotalDays:     totalDays,
				NAVDataPoints: navDataPoints,
			},
			RollingPeriodsAnalyzed: len(rollingReturns),
			RollingReturns:         rr,
			MaxDrawdown:            round2(maxDD),
			CAGR:                   cagr,
			ComputedAt:             time.Now().UTC(),
		})
	}

	return results
}

func computeRollingReturns(dates []time.Time, navs []float64, windowDays int) []float64 {
	years := float64(windowDays) / 365.0
	wDuration := time.Duration(windowDays) * 24 * time.Hour
	endDate := dates[len(dates)-1]

	var returns []float64
	for i := 0; i < len(dates); i++ {
		targetEnd := dates[i].Add(wDuration)
		if targetEnd.After(endDate) {
			break
		}
		endNAV, found := closestNAV(dates, navs, targetEnd, 10)
		if !found {
			continue
		}
		cagr := computeCAGR(navs[i], endNAV, years)
		returns = append(returns, cagr)
	}
	return returns
}

func closestNAV(dates []time.Time, navs []float64, target time.Time, maxDriftDays int) (float64, bool) {
	maxDrift := time.Duration(maxDriftDays) * 24 * time.Hour
	best := -1
	bestDiff := time.Duration(math.MaxInt64)
	for i, d := range dates {
		diff := d.Sub(target)
		if diff < 0 {
			diff = -diff
		}
		if diff < bestDiff {
			bestDiff = diff
			best = i
		}
	}
	if best < 0 || bestDiff > maxDrift {
		return 0, false
	}
	return navs[best], true
}

func computeCAGR(startNAV, endNAV, years float64) float64 {
	if startNAV <= 0 || years <= 0 {
		return 0
	}
	return (math.Pow(endNAV/startNAV, 1/years) - 1) * 100
}

func computeMaxDrawdown(navs []float64) float64 {
	if len(navs) == 0 {
		return 0
	}
	peak := navs[0]
	maxDD := 0.0
	for _, nav := range navs {
		if nav > peak {
			peak = nav
		}
		if peak > 0 {
			dd := (nav - peak) / peak * 100
			if dd < maxDD {
				maxDD = dd
			}
		}
	}
	return maxDD
}

func percentile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	if p <= 0 {
		return sorted[0]
	}
	if p >= 100 {
		return sorted[len(sorted)-1]
	}
	idx := (p / 100) * float64(len(sorted)-1)
	lo := int(math.Floor(idx))
	hi := int(math.Ceil(idx))
	if lo == hi {
		return sorted[lo]
	}
	frac := idx - float64(lo)
	return sorted[lo]*(1-frac) + sorted[hi]*frac
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}
// SortOldestFirst sorts NAV records ascending by date (oldest first).
func SortOldestFirst(records []models.NAVRecord) {
	sort.Slice(records, func(i, j int) bool {
		return records[i].Date < records[j].Date
	})
}

// FilterToYears keeps only records within the last N years from the most recent date.
func FilterToYears(records []models.NAVRecord, years int) []models.NAVRecord {
	if len(records) == 0 {
		return nil
	}
	latest, _ := time.Parse("2006-01-02", records[len(records)-1].Date)
	cutoff := latest.AddDate(-years, 0, 0).Format("2006-01-02")
	var filtered []models.NAVRecord
	for _, r := range records {
		if r.Date >= cutoff {
			filtered = append(filtered, r)
		}
	}
	return filtered
}

// ParseAPIDate converts "DD-MM-YYYY" (mfapi.in format) to "YYYY-MM-DD".
func ParseAPIDate(d string) (string, error) {
	t, err := time.Parse("02-01-2006", d)
	if err != nil {
		return "", err
	}
	return t.Format("2006-01-02"), nil
}