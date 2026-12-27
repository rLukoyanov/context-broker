package main

import (
	"context"
	"log/slog"
	"os"
	"time"

	"github.com/context-broker/context-broker/internal/config"
	"github.com/context-broker/context-broker/internal/db"
)

// cb-migrate applies embedded SQL migrations and exits. The HTTP server also
// migrates on startup when CB_AUTO_MIGRATE is not "false".
func main() {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stdout, nil)))
	cfg, err := config.Load()
	if err != nil {
		slog.Error("load config", "error", err)
		os.Exit(1)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		slog.Error("open database", "error", err)
		os.Exit(1)
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool); err != nil {
		slog.Error("migrate", "error", err)
		os.Exit(1)
	}
	slog.Info("migrations applied", "database", cfg.DatabaseURL)
}
