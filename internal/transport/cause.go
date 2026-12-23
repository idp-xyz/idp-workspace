package transport

import (
	"errors"
	"net/url"
	"strings"
)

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

// Cause is an error as the log wants it: what it says, and behind that everything Hide kept back. "" for no error. A call that failed is told with the
// address of the system and without the path and the query, which hold ids of runs and names of people (D104).
func Cause(err error) string {
	if err == nil {
		return ""
	}
	said := addressOnly(err, err.Error())
	var h *hidden
	if errors.As(err, &h) && h.cause != nil {
		return said + ": " + Cause(h.cause)
	}
	return said
}

// addressOnly is said, the text of err, with each *url.Error in err's tree told as `Op scheme://host: Err`.
func addressOnly(err error, said string) string {
	if u, ok := err.(*url.Error); ok {
		said = strings.ReplaceAll(said, u.Error(), u.Op+" "+address(u.URL)+": "+addressOnly(u.Err, u.Err.Error()))
	}
	switch in := err.(type) {
	case interface{ Unwrap() error }:
		if e := in.Unwrap(); e != nil {
			said = addressOnly(e, said)
		}
	case interface{ Unwrap() []error }:
		for _, e := range in.Unwrap() {
			said = addressOnly(e, said)
		}
	}
	return said
}

// address is the scheme and the host of a URL, cut out of the text: it may be one that does not parse, which is then the error.
func address(raw string) string {
	scheme, host := "", raw
	if i := strings.IndexAny(raw, ":/?#"); i > 0 && strings.HasPrefix(raw[i:], "://") {
		scheme, host = raw[:i+3], raw[i+3:]
	}
	if i := strings.IndexAny(host, "/?#"); i >= 0 {
		host = host[:i]
	}
	host = host[strings.LastIndex(host, "@")+1:] // never who it is called as
	if host == "" {
		return "(no address)"
	}
	return scheme + host
}
