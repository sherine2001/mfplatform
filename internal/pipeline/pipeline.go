package pipeline

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/mfplatform/config"
	"github.com/mfplatform/internal/analytics"
	"github.com/mfplatform/internal/db"
	"github.com/mfplatform/internal/models"
	"github.com/mfplatform/internal/ratelimiter"
)

// Pipeline orchestrates four phases:
//
//  1. Discovery    — 1 GET /mf/search?q= per fund (10 requests total)
//                    finds the real scheme code by name search + keyword filter
//  2. Backfill     — 1 GET /mf/{code} per fund, runs once per fund
//  3. Daily sync   — 1 GET /mf/{code}/latest per fund per day
//  4. Analytics    — zero API calls, pure computation from stored NAV
//
// Total API calls: 20 on first run (10 search + 10 history), 10 per day after.
type Pipeline struct {
	db     *db.DB
	rl     *ratelimiter.RateLimiter
	client *http.Client
	sem    chan struct{} // prevents concurrent syncs
}

func New(database *db.DB, rl *ratelimiter.RateLimiter) *Pipeline {
	return &Pipeline{
		db:     database,
		rl:     rl,
		client: &http.Client{Timeout: 30 * time.Second},
		sem:    make(chan struct{}, 1),
	}
}

// ── Public entry points ───────────────────────────────────────────────────────

// RunBackfill is called on every startup.
// Idempotent — completed funds are skipped.
// Resumable — in_progress and failed funds are retried.
func (p *Pipeline) RunBackfill() error {
	log.Println("[Pipeline] RunBackfill starting...")

	// Step 1 — Discover scheme codes for any funds not yet in DB.
	// Uses GET /mf/search?q= — 1 targeted request per fund.
	// Already-discovered funds are skipped.
	if err := p.discoverMissingFunds(); err != nil {
		return fmt.Errorf("discovery: %w", err)
	}

	// Step 2 — Backfill any funds missing NAV history.
	// pending     = not yet started
	// in_progress = crashed mid-fetch, retry it
	// failed      = errored last time, retry it
	needs, err := p.db.FundsNeedingBackfill()
	if err != nil {
		return err
	}
	if len(needs) == 0 {
		log.Println("[Pipeline] All funds already backfilled.")
	} else {
		log.Printf("[Pipeline] Backfilling %d fund(s)...", len(needs))
		for _, f := range needs {
			if err := p.backfillFund(f); err != nil {
				log.Printf("[Pipeline] ERROR backfilling %d: %v", f.SchemeCode, err)
				_ = p.db.SetBackfillStatus(f.SchemeCode, "failed")
			}
		}
	}

	// Step 3 — Pre-compute analytics for all completed funds.
	return p.recomputeAll()
}

// RunDailySync fetches today's NAV for all 10 funds and refreshes analytics.
// Called by the 6 PM IST cron job every weekday.
func (p *Pipeline) RunDailySync() {
	select {
	case p.sem <- struct{}{}: // acquire — skip if already running
		defer func() { <-p.sem }()
	default:
		log.Println("[Pipeline] Sync already running — skipped.")
		return
	}

	logID, _ := p.db.StartSyncLog("scheduled")
	synced, failed := 0, 0

	log.Println("[Pipeline] Daily sync started...")
	funds, err := p.db.GetAllFunds()
	if err != nil {
		log.Printf("[Pipeline] ERROR loading funds: %v", err)
		_ = p.db.FinishSyncLog(logID, 0, 0, "failed")
		return
	}

	for _, f := range funds {
		if f.BackfillStatus != "completed" {
			continue
		}
		if err := p.syncLatest(f); err != nil {
			log.Printf("[Pipeline] sync error %d: %v", f.SchemeCode, err)
			failed++
		} else {
			synced++
		}
	}

	_ = p.recomputeAll()
	_ = p.db.FinishSyncLog(logID, synced, failed, "completed")
	log.Printf("[Pipeline] Daily sync done — synced=%d failed=%d", synced, failed)
}

// TriggerManualSync is called by POST /sync/trigger (runs async).
func (p *Pipeline) TriggerManualSync() {
	go p.RunDailySync()
}

// ── Phase 1: Discovery ────────────────────────────────────────────────────────

