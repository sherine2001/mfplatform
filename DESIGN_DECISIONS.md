# Design Decisions

This document explains the key architectural choices made in the MF Analytics Platform and the reasoning behind each one.

---

## 1. Rate Limiting Strategy

### The Problem

mfapi.in enforces three limits simultaneously:

| Limit | Constraint | Violation |
|---|---|---|
| Per second | 2 req/sec | HTTP 429 |
| Per minute | 50 req/min | 5-minute block |
| Per hour | 300 req/hour | Quota exhausted |

The challenge is that satisfying one limit does not mean the others are satisfied. You could send requests at 1/sec and still blow the per-minute limit after 50 seconds.

### The Solution — Single Gatekeeper

Every outbound API call must pass through `rl.Wait()`. There is no other code path that can make a request. Inside `Wait()`, all three counters are checked together under a mutex before any request is allowed through.

```
Before every request:

  Lock mutex
      ↓
  Roll any expired windows
      ↓
  Check: second < 2  AND  minute < 50  AND  hour < 300
      ↓
  All pass?  → send request, increment all three counters, save to DB
  Any fail?  → calculate wait time, sleep, retry
```

### Why This Works

**Wait duration = maximum of all violated limits.**

If both the per-second and per-minute limits are hit at the same time, the thread sleeps until the longer one resets — not just the shorter one. Without this, the system would wake up after 1 second, fire again, and immediately hit the minute limit.

**The mutex prevents race conditions.**

If two goroutines call `Wait()` at the same time, they queue up. The second goroutine only reads the counters after the first has already incremented them. This prevents both goroutines from seeing count=1, both thinking they are request 2, and both firing — which would produce 3 requests in one second.

### State Persistence

The rate limiter state is saved to the database after every single request:

```
requests_this_second, requests_this_minute, requests_this_hour,
last_request_time, minute_window_start, hour_window_start,
api_calls_today
```

On startup, this state is loaded and adjusted for elapsed time. If the server was down for 2 hours, the hour counter is reset to zero — no unnecessary waiting. If it was down for 30 seconds, the minute counter is preserved — no risk of overshooting.

---

## 2. Backfill Orchestration Within Quota

### Total API Calls

```
First run only:
  10 × GET /mf/search?q=    ← find scheme code per fund
  10 × GET /mf/{code}       ← fetch 10 years of NAV history
  ─────────────────────────
  20 requests total

Every day after:
  10 × GET /mf/{code}/latest  ← today's NAV only
```

### Against the Budget

```
20 requests at ~1 per second = ~20 seconds total

Per second:  max 1 at a time  ✅  (limit: 2)
Per minute:  20 in ~20 sec    ✅  (limit: 50)
Per hour:    20 total          ✅  (limit: 300)
```

290 requests remain in the hourly budget after backfill — available for daily syncs, manual triggers, and any retries.

### Resumability

Each fund goes through a strict three-step sequence:

```
1. Mark status = in_progress   ← written to DB BEFORE the API call
2. Fetch → process → store
3. Mark status = completed     ← written to DB AFTER everything is stored
```

If the server crashes between steps 1 and 3, the next startup finds the fund marked `in_progress` and retries it from scratch. A fund is only ever skipped if its status is `completed` — which only happens after the data is fully stored.

---

## 3. Storage Schema for Time-Series NAV Data

### The Table

```sql
CREATE TABLE nav_history (
    scheme_code  INTEGER NOT NULL,
    date         TEXT    NOT NULL,   -- YYYY-MM-DD
    nav          REAL    NOT NULL,
    is_filled    INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (scheme_code, date)
);
CREATE INDEX idx_nav ON nav_history(scheme_code, date);
```

### Key Design Choices

**Composite primary key `(scheme_code, date)`**
Enforces one NAV per fund per day at the database level. `INSERT OR IGNORE` becomes naturally idempotent — running the daily sync twice never produces duplicate rows.

**Date as `YYYY-MM-DD` text, not a Unix timestamp**
SQLite's B-tree index works correctly on ISO date strings because alphabetical order matches chronological order. Range queries like `WHERE date >= '2016-01-01'` work without any conversion.

**`is_filled` flag**
Distinguishes real trading-day NAVs from forward-filled weekend/holiday values. This is used in the analytics response to show `nav_data_points` (real trading days only) separately from `total_days` (all calendar days including filled gaps). Investors can see exactly how much real data backs a computation.

