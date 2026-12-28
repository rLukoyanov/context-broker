package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/context-broker/context-broker/internal/adapters"
	"github.com/context-broker/context-broker/internal/apperr"
	"github.com/context-broker/context-broker/internal/config"
	"github.com/context-broker/context-broker/internal/dashboard"
	"github.com/context-broker/context-broker/internal/service"
)

// App wires the service layer into the REST + MCP HTTP surface.
type App struct {
	Svc *service.Service
	Cfg config.Config
	// Adapters is the optional manager of configured pull adapters. It is nil
	// when no CB_ADAPTERS_* configuration is present; push adapter endpoints
	// work regardless because they write directly through the service.
	Adapters *adapters.Manager

	mcpOnce   sync.Once
	mcpSDK    http.Handler
	mcpMu     sync.Mutex
	mcpOwners map[string]string
}

func newRequestID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return "req_" + hex.EncodeToString(b)
}

func bearerToken(r *http.Request) string {
	header := strings.TrimSpace(r.Header.Get("Authorization"))
	if header == "" {
		return ""
	}
	parts := strings.SplitN(header, " ", 2)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return ""
	}
	return strings.TrimSpace(parts[1])
}

func tokenHash(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

func (a *App) resolveAuth(r *http.Request) (*service.Auth, error) {
	return a.resolveToken(r.Context(), bearerToken(r))
}

// resolveToken maps a raw bearer token to an admin or session Auth context.
// Admin tokens are compared in constant time; session tokens are looked up by
// their SHA-256 hash in PostgreSQL.
func (a *App) resolveToken(ctx context.Context, token string) (*service.Auth, error) {
	if token == "" {
		return nil, apperr.New("UNAUTHENTICATED", "Missing bearer token", http.StatusUnauthorized, nil, false)
	}
	adminHash := sha256.Sum256([]byte(a.Cfg.AdminToken))
	candidateHash := sha256.Sum256([]byte(token))
	if a.Cfg.AdminToken != "" && subtle.ConstantTimeCompare(adminHash[:], candidateHash[:]) == 1 {
		return &service.Auth{Type: "admin", WorkspaceID: a.Cfg.WorkspaceID, Token: token}, nil
	}
	if a.Cfg.IngestToken != "" {
		ingestHash := sha256.Sum256([]byte(a.Cfg.IngestToken))
		if subtle.ConstantTimeCompare(ingestHash[:], candidateHash[:]) == 1 {
			return &service.Auth{Type: "ingest", WorkspaceID: a.Cfg.WorkspaceID, Token: token}, nil
		}
	}
	session, err := a.Svc.FindSessionByToken(ctx, token)
	if err != nil {
		return nil, err
	}
	return &service.Auth{Type: "session", WorkspaceID: session.WorkspaceID, SessionID: session.ID, Token: token}, nil
}

// NewMCPServerForToken validates a session token and builds an MCP server
// scoped to that session. It is used by the standalone stdio transport
// (cmd/cb-mcp) where there is no HTTP Authorization header.
func (a *App) NewMCPServerForToken(ctx context.Context, token string) (*mcp.Server, error) {
	if strings.TrimSpace(token) == "" {
		return nil, apperr.New("UNAUTHENTICATED", "Missing session token", http.StatusUnauthorized, nil, false)
	}
	auth, err := a.resolveToken(ctx, strings.TrimSpace(token))
	if err != nil {
		return nil, err
	}
	if auth.Type != "session" {
		return nil, apperr.Forbidden("MCP server requires a session token")
	}
	return a.newMCPServer(auth), nil
}

func (a *App) withAuth(adminOnly, sessionOnly bool, fn func(w http.ResponseWriter, r *http.Request, auth *service.Auth)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		auth, err := a.resolveAuth(r)
		if err != nil {
			a.writeError(w, r, err)
			return
		}
		if adminOnly && auth.Type != "admin" {
			a.writeError(w, r, apperr.Forbidden("Admin token required"))
			return
		}
		if sessionOnly && auth.Type != "session" {
			a.writeError(w, r, apperr.Forbidden("This endpoint requires a session token"))
			return
		}
		actual := w
		var rec *statusRecorder
		if a.Svc != nil && auth.Type == "admin" && auditableAdminMutation(r.Method, r.URL.Path) {
			rec = &statusRecorder{ResponseWriter: w}
			actual = rec
		}
		fn(actual, r, auth)
		if rec != nil {
			status := rec.status
			if status == 0 {
				status = http.StatusOK
			}
			if status >= 200 && status < 400 {
				reqID, _ := r.Context().Value(requestIDCtxKey).(string)
				action := r.Pattern
				if action == "" {
					action = r.Method + " " + r.URL.Path
				}
				ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Second)
				if err := a.Svc.RecordAudit(ctx, auth.WorkspaceID, auth.Type, auth.SessionID, r.Method, r.URL.Path, action, reqID, status); err != nil {
					slog.Error("audit record failed", "error", err)
				}
				cancel()
			}
		}
	}
}

