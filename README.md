# MF Analytics Platform

A Go backend that tracks and analyses **10 Indian mutual funds** (5 AMCs × 2 categories) using live data from [mfapi.in](https://api.mfapi.in). Stores 10 years of NAV history, forward-fills weekend/holiday gaps, and pre-computes rolling returns, max drawdown, and CAGR for 3Y / 5Y / 10Y windows — all served from SQLite in under 200ms.

---

## Quick Start

### Prerequisites

| Tool | Version | Check                                         |
| ---- | ------- | --------------------------------------------- |
| Go   | 1.21+   | `go version`                                  |
| GCC  | any     | `gcc --version` — needed by the SQLite driver |

> **Windows users:** Install GCC via [TDM-GCC](https://jmeubank.github.io/tdm-gcc/) or [mingw-w64](https://www.mingw-w64.org/). Make sure `gcc` is on your PATH.

### Run the server

```bash
git clone https://github.com/sherine2001/mfplatform.git
cd mfplatform

go mod tidy
go run ./cmd/server
```

The server starts on **http://localhost:8080**

Open your browser and go to:

```
http://localhost:8080
```

This opens the full dashboard. On first run, the pipeline will automatically fetch and store 10 years of NAV data for all 10 funds (~20 seconds). Watch the terminal for progress — once you see `[Pipeline] All funds already backfilled.` the dashboard is fully populated.

### Build a binary (optional)

```bash
go build -o mfserver.exe ./cmd/server   # Windows
go build -o mfserver ./cmd/server       # Mac/Linux

./mfserver.exe   # then run it
```

> **Important:** Always rebuild after changing any `.go` file. Running the old binary ignores your code changes.

---

## What It Does

### Dashboard

Visit `http://localhost:8080` for a web dashboard with:

- Fund list with latest NAV and backfill status
- Analytics viewer — rolling returns, drawdown, CAGR per fund per window
- Fund ranking — compare all funds side by side for a given window
- Sync status — pipeline state and API call count

### Data Pipeline

```
First run (automatic on startup):
  10 × GET /mf/search?q=   → discover scheme codes for each target fund
  10 × GET /mf/{code}      → fetch full NAV history per fund
  Forward-fill gaps         → weekends/holidays filled with last known NAV
  Filter to 10 years        → store in nav_history table
  Compute analytics         → rolling returns, drawdown, CAGR stored in DB

Every weekday at 6 PM IST (automatic cron):
  10 × GET /mf/{code}/latest → fetch today's NAV only
  Insert if date is new      → skip if already stored
  Recompute analytics        → refresh all windows

Total API calls: 20 on first run, 10/day after that
```

### Rate Limiting

All three mfapi.in limits are enforced simultaneously under a single mutex:

| Limit      | Constraint   | Usage        |
| ---------- | ------------ | ------------ |
| Per second | 2 req/sec    | 1 req/sec ✅ |
| Per minute | 50 req/min   | 20 total ✅  |
| Per hour   | 300 req/hour | 20 total ✅  |

Rate limiter state is persisted to SQLite — survives server restarts without resetting counters.

### Analytics Windows

| Window | Rolling returns                | Max drawdown | CAGR               |
| ------ | ------------------------------ | ------------ | ------------------ |
| 3Y     | min / p25 / median / p75 / max | ✅           | min / median / max |
| 5Y     | min / p25 / median / p75 / max | ✅           | min / median / max |
| 10Y    | min / p25 / median / p75 / max | ✅           | min / median / max |

---

## API Endpoints

Base URL: `http://localhost:8080`

| Method | Path                     | Description                                                                                              |
| ------ | ------------------------ | -------------------------------------------------------------------------------------------------------- |
| `GET`  | `/`                      | Web dashboard                                                                                            |
| `GET`  | `/funds`                 | List all 10 funds. Filter: `?category=Mid+Cap` `?amc=HDFC`                                               |
| `GET`  | `/funds/rank`            | Rank funds. Params: `?category=` `?window=3Y\|5Y\|10Y` `?sort_by=median_return\|max_drawdown` `?limit=5` |
| `GET`  | `/funds/:code`           | Fund details + latest NAV                                                                                |
| `GET`  | `/funds/:code/analytics` | Pre-computed analytics. Param: `?window=3Y\|5Y\|10Y`                                                     |
| `POST` | `/sync/trigger`          | Manually trigger a data sync                                                                             |
| `GET`  | `/sync/status`           | Pipeline status + API call count today                                                                   |
| `GET`  | `/health`                | Health check                                                                                             |

### Example curl commands

```bash
# List all funds
curl http://localhost:8080/funds

# Filter by AMC
curl "http://localhost:8080/funds?amc=HDFC"

# Filter by category
curl "http://localhost:8080/funds?category=Mid+Cap"

# Rank Mid Cap funds by 3Y median return
curl "http://localhost:8080/funds/rank?category=Mid+Cap&window=3Y&sort_by=median_return&limit=5"

# Get analytics for a specific fund (replace CODE with a scheme code from /funds)
curl "http://localhost:8080/funds/CODE/analytics?window=3Y"

# Check pipeline status
curl http://localhost:8080/sync/status

# Manually trigger sync
curl -X POST http://localhost:8080/sync/trigger

# Health check
curl http://localhost:8080/health
```

---

## Running Tests

Make sure you are inside the `mfplatform/` folder, then:

```bash
# Run all tests
go test ./tests/... -v

# Run individual test groups
go test ./tests/... -v -run TestRateLimit    # rate limiter (1A/1D/1E/1F)
go test ./tests/... -v -run TestAnalytics    # analytics math (2A/2B/2C/2D)
go test ./tests/... -v -run TestPipeline     # resumability (3A/3B/3C)
go test ./tests/... -v -run TestAPI          # response time (4A/4B)
```

All tests run against a temporary in-memory database — the live `mf_platform.db` is never touched.

---

## Project Structure

```
mfplatform/
├── cmd/server/main.go              # Entry point — wires everything together
├── config/config.go                # Constants + 10 target fund definitions
├── internal/
│   ├── models/models.go            # All data structs (Fund, NAVRecord, Analytics…)
│   ├── db/db.go                    # SQLite layer — all SQL lives here
│   ├── ratelimiter/ratelimiter.go  # Thread-safe, DB-persisted 3-limit rate limiter
│   ├── analytics/analytics.go      # ForwardFill + Compute (rolling returns/drawdown/CAGR)
│   ├── pipeline/pipeline.go        # Discovery → backfill → daily sync → analytics
│   └── api/
│       ├── handlers.go             # 6 HTTP endpoints (Gin)
│       └── dashboard.html          # Web UI
└── tests/
    ├── ratelimiter_test.go         # Tests 1A / 1D / 1E / 1F
    ├── analytics_test.go           # Tests 2A / 2B / 2C / 2D
    └── pipeline_test.go            # Tests 3A / 3B / 3C + 4A / 4B
```

---

## Target Funds

| AMC              | Mid Cap                       | Small Cap               |
| ---------------- | ----------------------------- | ----------------------- |
| ICICI Prudential | Midcap Direct Growth          | Smallcap Direct Growth  |
| HDFC             | Mid-Cap Opportunities Direct  | Small Cap Direct        |
| Axis             | Midcap Direct Growth          | Small Cap Direct Growth |
| SBI              | Magnum Mid Cap Direct Growth  | Small Cap Direct Growth |
| Kotak Mahindra   | Emerging Equity Direct Growth | Small Cap Direct Growth |

---

## Common Issues

**Dashboard shows "Failed to load"**
→ Server is not running. Run `go run ./cmd/server` first.

**Funds list is empty after startup**
→ Backfill is still running. Watch the terminal for `[Pipeline] ✓ Fund XXXXX` lines. Wait until you see `[Pipeline] All funds already backfilled.`

**Analytics returns 404**
→ Backfill hasn't finished yet, or the fund doesn't have enough history for that window. Wait for backfill to complete.

**`gcc` not found error on Windows**
→ Install TDM-GCC from https://jmeubank.github.io/tdm-gcc/ and restart your terminal.

**My code changes aren't taking effect**
→ You ran the old `mfserver.exe`. Always rebuild: `go build -o mfserver.exe ./cmd/server` after any code change.
