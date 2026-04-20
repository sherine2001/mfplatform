# Testing Guide

This document explains how to run every test in the project and what to expect.

---

## Before You Start

Make sure the server is running in one terminal:

```bash
cd mfplatform
go run ./cmd/server
```

Then open a second terminal for running tests.

---

## Run All Tests at Once

```bash
cd mfplatform
go test ./tests/... -v
```

You should see all tests pass with `PASS` at the end.

---

## 1. Rate Limiter Tests

These prove the rate limiter correctly enforces all 3 limits.

```bash
go test ./tests/... -v -run TestRateLimit
```

### What gets tested:

**Per-second limit (2 req/sec)**
Sends 3 requests back to back. First two go through immediately. Third one is held back ~1 second.

Expected output:
```
1A PASS — gap1→2=4ms  gap2→3=952ms
```

**All three limits stay within bounds**
Sends 2 requests and reads the counters. Checks none exceeded their limit.

Expected output:
```
1D PASS — sec=2  min=2  hr=2
```

**Concurrent access (6 requests at the same time)**
Fires 6 goroutines simultaneously. Checks that no 1-second window ever had more than 2 requests go through.

Expected output:
```
1E PASS — no per-second violations across 6 concurrent requests
```

**State survives restart**
Sends 3 requests, closes the database, reopens it (simulating a restart), checks the counters are still there.

Expected output:
```
1F PASS — APICallsToday=3  hr=3→3
```

---

## 2. Analytics Correctness Tests

These verify the math is correct using known inputs with hand-calculated expected answers.

```bash
go test ./tests/... -v -run TestAnalytics
```

### What gets tested:

**Rolling returns are in correct order**
Uses a steadily growing NAV. Checks that: min ≤ p25 ≤ median ≤ p75 ≤ max

Expected output:
```
2A PASS — min=8.45 p25=9.12 median=10.23 p75=11.34 max=12.67
```

**Max drawdown calculation**
NAV goes: 100 → 120 (peak) → 80 (trough). The worst drop is -33.33%. Checks the code agrees.

Expected output:
```
2B PASS — max drawdown=-33.33% (expected≈-33.33%)
```

**CAGR calculation**
NAV doubles from 100 to 200 over 3 years. CAGR should be ~25.99%. Checks the code agrees.

Expected output:
```
2C PASS — 3Y CAGR median=25.87% (expected≈25.99%)
```

**Weekend and holiday gap filling**
Gives two NAV records — Friday and Tuesday. Checks that Saturday, Sunday, and Monday are automatically filled with Friday's value.

Expected output:
```
2D PASS — 3 weekend/holiday gaps correctly forward-filled
```

---

## 3. Pipeline Resumability Tests

These prove the pipeline can recover from a crash without losing work or making duplicate API calls.

```bash
go test ./tests/... -v -run TestPipeline
```

### What gets tested:

**Only unfinished funds are retried after restart**
Sets up 5 funds: 3 completed, 1 in_progress (crashed), 1 pending. Checks that only the crashed and pending ones are picked up again — not the completed ones.

Expected output:
```
3A PASS — {4,5} queued; {1,2,3} skipped
```

**Daily sync doesn't create duplicate records**
Tries to insert today's NAV twice. Checks that only one record exists in the database and the first value is kept.

Expected output:
```
3B PASS — duplicate ignored, original NAV preserved
```

**Crash mid-backfill is recovered**
Creates a fund stuck as `in_progress` (what happens if server crashes while fetching). Checks it gets queued for retry on the next startup.

Expected output:
```
3C PASS — in_progress correctly queued for retry
```

---

## 4. API Response Time Tests

These prove every API call returns in under 200ms.

```bash
go test ./tests/... -v -run TestAPI
```

### What gets tested:

**All database queries under 200ms**
Runs every query the API uses internally and times each one.

Expected output:
```
4A PASS  GetAllFunds                    312µs
4A PASS  GetFundsByFilter               287µs
4A PASS  GetFundByCode                  198µs
4A PASS  GetAnalytics                   204µs
4A PASS  GetRankingData                 311µs
4A PASS  GetLastSync                    189µs
```

**Pre-computing 10 years of analytics is fast**
Runs full analytics computation on 3,650 days of data (all 4 windows). Must finish in under 5 seconds.

Expected output:
```
4B PASS — 3650 records, 4 windows computed in 340ms
```

---

## 5. Manual API Testing (Browser or curl)