// auditableAdminMutation reports whether an admin request should be written to
// audit_log. Read-only GET/HEAD calls are not mutations, and the MCP transport
// is excluded so audit never wraps its streaming response writer.
func auditableAdminMutation(method, path string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
	default:
		return false
	}
	return !strings.HasPrefix(path, "/v1/mcp") && !strings.HasPrefix(path, "/mcp")
}

// statusRecorder captures the response status for audit logging while
// preserving optional ResponseWriter capabilities (Flusher/Unwrap for
// http.ResponseController).
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.ResponseWriter.Write(b)
}

func (r *statusRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func (a *App) writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if body == nil {
		return
	}
	if err := json.NewEncoder(w).Encode(body); err != nil {
		slog.Error("write response failed", "error", err)
	}
}

func (a *App) writeError(w http.ResponseWriter, r *http.Request, err error) {
	reqID, _ := r.Context().Value(requestIDCtxKey).(string)
	if ae, ok := apperr.As(err); ok {
		a.writeJSON(w, ae.Status, ae.Body(reqID))
		return
	}
	slog.Error("unhandled request error", "request_id", reqID, "error", err)
	internal := apperr.New("INTERNAL", "Internal server error", http.StatusInternalServerError, nil, true)
	a.writeJSON(w, http.StatusInternalServerError, internal.Body(reqID))
}

func (a *App) requestIDMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqID := strings.TrimSpace(r.Header.Get("X-Request-Id"))
		if reqID == "" {
			reqID = newRequestID()
		}
		w.Header().Set("X-Request-Id", reqID)
		ctx := context.WithValue(r.Context(), requestIDCtxKey, reqID)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (a *App) recoverMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				slog.Error("recovered panic", "panic", rec)
				a.writeError(w, r, fmt.Errorf("panic: %v", rec))
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func parseIfMatch(r *http.Request) (int, error) {
	raw := strings.TrimSpace(r.Header.Get("If-Match"))
	if raw == "" {
		return 0, apperr.New("PRECONDITION_REQUIRED", "If-Match header with the resource revision is required", http.StatusPreconditionRequired, nil, false)
	}
	raw = strings.TrimPrefix(raw, "W/")
	raw = strings.Trim(raw, `"`)
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 {
		return 0, apperr.Invalid("If-Match must contain a positive integer revision")
	}
	return n, nil
}

func requestIDFrom(r *http.Request, bodyRequestID string) (string, error) {
	headerKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	bodyKey := strings.TrimSpace(bodyRequestID)
	if headerKey != "" && bodyKey != "" && headerKey != bodyKey {
		return "", apperr.Invalid("Idempotency-Key header and request_id body field must match")
	}
	if headerKey != "" {
		return headerKey, nil
	}
	return bodyKey, nil
}

func queryLimit(r *http.Request, fallback int) (int, error) {
	raw := r.URL.Query().Get("limit")
	if raw == "" {
		return fallback, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > 100 {
		return 0, apperr.Validation("limit must be between 1 and 100", nil)
	}
	return n, nil
}

// Handler builds the full router (REST API, health check and MCP endpoint).
func (a *App) Handler() http.Handler {
	mux := http.NewServeMux()
	a.registerRoutes(mux)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		a.writeError(w, r, apperr.NotFound("Endpoint not found", nil))
	})
	// Middleware order: request id outermost so all errors/panics carry it.
	return a.requestIDMiddleware(a.recoverMiddleware(mux))
}

func (a *App) registerRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /health", a.handleHealth)
	mux.Handle("GET /dashboard", dashboard.Handler())
	mux.Handle("GET /dashboard/{$}", dashboard.Handler())
	a.registerMCP(mux)
	a.registerPoolRoutes(mux)
	a.registerTaskRoutes(mux)
	a.registerArtifactRoutes(mux)
	a.registerAdapterRoutes(mux)
	a.registerPullAdapterRoutes(mux)
	a.registerHookRoutes(mux)
	a.registerCodeGraphRoutes(mux)
	a.registerBatchPlannerRoutes(mux)
	a.registerSessionRoutes(mux)
	a.registerHandoffRoutes(mux)
	a.registerLeaseRoutes(mux)
	a.registerDecisionAndMetricRoutes(mux)
	a.registerAuditRoutes(mux)
}

func (a *App) handleHealth(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := a.Svc.DB.Ping(ctx); err != nil {
		a.writeJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "degraded", "service": "context-broker"})
		return
	}
	a.writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "service": "context-broker", "version": "0.1.0"})
}
