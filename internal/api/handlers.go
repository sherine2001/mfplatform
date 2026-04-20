package api

import (
	_ "embed"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/mfplatform/internal/db"
	"github.com/mfplatform/internal/models"
	"github.com/mfplatform/internal/pipeline"
	"github.com/mfplatform/internal/ratelimiter"
)

//go:embed dashboard.html
var dashboardHTML []byte

type Handler struct {
	db       *db.DB
	pipeline *pipeline.Pipeline
	rl       *ratelimiter.RateLimiter
}

func NewHandler(database *db.DB, pl *pipeline.Pipeline, rl *ratelimiter.RateLimiter) *Handler {
	return &Handler{db: database, pipeline: pl, rl: rl}
}

// RegisterRoutes wires all 6 endpoints.
// /funds/rank must be registered before /funds/:code so gin doesn't
// try to parse the literal string "rank" as a scheme code integer.
func (h *Handler) RegisterRoutes(r *gin.Engine) {
	r.GET("/", func(c *gin.Context) {
		c.Data(http.StatusOK, "text/html; charset=utf-8", dashboardHTML)
	})
	r.GET("/funds", h.listFunds)
	r.GET("/funds/rank", h.rankFunds)
	r.GET("/funds/:code", h.getFund)
	r.GET("/funds/:code/analytics", h.getAnalytics)
	r.POST("/sync/trigger", h.triggerSync)
	r.GET("/sync/status", h.syncStatus)
}

// ── GET /funds ────────────────────────────────────────────────────────────────
// ?category=midcap  ?amc=HDFC

func (h *Handler) listFunds(c *gin.Context) {
	funds, err := h.db.GetFundsByFilter(c.Query("category"), c.Query("amc"))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if funds == nil {
		funds = []models.Fund{}
	}
	c.JSON(http.StatusOK, gin.H{"total": len(funds), "funds": funds})
}

// ── GET /funds/:code ──────────────────────────────────────────────────────────

func (h *Handler) getFund(c *gin.Context) {
	code, err := strconv.Atoi(c.Param("code"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "scheme_code must be an integer"})
		return
	}
	fund, err := h.db.GetFundByCode(code)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if fund == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "fund not found"})
		return
	}
	c.JSON(http.StatusOK, fund)
}

// ── GET /funds/:code/analytics ────────────────────────────────────────────────
// ?window=3Y|5Y|10Y  (required)

func (h *Handler) getAnalytics(c *gin.Context) {
	code, err := strconv.Atoi(c.Param("code"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "scheme_code must be an integer"})
		return
	}
	window := strings.ToUpper(c.Query("window"))
	if !validWindow(window) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "window required: 3Y | 5Y | 10Y"})
		return
	}
	a, err := h.db.GetAnalytics(code, window)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if a == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "analytics not yet computed — try after backfill completes"})
		return
	}
	c.JSON(http.StatusOK, a)
}

// ── GET /funds/rank ───────────────────────────────────────────────────────────
// ?category=  (required)
// ?window=    (required)  3Y|5Y|10Y
// ?sort_by=   (optional)  median_return | max_drawdown   default: median_return
// ?limit=     (optional)  default 5

func (h *Handler) rankFunds(c *gin.Context) {
	category := c.Query("category")
	window := strings.ToUpper(c.Query("window"))
	sortBy := c.DefaultQuery("sort_by", "median_return")
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "5"))

	if category == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "category is required"})
		return
	}
	if !validWindow(window) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "window required: 3Y | 5Y | 10Y"})
		return
	}
	if sortBy != "median_return" && sortBy != "max_drawdown" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "sort_by: median_return | max_drawdown"})
		return
	}
	if limit < 1 {
		limit = 5
	}

	rows, err := h.db.GetRankingData(category, window)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	// DB returns rows sorted by median_return DESC already.
	// Re-sort only when caller wants max_drawdown (least negative = best).
	if sortBy == "max_drawdown" {
		sort.Slice(rows, func(i, j int) bool {
			return rows[i].MaxDrawdown > rows[j].MaxDrawdown
		})
	}

	total := len(rows)
	if limit < len(rows) {
		rows = rows[:limit]
	}

	entries := make([]models.RankEntry, len(rows))
	for i, r := range rows {
		entries[i] = models.RankEntry{
			Rank:         i + 1,
			FundCode:     strconv.Itoa(r.SchemeCode),
			FundName:     r.SchemeName,
			AMC:          r.AMC,
			MedianReturn: r.MedianReturn,
			MaxDrawdown:  r.MaxDrawdown,
			CurrentNAV:   r.CurrentNAV,
			LastUpdated:  r.NAVDate,
		}
	}

	c.JSON(http.StatusOK, models.RankResponse{
		Category:   category,
		Window:     window,
		SortedBy:   sortBy,
		TotalFunds: total,
		Showing:    len(entries),
		Funds:      entries,
	})
}

// ── POST /sync/trigger ────────────────────────────────────────────────────────

func (h *Handler) triggerSync(c *gin.Context) {
	h.pipeline.TriggerManualSync()
	c.JSON(http.StatusAccepted, gin.H{
		"status":       "triggered",
		"message":      "Sync started for all 10 tracked funds",
		"triggered_at": time.Now().UTC().Format(time.RFC3339),
	})
}

// ── GET /sync/status ──────────────────────────────────────────────────────────

func (h *Handler) syncStatus(c *gin.Context) {
	started, status, synced, failed, err := h.db.GetLastSync()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	rlState := h.rl.State()
	c.JSON(http.StatusOK, models.SyncStatus{
		LastSync:          started,
		Status:            status,
		FundsSynced:       synced,
		FundsFailed:       failed,
		NextScheduledSync: nextWeekday6PM(),
		APICallsUsedToday: rlState.APICallsToday,
	})
}

// ── helpers ───────────────────────────────────────────────────────────────────

func validWindow(w string) bool {
	return w == "3Y" || w == "5Y" || w == "10Y"
}

func nextWeekday6PM() string {
	ist, _ := time.LoadLocation("Asia/Kolkata")
	now := time.Now().In(ist)
	next := time.Date(now.Year(), now.Month(), now.Day(), 18, 0, 0, 0, ist)
	if !now.Before(next) {
		next = next.AddDate(0, 0, 1)
	}
	for next.Weekday() == time.Saturday || next.Weekday() == time.Sunday {
		next = next.AddDate(0, 0, 1)
	}
	return next.UTC().Format(time.RFC3339)
}
