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

func RequireSession(auth *Auth) error {
	if auth.Type != "session" {
		return apperr.Forbidden("This operation requires a session token")
	}
	return nil
}
