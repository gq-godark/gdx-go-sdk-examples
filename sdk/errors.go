package godark

import (
	"errors"
	"time"
)

// Error hierarchy mirrors python / rust / js. All concrete error types embed
// baseError so callers can type-assert via errors.As with a specific subtype:
//
//	var oe *godark.OrderError
//	if errors.As(err, &oe) {
//	    log.Printf("order rejected: code=%s reason=%s", oe.ErrorCode, oe.Message)
//	}

// baseError is the common payload every SDK error carries. It is unexported
// so the public-facing API is the concrete subtypes (OrderError, etc.). The
// struct cannot be named `Error` because that would shadow the Error() method
// added by errors.New-style errors when the field is accessed by name.
type baseError struct {
	// Kind is the category of error ("OrderError", "AuthenticationError",
	// ...); used by Error() formatting and as a programmatic discriminator.
	Kind string
	// Message is the human-readable description.
	Message string
}

// Error implements the standard error interface.
func (e *baseError) Error() string {
	if e.Kind == "" {
		return e.Message
	}
	return e.Kind + ": " + e.Message
}

// AuthenticationError is returned when API key authentication fails.
type AuthenticationError struct{ baseError }

func newAuthenticationError(msg string) *AuthenticationError {
	return &AuthenticationError{baseError{Kind: "AuthenticationError", Message: msg}}
}

// SessionError is returned when the HPKE session cannot be set up or is missing.
type SessionError struct{ baseError }

func newSessionError(msg string) *SessionError {
	return &SessionError{baseError{Kind: "SessionError", Message: msg}}
}

// OrderError is returned when the sequencer rejects an order. ErrorCode
// carries the symbolic reason (e.g. "PRICE_DEVIATION_TOO_LARGE") when the
// server provided one; it's empty for free-form rejects.
type OrderError struct {
	baseError
	// ErrorCode is the symbolic error code. Empty when the server emitted
	// a free-form rejection without a code.
	ErrorCode string
	// UserMessage is catalog default English when FindOrderErrorCode hits.
	UserMessage string
}

func newOrderError(msg, errorCode string, userMessage ...string) *OrderError {
	um := ""
	if len(userMessage) > 0 {
		um = userMessage[0]
	}
	return &OrderError{
		baseError:   baseError{Kind: "OrderError", Message: msg},
		ErrorCode:   errorCode,
		UserMessage: um,
	}
}

// ConnectionError is returned on WebSocket transport-level failures.
type ConnectionError struct {
	baseError
	// notSent is true when the command never reached the socket.
	notSent bool
	cause   error
}

func newConnectionError(msg string) *ConnectionError {
	return &ConnectionError{baseError: baseError{Kind: "ConnectionError", Message: msg}}
}

// newNotSentError is a connection failure before the command was written.
// A place that fails this way is definitive: nothing reached the venue.
func newNotSentError(msg string) *ConnectionError {
	e := newConnectionError(msg)
	e.notSent = true
	return e
}

func wrapConnectionError(cause error) *ConnectionError {
	e := newConnectionError(cause.Error())
	e.cause = cause
	return e
}

func (e *ConnectionError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.cause
}

// EncryptionError is returned when AES-GCM encryption or decryption fails.
// AfterSend is true when the request was sent and only its reply could not
// be opened, so the command may have been applied.
type EncryptionError struct {
	baseError
	AfterSend bool
}

func newEncryptionError(msg string) *EncryptionError {
	return &EncryptionError{baseError: baseError{Kind: "EncryptionError", Message: msg}}
}

// newReplyEncryptionError is an EncryptionError for a reply that was received
// but could not be decrypted or decoded.
func newReplyEncryptionError(msg string) *EncryptionError {
	e := newEncryptionError(msg)
	e.AfterSend = true
	return e
}

// TimeoutError is returned when a command does not receive an ack within the
// configured response window.
type TimeoutError struct{ baseError }

func newTimeoutError(msg string) *TimeoutError {
	return &TimeoutError{baseError{Kind: "TimeoutError", Message: msg}}
}

// OrderNotFoundError is the single not-found result for an unknown order and
// for an order owned by another account. Those cases are not distinguished.
// After an unknown place outcome, this error means the client id is absent
// and PlaceOrder may be retried with the same id.
type OrderNotFoundError struct{ baseError }

func newOrderNotFoundError() *OrderNotFoundError {
	return &OrderNotFoundError{baseError{
		Kind:    "OrderNotFoundError",
		Message: "order not found",
	}}
}

// UnknownOutcomeError means a place did not receive a definitive ack and a
// follow-up Get Order failed. The place is not retried.
type UnknownOutcomeError struct {
	baseError
	Query error
}

func newUnknownOutcomeError(clientOrderID string, query error) *UnknownOutcomeError {
	msg := "place outcome unknown for client_order_id " + clientOrderID + "; Get Order failed"
	if query != nil {
		msg += ": " + query.Error()
	}
	return &UnknownOutcomeError{
		baseError: baseError{Kind: "UnknownOutcomeError", Message: msg},
		Query:     query,
	}
}

func (e *UnknownOutcomeError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Query
}

// RateLimitError is a login or reconnect rate limit. RetryAfter is the
// minimum wait before the next login or reconnect. Place is not retried.
type RateLimitError struct {
	baseError
	RetryAfter time.Duration
}

func newRateLimitError(msg string, retryAfter time.Duration) *RateLimitError {
	return &RateLimitError{
		baseError:  baseError{Kind: "RateLimitError", Message: msg},
		RetryAfter: retryAfter,
	}
}

// PlaceMayRetry reports whether a failed place confirmed that the client
// order id is absent, so the caller may PlaceOrder again with the same id.
// UnknownOutcomeError is not retryable.
func PlaceMayRetry(err error) bool {
	var nf *OrderNotFoundError
	return errors.As(err, &nf)
}
