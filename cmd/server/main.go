package main

import (
	"log"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/robfig/cron/v3"

	"github.com/mfplatform/config"
	"github.com/mfplatform/internal/api"
	"github.com/mfplatform/internal/db"
	"github.com/mfplatform/internal/pipeline"
	"github.com/mfplatform/internal/ratelimiter"
)

func main() {
	log.Println("╔══════════════════════════════════════╗")
	log.Println("║     MF Analytics Platform  v1.0      ║")
	log.Println("╚══════════════════════════════════════╝")

	// 1 ── Database ────────────────────────────────────────────────────────────
	database, err := db.New(config.DBPath)
	if err != nil {
		log.Fatalf("FATAL: database: %v", err)
	}
	defer database.Close()
	log.Printf("✓ Database: %s", config.DBPath)

	// 2 ── Rate Limiter ────────────────────────────────────────────────────────
	// State is loaded from DB so counters survive restarts and crashes.
	rl, err := ratelimiter.New(database)
	if err != nil {
		log.Fatalf("FATAL: rate limiter: %v", err)
	}
	log.Println("✓ Rate limiter ready (state restored from DB)")

	// 3 ── Pipeline ────────────────────────────────────────────────────────────
	pl := pipeline.New(database, rl)

	// Run backfill in background on every startup.
	// Safe to call every time — already-done work is skipped.
	go func() {
		if err := pl.RunBackfill(); err != nil {
			log.Printf("[Backfill] error: %v", err)
		}
	}()
	log.Println("✓ Backfill running in background...")

	// 4 ── Cron: daily sync at 6 PM IST weekdays ───────────────────────────────
	ist, err := time.LoadLocation("Asia/Kolkata")
	if err != nil {
		log.Fatalf("FATAL: load IST: %v", err)
	}
	scheduler := cron.New(cron.WithLocation(ist))
	if _, err := scheduler.AddFunc(config.DailySyncCron, func() {
		log.Println("[Cron] 6 PM IST — daily sync triggered")
		pl.RunDailySync()
	}); err != nil {
		log.Fatalf("FATAL: cron: %v", err)
	}
	scheduler.Start()
	defer scheduler.Stop()
	log.Printf("✓ Daily sync scheduled: %q IST", config.DailySyncCron)

	// 5 ── HTTP Server ─────────────────────────────────────────────────────────
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	r.Use(gin.Recovery(), loggerMiddleware(), responseTimeMiddleware())

	api.NewHandler(database, pl, rl).RegisterRoutes(r)

	r.GET("/health", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "ok", "time": time.Now().UTC().Format(time.RFC3339)})
	})

	log.Println("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
	log.Printf("  Listening on %s", config.ServerPort)
	log.Println("  GET  /funds")
	log.Println("  GET  /funds/rank?category=midcap&window=3Y")
	log.Println("  GET  /funds/:code")
	log.Println("  GET  /funds/:code/analytics?window=3Y")
	log.Println("  POST /sync/trigger")
	log.Println("  GET  /sync/status")
	log.Println("  GET  /health")
	log.Println("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")

	if err := r.Run(config.ServerPort); err != nil {
		log.Fatalf("server: %v", err)
	}
}

func loggerMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()
		log.Printf("[HTTP] %d  %s %s  %v",
			c.Writer.Status(), c.Request.Method, c.Request.URL.Path, time.Since(start))
	}
}

// responseTimeMiddleware adds X-Response-Time header and warns on >200ms.
func responseTimeMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()
		elapsed := time.Since(start)
		c.Header("X-Response-Time", elapsed.String())
		if elapsed > 200*time.Millisecond {
			log.Printf("[SLOW] %s %s → %v (target <200ms)",
				c.Request.Method, c.Request.URL.Path, elapsed)
		}
	}
}
