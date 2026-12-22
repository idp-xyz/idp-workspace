package transport

import "errors"

// hidden is an error of two texts: what a caller may read, and why, which may name a file or an address of the platform.
type hidden struct {
	said  string
	cause error
}

func (h *hidden) Error() string { return h.said }
func (h *hidden) Unwrap() error { return h.cause }

// Hide is an error that says one thing to a caller and keeps why for the log (ADR-0001 D80): Error() is what is said, and the cause is reached
// with errors.Is, errors.As and Cause.
func Hide(said string, cause error) error { return &hidden{said: said, cause: cause} }

// Cause is an error as the log wants it: what it says, and behind that everything Hide kept back. "" for no error.
func Cause(err error) string {
	if err == nil {
		return ""
	}
	var h *hidden
	if errors.As(err, &h) && h.cause != nil {
		return err.Error() + ": " + Cause(h.cause)
	}
	return err.Error()
}