// discoverMissingFunds searches for the scheme code of each target fund
// that is not yet stored in the DB.
//
// Endpoint: GET /mf/search?q=<query>
// Returns a small list of matching schemes — we filter by keywords to
// find the exact one.
//
// 1 request per undiscovered fund — fast and targeted.
func (p *Pipeline) discoverMissingFunds() error {
	count, err := p.db.FundCount()
	if err != nil {
		return err
	}
	if count >= len(config.TargetFunds) {
		log.Printf("[Pipeline] All %d fund codes already in DB — skipping discovery.", count)
		return nil
	}

	// Load already-discovered codes so we don't re-search them
	existing, err := p.db.GetAllFunds()
	if err != nil {
		return err
	}
	existingCodes := make(map[int]bool)
	for _, f := range existing {
		existingCodes[f.SchemeCode] = true
	}

	log.Printf("[Pipeline] Discovering scheme codes (%d already found, %d remaining)...",
		len(existing), len(config.TargetFunds)-len(existing))

	found := 0
	for _, target := range config.TargetFunds {
		// Search for this specific fund using its search query
		scheme, err := p.searchFund(target)
		if err != nil {
			log.Printf("[Pipeline] WARN: search failed for [%s / %s]: %v",
				target.AMC, target.Category, err)
			continue
		}
		if scheme == nil {
			log.Printf("[Pipeline] WARN: no match found for [%s / %s]",
				target.AMC, target.Category)
			continue
		}

		// Skip if this code was already stored (from a previous partial run)
		if existingCodes[scheme.SchemeCode] {
			log.Printf("[Pipeline] Fund [%d] already in DB — skipping", scheme.SchemeCode)
			found++
			continue
		}

		if err := p.db.UpsertFund(models.Fund{
			SchemeCode: scheme.SchemeCode,
			SchemeName: scheme.SchemeName,
			AMC:        target.AMC,
			Category:   target.Category,
		}); err != nil {
			log.Printf("[Pipeline] ERROR storing fund %d: %v", scheme.SchemeCode, err)
			continue
		}

		log.Printf("[Pipeline] ✓ [%d] %s", scheme.SchemeCode, scheme.SchemeName)
		found++
	}

	log.Printf("[Pipeline] Discovery complete: %d/%d funds found", found, len(config.TargetFunds))
	return nil
}

// searchFund sends GET /mf/search?q=<target.SearchQ> and returns the scheme
// whose name matches ALL of target.Keywords (case-insensitive).
func (p *Pipeline) searchFund(target config.TargetFund) (*models.SchemeRef, error) {
	p.rl.Wait()

	searchURL := fmt.Sprintf("%s/mf/search?q=%s",
		config.MFAPIBase, url.QueryEscape(target.SearchQ))

	body, err := p.get(searchURL)
	if err != nil {
		return nil, err
	}

	var results []models.SchemeRef
	if err := json.Unmarshal(body, &results); err != nil {
		return nil, fmt.Errorf("unmarshal search results: %w", err)
	}

	if len(results) == 0 {
		return nil, nil
	}

	// Filter results: scheme name must contain ALL keywords
	for i := range results {
		name := strings.ToLower(results[i].SchemeName)
		match := true
		for _, kw := range target.Keywords {
			if !strings.Contains(name, strings.ToLower(kw)) {
				match = false
				break
			}
		}
		if match {
			return &results[i], nil
		}
	}

	// Log what we got back to help debug non-matches
	log.Printf("[Pipeline] Search returned %d results for %q but none matched keywords %v",
		len(results), target.SearchQ, target.Keywords)
	for i, r := range results {
		if i >= 5 {
			break
		}
		log.Printf("[Pipeline]   candidate: [%d] %s", r.SchemeCode, r.SchemeName)
	}

	return nil, nil
}

// ── Phase 2: Backfill ─────────────────────────────────────────────────────────

// backfillFund fetches full NAV history for one fund, fills gaps, stores 10 years.
//
// Resumability sequence:
//  1. Mark in_progress BEFORE the API call — crash → restart retries this fund
//  2. Fetch, process, store
//  3. Mark completed AFTER everything is stored — only here means success
func (p *Pipeline) backfillFund(fund models.Fund) error {
	log.Printf("[Pipeline] Backfilling %d (%s)...", fund.SchemeCode, fund.SchemeName)

	// Mark in_progress FIRST — if we crash here, restart will retry this fund
	if err := p.db.SetBackfillStatus(fund.SchemeCode, "in_progress"); err != nil {
		return err
	}

	// Idempotency: if NAV data already exists just mark completed and return
	has, err := p.db.HasNAVHistory(fund.SchemeCode)
	if err != nil {
		return err
	}
	if has {
		log.Printf("[Pipeline] Fund %d already has NAV history → marking completed", fund.SchemeCode)
		return p.db.SetBackfillStatus(fund.SchemeCode, "completed")
	}

	// Fetch full NAV history (1 request per fund)
	apiResp, err := p.fetchFullHistory(fund.SchemeCode)
	if err != nil {
		return err
	}

	// Store fund house metadata from API response
	_ = p.db.UpdateFundMeta(fund.SchemeCode, apiResp.Meta.FundHouse)

	// Convert → sort oldest-first → forward fill gaps → filter 10Y → store
	raw := toNAVRecords(fund.SchemeCode, apiResp.Data)
	analytics.SortOldestFirst(raw)
	filled := analytics.ForwardFillGaps(fund.SchemeCode, raw)
	tenYear := analytics.FilterToYears(filled, config.NAVYears)

	if len(tenYear) == 0 {
		return fmt.Errorf("no data in last %dY for fund %d", config.NAVYears, fund.SchemeCode)
	}

	if err := p.db.BulkInsertNAV(tenYear); err != nil {
		return fmt.Errorf("bulk insert: %w", err)
	}

	last := tenYear[len(tenYear)-1]
	_ = p.db.UpdateFundLatestNAV(fund.SchemeCode, last.NAV, last.Date)

	// Mark completed LAST — atomicity guarantee for resumability
	if err := p.db.SetBackfillStatus(fund.SchemeCode, "completed"); err != nil {
		return err
	}

	log.Printf("[Pipeline] ✓ Fund %d: %d records stored", fund.SchemeCode, len(tenYear))
	return nil
}

