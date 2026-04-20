package db

import (
	"database/sql"
	"fmt"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"github.com/mfplatform/internal/models"
)

// DB wraps SQLite and exposes all persistence operations.
type DB struct {
	conn *sql.DB
}

// New opens the database at path and creates all tables.
func New(path string) (*DB, error) {
	conn, err := sql.Open("sqlite3", path+"?_journal_mode=WAL&_foreign_keys=on")
	if err != nil {
		return nil, fmt.Errorf("open db: %w", err)
	}
	conn.SetMaxOpenConns(1) // SQLite is single-writer
	d := &DB{conn: conn}
	return d, d.migrate()
}

func (d *DB) Close() { _ = d.conn.Close() }
func (d *DB) Conn() *sql.DB { return d.conn }

// ── Schema ────────────────────────────────────────────────────────────────────

func (d *DB) migrate() error {
	_, err := d.conn.Exec(`
	CREATE TABLE IF NOT EXISTS funds (
		scheme_code     INTEGER PRIMARY KEY,
		scheme_name     TEXT    NOT NULL,
		amc             TEXT    NOT NULL,
		category        TEXT    NOT NULL,
		fund_house      TEXT    NOT NULL DEFAULT '',
		latest_nav      REAL    NOT NULL DEFAULT 0,
		nav_date        TEXT    NOT NULL DEFAULT '',
		inception_date  TEXT    NOT NULL DEFAULT '',
		backfill_status TEXT    NOT NULL DEFAULT 'pending',
		created_at      TEXT    NOT NULL,
		updated_at      TEXT    NOT NULL
	);

	-- 10 funds × ~3650 days = ~36 500 rows max
	CREATE TABLE IF NOT EXISTS nav_history (
		scheme_code INTEGER NOT NULL,
		date        TEXT    NOT NULL,
		nav         REAL    NOT NULL,
		is_filled   INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY (scheme_code, date),
		FOREIGN KEY (scheme_code) REFERENCES funds(scheme_code)
	);
	CREATE INDEX IF NOT EXISTS idx_nav ON nav_history(scheme_code, date);

	-- One row per fund per window — written after backfill, refreshed daily
	CREATE TABLE IF NOT EXISTS analytics (
		scheme_code              INTEGER NOT NULL,
		window                   TEXT    NOT NULL,
		rolling_min              REAL    DEFAULT 0,
		rolling_max              REAL    DEFAULT 0,
		rolling_median           REAL    DEFAULT 0,
		rolling_p25              REAL    DEFAULT 0,
		rolling_p75              REAL    DEFAULT 0,
		max_drawdown             REAL    DEFAULT 0,
		cagr_min                 REAL    DEFAULT 0,
		cagr_max                 REAL    DEFAULT 0,
		cagr_median              REAL    DEFAULT 0,
		rolling_periods_analyzed INTEGER DEFAULT 0,
		data_start_date          TEXT    DEFAULT '',
		data_end_date            TEXT    DEFAULT '',
		total_days               INTEGER DEFAULT 0,
		nav_data_points          INTEGER DEFAULT 0,
		computed_at              TEXT    NOT NULL,
		PRIMARY KEY (scheme_code, window),
		FOREIGN KEY (scheme_code) REFERENCES funds(scheme_code)
	);

	-- Single persistent row — written after every outbound API call
	CREATE TABLE IF NOT EXISTS rate_limiter_state (
		id                   INTEGER PRIMARY KEY CHECK (id = 1),
		requests_this_second INTEGER NOT NULL DEFAULT 0,
		requests_this_minute INTEGER NOT NULL DEFAULT 0,
		requests_this_hour   INTEGER NOT NULL DEFAULT 0,
		last_request_time    TEXT    NOT NULL DEFAULT '',
		minute_window_start  TEXT    NOT NULL DEFAULT '',
		hour_window_start    TEXT    NOT NULL DEFAULT '',
		api_calls_today      INTEGER NOT NULL DEFAULT 0,
		today_date           TEXT    NOT NULL DEFAULT ''
	);
	INSERT OR IGNORE INTO rate_limiter_state(id) VALUES(1);

	CREATE TABLE IF NOT EXISTS sync_log (
		id           INTEGER PRIMARY KEY AUTOINCREMENT,
		started_at   TEXT NOT NULL,
		finished_at  TEXT,
		status       TEXT NOT NULL DEFAULT 'running',
		funds_synced INTEGER NOT NULL DEFAULT 0,
		funds_failed INTEGER NOT NULL DEFAULT 0,
		trigger      TEXT NOT NULL DEFAULT 'scheduled'
	);
	`)
	return err
}