After starting the server (`go run ./cmd/server`), test these URLs:

### Open in browser:

```
http://localhost:8080
```
→ Opens the full dashboard. All tabs should work once backfill is done.

---

### Or use curl in terminal:

**List all funds:**
```bash
curl http://localhost:8080/funds
```

**Filter by category:**
```bash
curl "http://localhost:8080/funds?category=Mid+Cap"
curl "http://localhost:8080/funds?category=Small+Cap"
```

**Filter by AMC:**
```bash
curl "http://localhost:8080/funds?amc=HDFC"
curl "http://localhost:8080/funds?amc=Axis"
```

**Get details for one fund** (replace CODE with an actual scheme code from the list above):
```bash
curl http://localhost:8080/funds/CODE
```

**Get analytics for a fund:**
```bash
curl "http://localhost:8080/funds/CODE/analytics?window=1Y"
curl "http://localhost:8080/funds/CODE/analytics?window=3Y"
curl "http://localhost:8080/funds/CODE/analytics?window=5Y"
curl "http://localhost:8080/funds/CODE/analytics?window=10Y"
```

**Rank Mid Cap funds by 3Y median return:**
```bash
curl "http://localhost:8080/funds/rank?category=Mid+Cap&window=3Y&sort_by=median_return&limit=5"
```

**Rank Small Cap funds by max drawdown:**
```bash
curl "http://localhost:8080/funds/rank?category=Small+Cap&window=5Y&sort_by=max_drawdown&limit=5"
```

**Check pipeline status:**
```bash
curl http://localhost:8080/sync/status
```

**Trigger a manual sync:**
```bash
curl -X POST http://localhost:8080/sync/trigger
```

**Health check:**
```bash
curl http://localhost:8080/health
```

---

## What Good Output Looks Like

**`/funds` response:**
```json
{
  "total": 10,
  "funds": [
    {
      "scheme_code": 120503,
      "scheme_name": "Axis Midcap Fund - Direct Plan - Growth",
      "amc": "Axis",
      "category": "Equity: Mid Cap Direct Growth",
      "latest_nav": 89.45,
      "nav_date": "2026-01-06",
      "backfill_status": "completed"
    }
  ]
}
```

**`/funds/rank` response:**
```json
{
  "category": "Mid Cap",
  "window": "3Y",
  "sorted_by": "median_return",
  "total_funds": 5,
  "showing": 5,
  "funds": [
    {
      "rank": 1,
      "fund_code": "120503",
      "fund_name": "Axis Midcap Fund - Direct Plan - Growth",
      "amc": "Axis",
      "median_return": 22.3,
      "max_drawdown": -32.1,
      "current_nav": 89.45,
      "last_updated": "2026-01-06"
    }
  ]
}
```

**`/funds/{code}/analytics` response:**
```json
{
  "fund_code": "120503",
  "fund_name": "Axis Midcap Fund - Direct Plan - Growth",
  "window": "3Y",
  "data_availability": {
    "start_date": "2016-01-15",
    "end_date": "2026-01-06",
    "total_days": 3644,
    "nav_data_points": 2513
  },
  "rolling_periods_analyzed": 731,
  "rolling_returns": {
    "min": 8.2,
    "max": 48.5,
    "median": 22.3,
    "p25": 15.7,
    "p75": 28.9
  },
  "max_drawdown": -32.1,
  "cagr": {
    "min": 9.5,
    "max": 45.2,
    "median": 21.8
  },
  "computed_at": "2026-01-06T02:30:15Z"
}
```

**`/sync/status` response:**
```json
{
  "last_sync": "2026-01-06T12:30:00Z",
  "status": "completed",
  "funds_synced": 10,
  "funds_failed": 0,
  "next_scheduled_sync": "2026-01-07T12:30:00Z",
  "api_calls_used_today": 10
}
```

---

## Common Issues

**Dashboard shows "Failed to load"**
→ Server is not running. Run `go run ./cmd/server` first.

**Analytics returns 404**
→ Backfill is still running. Wait a few minutes and try again. Watch the terminal for `[Pipeline] Analytics: fund XXXXX` lines — once you see those, analytics are ready.

**`go test` fails with "no Go files"**
→ Make sure you're inside the `mfplatform` folder before running.

**Funds list is empty**
→ Backfill hasn't finished yet. The terminal running the server will show progress. Wait until you see `[Pipeline] All funds already backfilled.`
