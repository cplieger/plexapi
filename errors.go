package plexapi

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/cplieger/go/httpclient"
)

// UnknownAnswerError is returned when Plex's answer to a call whose path named
// an object does not say whether this server holds it: a 404, or a 200 whose
// envelope does not hold the asked rating key. The named object is an item, a
// section or, on a stream write, a media part; Path says which, and none of
// them is reported gone. A 404 says only that this server does not hold what
// the request named, and it names no server: a missing item, an unserved route
// and a refresh of a missing key are byte-identical on the wire
// (testdata/README.md names the recordings), as is another Plex server's
// answer behind a wrong base URL. Absence comes only from a complete walk.
type UnknownAnswerError struct {
	// Method is the request method.
	Method string
	// Path is the server-relative request path.
	Path string
	// Code is the answer's status: 404, or 200 for a by-key read whose answer
	// did not hold the key.
	Code int
}

// Error implements the error interface.
func (e *UnknownAnswerError) Error() string {
	if e.Code == http.StatusOK {
		return fmt.Sprintf("plex %s %s: Plex answered 200 without the rating key the request "+
			"asked for, so whether this server holds that key is unknown: another Plex server "+
			"behind a wrong base URL answers a read naming a key the same way", e.Method, e.Path)
	}
	return fmt.Sprintf("plex %s %s: Plex answered %d, so this server does not hold what the "+
		"request named, which is not the same as that item, section or media part being gone: "+
		"the answer names no server, so a base URL pointing at another Plex server, or a path a "+
		"proxy rewrote, answers the same request the same way",
		e.Method, e.Path, e.Code)
}

var _ httpclient.Transient = (*UnknownAnswerError)(nil)

// IsTransient follows the cause, not the type. A 404 is transient: a remounted
// section, a finished scan or a corrected base URL can make the same request
// answer differently, and the transport never retries a 404, so a caller bounds
// those attempts itself. A 200 is not: Plex answered completely, so the
// identical request decodes the identical rows. Neither answer, and no false
// here, is evidence of absence: another Plex server behind a wrong base URL
// answers the same way, so re-ask only after checking which server answered
// ([Client.Identity]), and read absence from a complete listing walk.
func (e *UnknownAnswerError) IsTransient() bool { return e.Code != http.StatusOK }

// IsUnknownAnswer reports whether err is (or wraps) an *UnknownAnswerError.
func IsUnknownAnswer(err error) bool {
	_, ok := errors.AsType[*UnknownAnswerError](err)
	return ok
}

// ErrRouteNotServed is returned when Plex answers 404 for a call whose path
// names no object: this server does not serve that route, a Plex Pass-gated
// statistics endpoint being the one a caller degrades on. A call naming an
// object gets *UnknownAnswerError instead, so a degradation arm matching this
// error swallows no failed read or write. It is no evidence that anything is
// gone: the answer names no server, so another Plex server behind a wrong base
// URL answers a hand-built by-key read the same way. A missing or wrong token
// is a 401. Returned wrapped with method and path, so errors.Is matches it.
var ErrRouteNotServed = errors.New("route not served by this Plex server")

// ErrAmbiguousGUID is returned when one episode GUID matches library items
// under more than one show, so no single show key answers the lookup. The
// matches Plex listed all exist, so it is no evidence that a show is gone.
// Returned wrapped with method and path, so errors.Is matches it.
var ErrAmbiguousGUID = errors.New("episode GUID matches items under more than one show")

// StatusError is returned for a non-200 Plex response other than a 404 the
// Plex server itself wrote, after any transparent retries are exhausted. Two
// kinds of 404 are these: one without the X-Plex-Protocol header, which
// something that is not the Plex server answered, and any 404 from the plex.tv
// client ([TV.SharedServers] with an unknown machine identifier), which
// plex.tv itself wrote. So is the 401 a missing or wrong token gets
// (testdata/answers/answer-held-key-no-token.json).
type StatusError struct {
	Method string
	Path   string
	Status string
	Code   int
}

// Error implements the error interface.
func (e *StatusError) Error() string {
	return fmt.Sprintf("plex API %s %s: %s", e.Method, e.Path, e.Status)
}

var _ httpclient.Transient = (*StatusError)(nil)

// IsTransient reports the answers httpclient's retry rule retries
// ([httpclient.IsRetryableStatus]): 408, 429 and a 5xx other than 501, 505,
// 506, 508, 510 and 511, whose answer repeats. httpclient.IsTransient then
// classifies a *StatusError like a transient transport error.
func (e *StatusError) IsTransient() bool {
	return httpclient.IsRetryableStatus(e.Code)
}

// IsConfigError reports whether err is a 4xx StatusError that IsTransient
// does not report, a configuration or authorization problem that will not
// fix itself.
func IsConfigError(err error) bool {
	se, ok := errors.AsType[*StatusError](err)
	if !ok {
		return false
	}
	return se.Code >= 400 && se.Code < 500 && !se.IsTransient()
}

// ResponseTooLargeError is returned when a response body exceeds the
// endpoint's read cap.
type ResponseTooLargeError struct {
	Method string
	Path   string
	Limit  int64
}

// Error implements the error interface.
func (e *ResponseTooLargeError) Error() string {
	return fmt.Sprintf("plex API %s %s: response exceeds %d-byte limit", e.Method, e.Path, e.Limit)
}