// ── Funds ─────────────────────────────────────────────────────────────────────

func (d *DB) UpsertFund(f models.Fund) error {
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := d.conn.Exec(`
		INSERT INTO funds(scheme_code,scheme_name,amc,category,backfill_status,created_at,updated_at)
		VALUES(?,?,?,?,'pending',?,?)
		ON CONFLICT(scheme_code) DO UPDATE SET
			scheme_name=excluded.scheme_name, updated_at=excluded.updated_at
	`, f.SchemeCode, f.SchemeName, f.AMC, f.Category, now, now)
	return err
}

func (d *DB) GetAllFunds() ([]models.Fund, error) {
	rows, err := d.conn.Query(`
		SELECT scheme_code,scheme_name,amc,category,fund_house,
		       latest_nav,nav_date,inception_date,backfill_status,created_at,updated_at
		FROM funds ORDER BY amc,category`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanFunds(rows)
}

func (d *DB) GetFundsByFilter(category, amc string) ([]models.Fund, error) {
	q := `SELECT scheme_code,scheme_name,amc,category,fund_house,
		         latest_nav,nav_date,inception_date,backfill_status,created_at,updated_at
		  FROM funds WHERE 1=1`
	var args []interface{}
	if category != "" {
		q += " AND LOWER(category) LIKE LOWER(?)"
		args = append(args, "%"+category+"%")
	}
	if amc != "" {
		q += " AND LOWER(amc) LIKE LOWER(?)"
		args = append(args, "%"+amc+"%")
	}
	q += " ORDER BY amc,category"
	rows, err := d.conn.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanFunds(rows)
}

func (d *DB) GetFundByCode(code int) (*models.Fund, error) {
	row := d.conn.QueryRow(`
		SELECT scheme_code,scheme_name,amc,category,fund_house,
		       latest_nav,nav_date,inception_date,backfill_status,created_at,updated_at
		FROM funds WHERE scheme_code=?`, code)
	f := &models.Fund{}
	var ca, ua string
	err := row.Scan(&f.SchemeCode, &f.SchemeName, &f.AMC, &f.Category, &f.FundHouse,
		&f.LatestNAV, &f.NAVDate, &f.InceptionDate, &f.BackfillStatus, &ca, &ua)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	f.CreatedAt, _ = time.Parse(time.RFC3339, ca)
	f.UpdatedAt, _ = time.Parse(time.RFC3339, ua)
	return f, nil
}

func (d *DB) FundCount() (int, error) {
	var n int
	return n, d.conn.QueryRow(`SELECT COUNT(*) FROM funds`).Scan(&n)
}

// FundsNeedingBackfill returns funds with status pending, in_progress, or failed.
// Called on every startup — drives pipeline resumability.
func (d *DB) FundsNeedingBackfill() ([]models.Fund, error) {
	rows, err := d.conn.Query(`
		SELECT scheme_code,scheme_name,amc,category,fund_house,
		       latest_nav,nav_date,inception_date,backfill_status,created_at,updated_at
		FROM funds WHERE backfill_status IN('pending','in_progress','failed')
		ORDER BY scheme_code`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanFunds(rows)
}

func (d *DB) SetBackfillStatus(code int, status string) error {
	_, err := d.conn.Exec(`UPDATE funds SET backfill_status=?,updated_at=? WHERE scheme_code=?`,
		status, time.Now().UTC().Format(time.RFC3339), code)
	return err
}

func (d *DB) UpdateFundMeta(code int, fundHouse string) error {
	_, err := d.conn.Exec(`UPDATE funds SET fund_house=?,updated_at=? WHERE scheme_code=?`,
		fundHouse, time.Now().UTC().Format(time.RFC3339), code)
	return err
}

func (d *DB) UpdateFundLatestNAV(code int, nav float64, navDate string) error {
	_, err := d.conn.Exec(`UPDATE funds SET latest_nav=?,nav_date=?,updated_at=? WHERE scheme_code=?`,
		nav, navDate, time.Now().UTC().Format(time.RFC3339), code)
	return err
}

// ── NAV History ───────────────────────────────────────────────────────────────

func (d *DB) HasNAVHistory(code int) (bool, error) {
	var n int
	err := d.conn.QueryRow(`SELECT COUNT(*) FROM nav_history WHERE scheme_code=?`, code).Scan(&n)
	return n > 0, err
}

// BulkInsertNAV inserts records in a single transaction. INSERT OR IGNORE makes
// it safe to re-run (idempotent).
func (d *DB) BulkInsertNAV(records []models.NAVRecord) error {
	tx, err := d.conn.Begin()
	if err != nil {
		return err
	}
	stmt, err := tx.Prepare(`INSERT OR IGNORE INTO nav_history(scheme_code,date,nav,is_filled) VALUES(?,?,?,?)`)
	if err != nil {
		_ = tx.Rollback()
		return err
	}
	defer stmt.Close()
	for _, r := range records {
		filled := 0
		if r.IsFilled {
			filled = 1
		}
		if _, err := stmt.Exec(r.SchemeCode, r.Date, r.NAV, filled); err != nil {
			_ = tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

func (d *DB) InsertOrIgnoreNAV(r models.NAVRecord) error {
	filled := 0
	if r.IsFilled {
		filled = 1
	}
	_, err := d.conn.Exec(`INSERT OR IGNORE INTO nav_history(scheme_code,date,nav,is_filled) VALUES(?,?,?,?)`,
		r.SchemeCode, r.Date, r.NAV, filled)
	return err
}

func (d *DB) GetNAVHistory(code int) ([]models.NAVRecord, error) {
	rows, err := d.conn.Query(`SELECT scheme_code,date,nav,is_filled FROM nav_history WHERE scheme_code=? ORDER BY date ASC`, code)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []models.NAVRecord
	for rows.Next() {
		var r models.NAVRecord
		var filled int
		if err := rows.Scan(&r.SchemeCode, &r.Date, &r.NAV, &filled); err != nil {
			return nil, err
		}
		r.IsFilled = filled == 1
		out = append(out, r)
	}
	return out, rows.Err()
}

func (d *DB) GetLastNAVDate(code int) (string, error) {
	var date string
	err := d.conn.QueryRow(`SELECT date FROM nav_history WHERE scheme_code=? ORDER BY date DESC LIMIT 1`, code).Scan(&date)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return date, err
}

func (d *DB) DeleteOldNAV(code int, cutoff string) error {
	_, err := d.conn.Exec(`DELETE FROM nav_history WHERE scheme_code=? AND date<?`, code, cutoff)
	return err
}

// ── Analytics ─────────────────────────────────────────────────────────────────

func (d *DB) UpsertAnalytics(a models.Analytics) error {
	_, err := d.conn.Exec(`
		INSERT INTO analytics(
			scheme_code,window,
			rolling_min,rolling_max,rolling_median,rolling_p25,rolling_p75,
			max_drawdown,cagr_min,cagr_max,cagr_median,
			rolling_periods_analyzed,data_start_date,data_end_date,
			total_days,nav_data_points,computed_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(scheme_code,window) DO UPDATE SET
			rolling_min=excluded.rolling_min,
			rolling_max=excluded.rolling_max,
			rolling_median=excluded.rolling_median,
			rolling_p25=excluded.rolling_p25,
			rolling_p75=excluded.rolling_p75,
			max_drawdown=excluded.max_drawdown,
			cagr_min=excluded.cagr_min,
			cagr_max=excluded.cagr_max,
			cagr_median=excluded.cagr_median,
			rolling_periods_analyzed=excluded.rolling_periods_analyzed,
			data_start_date=excluded.data_start_date,
			data_end_date=excluded.data_end_date,
			total_days=excluded.total_days,
			nav_data_points=excluded.nav_data_points,
			computed_at=excluded.computed_at`,
		a.FundCode, a.Window,
		a.RollingReturns.Min, a.RollingReturns.Max, a.RollingReturns.Median,
		a.RollingReturns.P25, a.RollingReturns.P75,
		a.MaxDrawdown,
		a.CAGR.Min, a.CAGR.Max, a.CAGR.Median,
		a.RollingPeriodsAnalyzed,
		a.DataAvailability.StartDate, a.DataAvailability.EndDate,
		a.DataAvailability.TotalDays, a.DataAvailability.NAVDataPoints,
		a.ComputedAt.UTC().Format(time.RFC3339),
	)
	return err
}

func (d *DB) GetAnalytics(code int, window string) (*models.Analytics, error) {
	row := d.conn.QueryRow(`
		SELECT a.scheme_code,f.scheme_name,f.category,f.amc,a.window,
		       a.rolling_min,a.rolling_max,a.rolling_median,a.rolling_p25,a.rolling_p75,
		       a.max_drawdown,a.cagr_min,a.cagr_max,a.cagr_median,
		       a.rolling_periods_analyzed,a.data_start_date,a.data_end_date,
		       a.total_days,a.nav_data_points,a.computed_at
		FROM analytics a JOIN funds f ON f.scheme_code=a.scheme_code
		WHERE a.scheme_code=? AND a.window=?`, code, window)
	a := &models.Analytics{}
	var fcode, computedAt string
	err := row.Scan(
		&fcode, &a.FundName, &a.Category, &a.AMC, &a.Window,
		&a.RollingReturns.Min, &a.RollingReturns.Max, &a.RollingReturns.Median,
		&a.RollingReturns.P25, &a.RollingReturns.P75,
		&a.MaxDrawdown,
		&a.CAGR.Min, &a.CAGR.Max, &a.CAGR.Median,
		&a.RollingPeriodsAnalyzed,
		&a.DataAvailability.StartDate, &a.DataAvailability.EndDate,
		&a.DataAvailability.TotalDays, &a.DataAvailability.NAVDataPoints,
		&computedAt,
	)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	a.FundCode = fcode
	a.ComputedAt, _ = time.Parse(time.RFC3339, computedAt)
	return a, nil
}

// RankRow is the internal type for ranking queries.
type RankRow struct {
	SchemeCode   int
	SchemeName   string
	AMC          string
	MedianReturn float64
	MaxDrawdown  float64
	CurrentNAV   float64
	NAVDate      string
}

func (d *DB) GetRankingData(category, window string) ([]RankRow, error) {
	rows, err := d.conn.Query(`
		SELECT f.scheme_code,f.scheme_name,f.amc,
		       a.rolling_median,a.max_drawdown,f.latest_nav,f.nav_date
		FROM analytics a JOIN funds f ON f.scheme_code=a.scheme_code
		WHERE LOWER(f.category) LIKE LOWER(?) AND a.window=?
		ORDER BY a.rolling_median DESC`,
		"%"+category+"%", window)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RankRow
	for rows.Next() {
		var r RankRow
		if err := rows.Scan(&r.SchemeCode, &r.SchemeName, &r.AMC,
			&r.MedianReturn, &r.MaxDrawdown, &r.CurrentNAV, &r.NAVDate); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ── Rate Limiter State ────────────────────────────────────────────────────────

func (d *DB) LoadRateLimiterState() (*models.RateLimiterState, error) {
	row := d.conn.QueryRow(`
		SELECT requests_this_second,requests_this_minute,requests_this_hour,
		       last_request_time,minute_window_start,hour_window_start,
		       api_calls_today,today_date
		FROM rate_limiter_state WHERE id=1`)
	s := &models.RateLimiterState{}
	var lastReq, minStart, hourStart string
	if err := row.Scan(
		&s.RequestsThisSecond, &s.RequestsThisMinute, &s.RequestsThisHour,
		&lastReq, &minStart, &hourStart,
		&s.APICallsToday, &s.TodayDate,
	); err != nil {
		return nil, err
	}
	if lastReq != "" {
		s.LastRequestTime, _ = time.Parse(time.RFC3339, lastReq)
	}
	if minStart != "" {
		s.MinuteWindowStart, _ = time.Parse(time.RFC3339, minStart)
	}
	if hourStart != "" {
		s.HourWindowStart, _ = time.Parse(time.RFC3339, hourStart)
	}
	return s, nil
}

func (d *DB) SaveRateLimiterState(s *models.RateLimiterState) error {
	_, err := d.conn.Exec(`
		UPDATE rate_limiter_state SET
			requests_this_second=?,requests_this_minute=?,requests_this_hour=?,
			last_request_time=?,minute_window_start=?,hour_window_start=?,
			api_calls_today=?,today_date=?
		WHERE id=1`,
		s.RequestsThisSecond, s.RequestsThisMinute, s.RequestsThisHour,
		s.LastRequestTime.UTC().Format(time.RFC3339),
		s.MinuteWindowStart.UTC().Format(time.RFC3339),
		s.HourWindowStart.UTC().Format(time.RFC3339),
		s.APICallsToday, s.TodayDate,
	)
	return err
}

// ── Sync Log ──────────────────────────────────────────────────────────────────

func (d *DB) StartSyncLog(trigger string) (int64, error) {
	res, err := d.conn.Exec(`INSERT INTO sync_log(started_at,status,trigger) VALUES(?,?,?)`,
		time.Now().UTC().Format(time.RFC3339), "running", trigger)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (d *DB) FinishSyncLog(id int64, synced, failed int, status string) error {
	_, err := d.conn.Exec(`UPDATE sync_log SET finished_at=?,status=?,funds_synced=?,funds_failed=? WHERE id=?`,
		time.Now().UTC().Format(time.RFC3339), status, synced, failed, id)
	return err
}

func (d *DB) GetLastSync() (started, status string, synced, failed int, err error) {
	row := d.conn.QueryRow(`
		SELECT started_at,COALESCE(status,'unknown'),
		       COALESCE(funds_synced,0),COALESCE(funds_failed,0)
		FROM sync_log ORDER BY id DESC LIMIT 1`)
	err = row.Scan(&started, &status, &synced, &failed)
	if err == sql.ErrNoRows {
		return "", "never", 0, 0, nil
	}
	return
}

// ── helpers ───────────────────────────────────────────────────────────────────

func scanFunds(rows *sql.Rows) ([]models.Fund, error) {
	var out []models.Fund
	for rows.Next() {
		var f models.Fund
		var ca, ua string
		if err := rows.Scan(&f.SchemeCode, &f.SchemeName, &f.AMC, &f.Category,
			&f.FundHouse, &f.LatestNAV, &f.NAVDate, &f.InceptionDate,
			&f.BackfillStatus, &ca, &ua); err != nil {
			return nil, err
		}
		f.CreatedAt, _ = time.Parse(time.RFC3339, ca)
		f.UpdatedAt, _ = time.Parse(time.RFC3339, ua)
		out = append(out, f)
	}
	return out, rows.Err()
}
