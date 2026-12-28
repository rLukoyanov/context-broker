package service

import "github.com/context-broker/context-broker/internal/apperr"

// Auth is the resolved authentication context for one API request.
type Auth struct {
	Type        string // "admin" or "session"
	WorkspaceID string
	SessionID   string
	Token       string
}

func (a *Auth) IsAdmin() bool { return a.Type == "admin" }

func AssertSessionAccess(auth *Auth, sessionID string) error {
	if auth.IsAdmin() {
		return nil
	}
	if auth.SessionID != sessionID {
		return apperr.Forbidden("You cannot access another session")
	}
	return nil
}

func RequireAdmin(auth *Auth) error {
	if !auth.IsAdmin() {
		return apperr.Forbidden("Admin token required")
	}
	return nil
}

// IsTrustedTelemetry reports whether auth may write trusted telemetry sources
// (gateway/hooks/sdk) and use hooks adapter semantics. Admin and ingest tokens
// are trusted; session tokens are treated as self-report.
func (a *Auth) IsTrustedTelemetry() bool {
	return a.Type == "admin" || a.Type == "ingest"
}

// AssertTelemetryAccess allows admin/ingest tokens and the owning session to
// read/write a session's manifest and telemetry. Ingest tokens are limited to
// telemetry endpoints and are rejected by AssertSessionAccess everywhere else.
func AssertTelemetryAccess(auth *Auth, sessionID string) error {
	if auth.IsTrustedTelemetry() {
		return nil
	}
	if auth.Type == "session" && auth.SessionID == sessionID {
		return nil
	}
	return apperr.Forbidden("You cannot access another session")
}

func RequireSession(auth *Auth) error {
	if auth.Type != "session" {
		return apperr.Forbidden("This operation requires a session token")
	}
	return nil
}
