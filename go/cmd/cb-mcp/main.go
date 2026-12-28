// Command cb-mcp runs Context Broker's MCP server as a standalone process.
//
// Two transports are supported:
//
//	cb-mcp                 Streamable HTTP on MCP_HOST:MCP_PORT (default 127.0.0.1:8788),
//	                       serving /v1/mcp and /mcp with Bearer session tokens.
//	cb-mcp -transport stdio
//	                       newline-delimited JSON-RPC over stdin/stdout, for MCP
//	                       clients that spawn local servers. Requires a session token
//	                       in -token, CB_SESSION_TOKEN or CB_MCP_TOKEN; stdout carries
//	                       only protocol traffic, logs go to stderr.
//
// The combined server (cmd/context-broker) already exposes /v1/mcp; this binary
// is for deployments or desktop clients that want a dedicated MCP process.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/context-broker/context-broker/internal/config"
	"github.com/context-broker/context-broker/internal/db"
	"github.com/context-broker/context-broker/internal/httpapi"
	"github.com/context-broker/context-broker/internal/service"
)

func main() {
	// stdout is reserved for JSON-RPC in stdio mode, so all logs go to stderr.
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo})))

	transportFlag := flag.String("transport", envOr("MCP_TRANSPORT", "http"), "transport: http or stdio")
	hostFlag := flag.String("host", "", "HTTP listen host (default MCP_HOST or HOST)")
	portFlag := flag.Int("port", -1, "HTTP listen port (default MCP_PORT or 8788)")
	tokenFlag := flag.String("token", "", "session token (stdio only; default CB_SESSION_TOKEN or CB_MCP_TOKEN)")
	flag.Parse()

	transport := strings.ToLower(strings.TrimSpace(*transportFlag))
	if transport != "http" && transport != "stdio" {
		fatal("invalid -transport: expected http or stdio")
	}

	cfg, err := config.Load()
	if err != nil {
		fatal("load config: " + err.Error())
	}
	if transport == "http" {
		if *hostFlag != "" {
			cfg.MCPHost = *hostFlag
		}
		if *portFlag >= 0 {
			cfg.MCPPort = *portFlag
		}
		if cfg.MCPHost == "" {
			cfg.MCPHost = cfg.Host
		}
		if cfg.MCPPort <= 0 {
			cfg.MCPPort = 8788
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		fatal("open database: " + err.Error())
	}
	defer pool.Close()
	if cfg.AutoMigrate {
		if err := db.Migrate(ctx, pool); err != nil {
			fatal("migrate database: " + err.Error())
		}
	}
	svc := service.New(pool, cfg, nil)
	defer svc.Close()
	app := &httpapi.App{Svc: svc, Cfg: cfg}

	switch transport {
	case "stdio":
		runStdio(ctx, app, *tokenFlag)
	case "http":
		runHTTP(ctx, app, cfg)
	}
}

// runStdio serves one authenticated Context Broker session over stdin/stdout.
// The bearer token is resolved once at startup; every tool call is scoped to
// that session, exactly like the HTTP transport with an Authorization header.
func runStdio(ctx context.Context, app *httpapi.App, tokenFlag string) {
	token := strings.TrimSpace(tokenFlag)
	if token == "" {
		token = strings.TrimSpace(os.Getenv("CB_SESSION_TOKEN"))
	}
	if token == "" {
		token = strings.TrimSpace(os.Getenv("CB_MCP_TOKEN"))
	}
	if token == "" {
		fatal("stdio transport requires a session token: pass -token or set CB_SESSION_TOKEN")
	}
	server, err := app.NewMCPServerForToken(ctx, token)
	if err != nil {
		fatal("MCP authentication failed: " + err.Error())
	}
	slog.Info("context-broker MCP stdio server started", "tools", 8)
	if err := server.Run(ctx, &mcp.StdioTransport{}); err != nil && !errors.Is(err, context.Canceled) {
		fatal("MCP stdio server failed: " + err.Error())
	}
}

// runHTTP serves the Streamable HTTP MCP endpoint on a dedicated listener.
// /v1/mcp and /mcp are equivalent aliases; /health checks database
// connectivity. Auth and session ownership are handled by httpapi.MCPHandler.
func runHTTP(ctx context.Context, app *httpapi.App, cfg config.Config) {
	mux := http.NewServeMux()
	handler := app.MCPHandler()
	mux.Handle("/v1/mcp", handler)
	mux.Handle("/mcp", handler)
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		pingCtx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := app.Svc.DB.Ping(pingCtx); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "degraded", "service": "context-broker-mcp"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "service": "context-broker-mcp", "version": "0.1.0"})
	})

	server := &http.Server{
		Addr:              fmt.Sprintf("%s:%d", cfg.MCPHost, cfg.MCPPort),
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() {
		slog.Info("context-broker MCP HTTP server listening", "addr", "http://"+server.Addr+"/v1/mcp", "alias", "http://"+server.Addr+"/mcp")
		errCh <- server.ListenAndServe()
	}()
	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			fatal("MCP HTTP server failed: " + err.Error())
		}
	}
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func fatal(msg string) {
	slog.Error(msg)
	os.Exit(1)
}
