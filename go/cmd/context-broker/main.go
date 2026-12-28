package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/context-broker/context-broker/internal/adapters"
	"github.com/context-broker/context-broker/internal/config"
	"github.com/context-broker/context-broker/internal/db"
	"github.com/context-broker/context-broker/internal/httpapi"
	"github.com/context-broker/context-broker/internal/notify"
	"github.com/context-broker/context-broker/internal/service"
)

func main() {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo})))
	cfg, err := config.Load()
	if err != nil {
		slog.Error("load config", "error", err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		slog.Error("open database", "error", err)
		os.Exit(1)
	}
	defer pool.Close()

	if cfg.AutoMigrate {
		if err := db.Migrate(ctx, pool); err != nil {
			slog.Error("migrate database", "error", err)
			os.Exit(1)
		}
	}

	notifier := notify.New()
	svc := service.New(pool, cfg, notifier)
	defer svc.Close()

	// Optional pull adapters (CB_ADAPTERS_FILE / CB_ADAPTERS_JSON). Push
	// adapters are HTTP endpoints and need no configuration.
	adapterCfg, err := adapters.LoadConfig(cfg.AdaptersFile, cfg.AdaptersJSON)
	if err != nil {
		slog.Error("load adapters config", "error", err)
		os.Exit(1)
	}
	// The manager is always started: besides static config-file adapters it
	// also watches DB-managed pull adapters added via the API/dashboard UI.
	adapterMgr, err := adapters.NewManager(svc, adapterCfg)
	if err != nil {
		slog.Error("init adapters", "error", err)
		os.Exit(1)
	}
	adapterMgr.Start(ctx)
	// Registered after pool.Close, so it runs first on shutdown (LIFO).
	defer adapterMgr.Wait()
	if len(adapterCfg.Adapters) > 0 {
		slog.Info("task adapters configured", "count", len(adapterCfg.Adapters))
	}
	app := &httpapi.App{Svc: svc, Cfg: cfg, Adapters: adapterMgr}
	server := &http.Server{
		Addr:              cfg.Host + ":" + itoa(cfg.Port),
		Handler:           app.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	// Background lease sweeper: expires overdue active leases so tasks become
	// pullable again even when no client retries the old lease.
	sweepEvery := time.Duration(cfg.LeaseSweepInterval) * time.Millisecond
	if sweepEvery <= 0 {
		sweepEvery = 5 * time.Second
	}
	go func() {
		ticker := time.NewTicker(sweepEvery)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				sweepCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
				n, err := svc.ExpireDueLeases(sweepCtx)
				cancel()
				if err != nil && !errors.Is(err, context.Canceled) {
					slog.Error("lease sweep failed", "error", err)
				} else if n > 0 {
					slog.Info("lease sweep expired leases", "count", n)
				}
			}
		}
	}()

	errCh := make(chan error, 1)
	go func() {
		slog.Info("context-broker listening", "addr", "http://"+server.Addr)
		errCh <- server.ListenAndServe()
	}()

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("http server failed", "error", err)
			os.Exit(1)
		}
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