**Size**
```
10 funds × 3650 days × ~30 bytes = ~1.1 MB total
```
The entire dataset fits comfortably in memory during analytics computation.

---

## 4. Pre-computation vs On-demand Trade-offs

### Why Pre-computation

Rolling returns across 10 years require iterating ~3650 records and performing a binary search for each lookback date. For four windows across 10 funds, this is roughly 146,000 operations per full analytics refresh.

```
On-demand (not chosen):
  GET /funds/119062/analytics?window=3Y
  → load 3650 records from DB
  → iterate, binary search, compute percentiles
  → time: ~800ms–2s
  → fails the <200ms response target ✗

Pre-computed (chosen):
  GET /funds/119062/analytics?window=3Y
  → single row lookup: SELECT * FROM analytics WHERE ...
  → time: ~1–5ms
  → passes the <200ms response target ✓
```

### The Trade-off

Analytics are slightly stale between syncs — up to 24 hours on weekdays. This is acceptable because NAV itself only updates once per trading day. There is no intraday data to be stale about.

### When Re-computation Runs

```
After backfill completes     → compute all windows for all 10 funds
After each daily sync        → recompute all windows for all 10 funds
After POST /sync/trigger     → recompute all windows for all 10 funds
```

Re-computation runs in the background and writes to DB using `INSERT OR REPLACE`, which is atomic. From the API's perspective, the analytics are always available — the values simply get fresher after each sync.

---

## 5. Handling Schemes with Insufficient History

### The Problem

A fund launched in 2022 has ~3 years of history. It cannot produce a 5Y or 10Y rolling return. The system must handle this gracefully without crashing or returning misleading data.

### Three-layer Handling

**Layer 1 — Detection during storage (`analytics.go`)**

Before any computation, total calendar days in the series is calculated. Each window is compared against the requirement before computing:

```
1Y  needs 365 days
3Y  needs 1095 days
5Y  needs 1825 days
10Y needs 3650 days

If totalDays < lookbackDays → skip this window entirely
```

No error is thrown. The window simply produces no analytics row.

**Layer 2 — API response (`handlers.go`)**

If a client requests a window that was skipped, the DB returns nothing and the handler returns a clear 404:

```json
{
  "error": "analytics not yet computed for this fund/window"
}
```

**Layer 3 — Ranking exclusion (`db.go`)**

`GetRankingData` joins `analytics` with `funds`. A fund without a 10Y analytics row simply does not appear in a 10Y ranking query. It is silently and correctly excluded — you would not rank a 2-year fund against 10-year funds on a 10Y metric.

### Transparency to Investors

Every analytics response includes `data_availability`:

```json
"data_availability": {
    "start_date":       "2022-01-15",
    "end_date":         "2026-04-20",
    "total_days":       1557,
    "nav_data_points":  1043
}
```

Investors can see exactly how much history backs the computation and judge the reliability themselves.

---

## 6. Forward Fill for Gap Handling

### Why Gaps Exist

mfapi.in only publishes NAV on trading days. Weekends and public holidays have no entry. A naive calculation looking back exactly 365 days might land on a Saturday and find no data.

### The Approach

After fetching raw NAV data, a complete daily series is constructed by walking every calendar day from the earliest to the latest date. Any missing date receives the last known NAV:

```
Raw data:
  2026-04-11 (Friday)   → 212.10  ✓ real
  2026-04-12 (Saturday) → missing
  2026-04-13 (Sunday)   → missing
  2026-04-14 (Holiday)  → missing
  2026-04-15 (Tuesday)  → 213.80  ✓ real

After forward fill:
  2026-04-11 → 212.10  is_filled=false
  2026-04-12 → 212.10  is_filled=true
  2026-04-13 → 212.10  is_filled=true
  2026-04-14 → 212.10  is_filled=true
  2026-04-15 → 213.80  is_filled=false
```

### Why Forward Fill is Correct

When the market is closed, the fund's value genuinely did not change. The last traded price is the correct price for that day. Using the next day's price (backward fill) would introduce future information into past calculations. Interpolating between two prices would imply the fund traded on a holiday, which it did not.

This is the industry standard approach for NAV time series.

### Benefit for Analytics

After forward fill, every calendar date in the 10-year window is guaranteed to have a NAV value. The rolling return calculation can look back exactly N days from any date and always find a valid price. No special-case handling needed inside the computation logic.