// ── Phase 3: Daily Incremental Sync ──────────────────────────────────────────

// syncLatest fetches only today's NAV and inserts if the date is new.
// Comparing dates before inserting prevents duplicates if sync runs twice.
func (p *Pipeline) syncLatest(fund models.Fund) error {
	p.rl.Wait()

	url := fmt.Sprintf("%s/mf/%d/latest", config.MFAPIBase, fund.SchemeCode)
	body, err := p.get(url)
	if err != nil {
		return err
	}

	var resp models.MFAPIResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return fmt.Errorf("unmarshal: %w", err)
	}
	if len(resp.Data) == 0 {
		return fmt.Errorf("empty response for fund %d", fund.SchemeCode)
	}

	dateStr, err := analytics.ParseAPIDate(resp.Data[0].Date)
	if err != nil {
		return err
	}

	// Skip if already stored for this date — makes sync idempotent
	lastDate, err := p.db.GetLastNAVDate(fund.SchemeCode)
	if err != nil {
		return err
	}
	if lastDate >= dateStr {
		log.Printf("[Pipeline] Fund %d already current (%s)", fund.SchemeCode, lastDate)
		return nil
	}

	nav, err := strconv.ParseFloat(resp.Data[0].NAV, 64)
	if err != nil {
		return fmt.Errorf("parse nav: %w", err)
	}

	if err := p.db.InsertOrIgnoreNAV(models.NAVRecord{
		SchemeCode: fund.SchemeCode, Date: dateStr, NAV: nav,
	}); err != nil {
		return err
	}

	_ = p.db.UpdateFundLatestNAV(fund.SchemeCode, nav, dateStr)

	// Drop records older than 10 years — keeps DB size constant over time
	cutoff := time.Now().UTC().AddDate(-config.NAVYears, 0, 0).Format("2006-01-02")
	_ = p.db.DeleteOldNAV(fund.SchemeCode, cutoff)

	log.Printf("[Pipeline] Fund %d updated: %.4f on %s", fund.SchemeCode, nav, dateStr)
	return nil
}

// ── Phase 4: Analytics ────────────────────────────────────────────────────────

func (p *Pipeline) recomputeAll() error {
	funds, err := p.db.GetAllFunds()
	if err != nil {
		return err
	}
	for _, f := range funds {
		if f.BackfillStatus != "completed" {
			continue
		}
		if err := p.computeAnalytics(f); err != nil {
			log.Printf("[Pipeline] analytics error %d: %v", f.SchemeCode, err)
		}
	}
	return nil
}

func (p *Pipeline) computeAnalytics(fund models.Fund) error {
	records, err := p.db.GetNAVHistory(fund.SchemeCode)
	if err != nil || len(records) < 2 {
		return err
	}
	results := analytics.Compute(fund, records)
	for _, a := range results {
		if err := p.db.UpsertAnalytics(a); err != nil {
			return fmt.Errorf("upsert analytics %s/%s: %w", a.FundCode, a.Window, err)
		}
	}
	log.Printf("[Pipeline] Analytics: fund %d — %d window(s)", fund.SchemeCode, len(results))
	return nil
}

// ── HTTP helpers ──────────────────────────────────────────────────────────────

func (p *Pipeline) get(url string) ([]byte, error) {
	log.Printf("[Pipeline] GET %s", url)
	resp, err := p.client.Get(url)
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests {
		return nil, fmt.Errorf("429 rate limited: %s", url)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("status %d: %s", resp.StatusCode, url)
	}
	return io.ReadAll(resp.Body)
}

func (p *Pipeline) fetchFullHistory(code int) (*models.MFAPIResponse, error) {
	p.rl.Wait()
	body, err := p.get(fmt.Sprintf("%s/mf/%d", config.MFAPIBase, code))
	if err != nil {
		return nil, err
	}
	var r models.MFAPIResponse
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, fmt.Errorf("unmarshal history: %w", err)
	}
	return &r, nil
}

func toNAVRecords(schemeCode int, data []models.MFAPINavData) []models.NAVRecord {
	out := make([]models.NAVRecord, 0, len(data))
	for _, d := range data {
		date, err := analytics.ParseAPIDate(d.Date)
		if err != nil {
			continue
		}
		nav, err := strconv.ParseFloat(d.NAV, 64)
		if err != nil || nav <= 0 {
			continue
		}
		out = append(out, models.NAVRecord{SchemeCode: schemeCode, Date: date, NAV: nav})
	}
	return out
}
