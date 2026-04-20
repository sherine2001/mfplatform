package models

import "time"

// ── Fund ─────────────────────────────────────────────────────────────────────

type Fund struct {
	SchemeCode     int       `json:"scheme_code"`
	SchemeName     string    `json:"scheme_name"`
	AMC            string    `json:"amc"`
	Category       string    `json:"category"`
	FundHouse      string    `json:"fund_house"`
	LatestNAV      float64   `json:"latest_nav"`
	NAVDate        string    `json:"nav_date"`
	InceptionDate  string    `json:"inception_date"`
	BackfillStatus string    `json:"backfill_status"` // pending|in_progress|completed|failed
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// ── NAV ──────────────────────────────────────────────────────────────────────

type NAVRecord struct {
	SchemeCode int     `json:"scheme_code"`
	Date       string  `json:"date"`      // YYYY-MM-DD (internal format)
	NAV        float64 `json:"nav"`
	IsFilled   bool    `json:"is_filled"` // true = forward-filled gap
}

// ── mfapi.in raw response ─────────────────────────────────────────────────────

type SchemeRef struct {
	SchemeCode int    `json:"schemeCode"`
	SchemeName string `json:"schemeName"`
}

type MFAPIResponse struct {
	Meta MFAPIMeta      `json:"meta"`
	Data []MFAPINavData `json:"data"`
}

type MFAPIMeta struct {
	FundHouse      string `json:"fund_house"`
	SchemeType     string `json:"scheme_type"`
	SchemeCategory string `json:"scheme_category"`
	SchemeCode     int    `json:"scheme_code"`
	SchemeName     string `json:"scheme_name"`
}

type MFAPINavData struct {
	Date string `json:"date"` // DD-MM-YYYY (mfapi format)
	NAV  string `json:"nav"`
}

// ── Analytics ─────────────────────────────────────────────────────────────────

type RollingStats struct {
	Min    float64 `json:"min"`
	Max    float64 `json:"max"`
	Median float64 `json:"median"`
	P25    float64 `json:"p25"`
	P75    float64 `json:"p75"`
}

type CAGRStats struct {
	Min    float64 `json:"min"`
	Max    float64 `json:"max"`
	Median float64 `json:"median"`
}

type DataAvailability struct {
	StartDate     string `json:"start_date"`
	EndDate       string `json:"end_date"`
	TotalDays     int    `json:"total_days"`      // calendar days including weekends
	NAVDataPoints int    `json:"nav_data_points"` // real trading days
}

// Analytics is pre-computed and stored in DB.
// Every API request reads from DB — zero computation at query time.
type Analytics struct {
	FundCode               string           `json:"fund_code"`
	FundName               string           `json:"fund_name"`
	Category               string           `json:"category"`
	AMC                    string           `json:"amc"`
	Window                 string           `json:"window"` // 1Y|3Y|5Y|10Y
	DataAvailability       DataAvailability `json:"data_availability"`
	RollingPeriodsAnalyzed int              `json:"rolling_periods_analyzed"`
	RollingReturns         RollingStats     `json:"rolling_returns"`
	MaxDrawdown            float64          `json:"max_drawdown"`
	CAGR                   CAGRStats        `json:"cagr"`
	ComputedAt             time.Time        `json:"computed_at"`
}

// ── Ranking ───────────────────────────────────────────────────────────────────

type RankEntry struct {
	Rank         int     `json:"rank"`
	FundCode     string  `json:"fund_code"`
	FundName     string  `json:"fund_name"`
	AMC          string  `json:"amc"`
	MedianReturn float64 `json:"median_return"`
	MaxDrawdown  float64 `json:"max_drawdown"`
	CurrentNAV   float64 `json:"current_nav"`
	LastUpdated  string  `json:"last_updated"`
}

type RankResponse struct {
	Category   string      `json:"category"`
	Window     string      `json:"window"`
	SortedBy   string      `json:"sorted_by"`
	TotalFunds int         `json:"total_funds"`
	Showing    int         `json:"showing"`
	Funds      []RankEntry `json:"funds"`
}

// ── Sync ──────────────────────────────────────────────────────────────────────

type SyncStatus struct {
	LastSync          string `json:"last_sync"`
	Status            string `json:"status"`
	FundsSynced       int    `json:"funds_synced"`
	FundsFailed       int    `json:"funds_failed"`
	NextScheduledSync string `json:"next_scheduled_sync"`
	APICallsUsedToday int    `json:"api_calls_used_today"`
}

// ── Rate Limiter State ────────────────────────────────────────────────────────

// RateLimiterState is written to DB after every API request.
// Loaded on startup so counters survive process restarts and crashes.
type RateLimiterState struct {
	RequestsThisSecond int       `json:"requests_this_second"`
	RequestsThisMinute int       `json:"requests_this_minute"`
	RequestsThisHour   int       `json:"requests_this_hour"`
	LastRequestTime    time.Time `json:"last_request_time"`
	MinuteWindowStart  time.Time `json:"minute_window_start"`
	HourWindowStart    time.Time `json:"hour_window_start"`
	APICallsToday      int       `json:"api_calls_today"`
	TodayDate          string    `json:"today_date"`
}
