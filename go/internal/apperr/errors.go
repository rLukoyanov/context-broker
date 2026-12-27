package apperr

import (
	"errors"
	"net/http"
)

// Error is an application error that maps directly to the HTTP error contract.
type Error struct {
	Code      string
	Message   string
	Status    int
	Details   map[string]any
	Retryable bool
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

func New(code, message string, status int, details map[string]any, retryable bool) *Error {
	return &Error{Code: code, Message: message, Status: status, Details: details, Retryable: retryable}
}

func Validation(message string, details map[string]any) *Error {
	return New("VALIDATION_ERROR", message, http.StatusUnprocessableEntity, details, false)
}

func Invalid(message string) *Error {
	return New("INVALID_REQUEST", message, http.StatusBadRequest, nil, false)
}

func NotFound(message string, details map[string]any) *Error {
	if message == "" {
		message = "Resource not found"
	}
	return New("NOT_FOUND", message, http.StatusNotFound, details, false)
}

func Forbidden(message string, details ...map[string]any) *Error {
	if message == "" {
		message = "Forbidden"
	}
	var d map[string]any
	if len(details) > 0 {
		d = details[0]
	}
	return New("FORBIDDEN", message, http.StatusForbidden, d, false)
}

func Conflict(code, message string, details map[string]any) *Error {
	return New(code, message, http.StatusConflict, details, false)
}

func Unprocessable(code, message string, details map[string]any) *Error {
	return New(code, message, http.StatusUnprocessableEntity, details, false)
}

func As(err error) (*Error, bool) {
	var e *Error
	if errors.As(err, &e) {
		return e, true
	}
	return nil, false
}

// Body returns the API error envelope.
func (e *Error) Body(requestID string) map[string]any {
	body := map[string]any{
		"code":      e.Code,
		"message":   e.Message,
		"retryable": e.Retryable,
	}
	if len(e.Details) > 0 {
		body["details"] = e.Details
	}
	if requestID != "" {
		body["request_id"] = requestID
	}
	return map[string]any{"error": body}
}
