package plexapi

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/cplieger/go/httpclient"
)

// UnknownAnswerError is returned when Plex's answer does not say whether this
// server holds what the request named. Its 404 answers a call naming an object
// (an item, a section, a media part) and one no builder classified ([RawPath],
// [RawListPath]); its 200 answers a body no read can use whatever its shape,
// which its message names. A 404 names no server, so four different causes
// answer identically (testdata/README.md).
type UnknownAnswerError struct {
	// Method is the request method.
	Method string
	// Path is the request's route: the server-relative path alone, with the
	// query string stripped. A path a caller builds ([Client.Get],
	// [Client.GetInto], [RawPath]) is rendered as written, so a credential
	// pasted into one of its route segments survives here; the one route this
	// package builds from an argument, [TV.SharedServers], names that
	// segment's placeholder rather than the identifier passed. Plex accepts
	// X-Plex-Token as a query parameter, so a query a caller built can carry
	// the credential, and this field reaches a consumer's logs.
	Path string
	// Code is the answer's status: 404, or 200 for an answer Plex wrote that no
	// read can use.
	Code int

	// namedObject records that the request's path addressed an object, which
	// is what lets Error name the subject. A value built outside this package
	// leaves it false, so such a message names no subject rather than naming
	// one the builder never claimed.
	namedObject bool

	// flaw records what made a 200 unusable, which is what Error names. Its
	// zero value is the keyless answer, so a value built outside this package
	// reports the case its exported fields describe rather than one only this
	// package detects.
	flaw answerFlaw
}

// answerFlaw says what made a 200 unusable: one rule, "a 200 that is not a
// usable Plex answer is an unknown answer", holds for every body shape, so a
// new shape adds a message here rather than a second error class.
type answerFlaw int

const (
	// answerKeyless is an envelope that does not hold the asked rating key.
	answerKeyless answerFlaw = iota
	// answerEnvelopeless is a body carrying no MediaContainer envelope at all.
	answerEnvelopeless
	// answerTrailingData is a body carrying more than one JSON value.
	answerTrailingData
	// answerValueless is a non-empty body that starts no JSON value at all.
	answerValueless
	// answerInvalidKey is a row naming a key that breaks the rating key rule.
	answerInvalidKey
)

// Error implements the error interface.
func (e *UnknownAnswerError) Error() string {
	if e.Code == http.StatusOK {
		switch e.flaw {
		case answerEnvelopeless:
			return fmt.Sprintf("plex %s %s: Plex answered 200 with no MediaContainer envelope, so "+
				"the answer carries no payload at all, which is not an envelope carrying nothing: "+
				"an empty body, null or {} is what a wrong base URL or a non-Plex origin answers, "+
				"while a Plex server answers an envelope whatever it holds, one with zero rows "+
				"when it holds nothing", e.Method, e.Path)
		case answerTrailingData:
			return fmt.Sprintf("plex %s %s: Plex answered 200 with data after the JSON value, so "+
				"the body is not one Plex answer: two concatenated answers, a stream of JSON "+
				"values or an error page appended to an envelope is what a wrong base URL or a "+
				"proxy answers, while a Plex server answers exactly one JSON value", e.Method, e.Path)
		case answerValueless:
			return fmt.Sprintf("plex %s %s: Plex answered 200 with a body that starts no JSON "+
				"value, so the answer carries no payload at all: whitespace alone is what a wrong "+
				"base URL, a non-Plex origin or a proxy answers, and the same origin answers it "+
				"the same way, while a Plex server answers exactly one JSON value", e.Method, e.Path)
		case answerInvalidKey:
			return fmt.Sprintf("plex %s %s: Plex answered 200 with a grandparentRatingKey that breaks "+
				"the rating key rule (%s), so the answer names no show a read can use: a Plex server "+
				"writes every rating key that way, while a wrong base URL, a non-Plex origin or a "+
				"proxy answers whatever it holds", e.Method, e.Path, invalidKeyRule)
		}
		return fmt.Sprintf("plex %s %s: Plex answered 200 without the rating key the request "+
			"asked for, so whether this server holds that key is unknown: another Plex server "+
			"behind a wrong base URL answers a read naming a key the same way", e.Method, e.Path)
	}
	meaning := "does not hold or does not serve what the request named, which no builder " +
		"classified, so whether that is an object or a route is unknown too"
	if e.namedObject {
		meaning = "does not hold the item, section or media part the request named, which is not " +
			"the same as that object being gone"
	}
	return fmt.Sprintf("plex %s %s: Plex answered %d, so this server %s: "+
		"the answer names no server, so a base URL pointing at another Plex server, or a path a "+
		"proxy rewrote, answers the same request the same way",
		e.Method, e.Path, e.Code, meaning)
}

var _ httpclient.Transient = (*UnknownAnswerError)(nil)

// IsTransient keys on whether the method is a write. A read's 404 is
// transient, since a remounted section, a finished scan or a corrected base
// URL answers differently and the transport never retries a 404; a write's is
// not, since its outcome is unknown and a retry wrapper acts on this verdict.
// A method RFC 9110 calls safe is a read, any other, an unset one included, a
// write. A 200 is never transient: the same origin decodes the same answer. No
// false here is absence: check which server answered ([Client.Identity]), then
// walk.
func (e *UnknownAnswerError) IsTransient() bool {
	if e.Code != http.StatusNotFound {
		return false
	}
	return isSafeMethod(e.Method)
}

// isSafeMethod reports whether method is one RFC 9110 section 9.2.1 defines as
// safe, which is what makes its 404 worth re-asking. An unset method is not
// one, so an error built outside this package reports not transient rather
// than licensing a re-send.
func isSafeMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
		return true
	default:
		return false
	}
}

// IsUnknownAnswer reports whether err is (or wraps) an *UnknownAnswerError.
func IsUnknownAnswer(err error) bool {
	_, ok := errors.AsType[*UnknownAnswerError](err)
	return ok
}

// ErrRouteNotServed is returned when Plex answers 404 for a call the library
// classified as a route, whose path names no object: this server does not serve
// it, a Plex Pass-gated statistics endpoint being the one a caller degrades on.
// A call naming an object and an unclassified one ([RawPath], [RawListPath]) answer
// *UnknownAnswerError, so no hand-built by-key read reaches a degradation arm;
// a by-key path handed to [Client.Get] or [Client.GetInto] still does, so read
// by key through [Client.FetchMetadataByKey]. Nothing is reported gone, the answer names no
// server, and a bad token is a 401. Wrapped, so errors.Is matches.
var ErrRouteNotServed = errors.New("route not served by this Plex server")

// ErrAmbiguousGUID is returned when one episode GUID matches library items
// under more than one show, so no single show key answers the lookup. The
// matches Plex listed all exist, so it is no evidence that a show is gone.
// Returned wrapped with method and path, so errors.Is matches it.
var ErrAmbiguousGUID = errors.New("episode GUID matches items under more than one show")

// StatusError is returned for a non-200 Plex response other than a 404 the
// Plex server itself wrote, after any transparent retries are exhausted. A 404
// without the X-Plex-Protocol header is one of these: something that is not
// the Plex server answered it, or an intermediary stripped the header off a
// Plex 404, which reads the same way (docs/migrating.md). So is the 401 a
// missing or wrong token gets (testdata/answers/answer-held-key-no-token.json).
// The plex.tv client ([TV.SharedServers]) returns a *StatusError for every
// non-200 answer, 404 included, and checks no marker.
type StatusError struct {
	Method string
	// Path is the request's route, with no query string, for the reason
	// [UnknownAnswerError.Path] gives.
	Path string
	Code int
}

// Error renders Code and its standard text from [http.StatusText], never the
// answer's reason phrase: the server or an intermediary writes that text, so a
// credential echoed into it would reach every log that prints this error.
func (e *StatusError) Error() string {
	if text := http.StatusText(e.Code); text != "" {
		return fmt.Sprintf("plex API %s %s: %d %s", e.Method, e.Path, e.Code, text)
	}
	return fmt.Sprintf("plex API %s %s: %d", e.Method, e.Path, e.Code)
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
	// Path is the request's route, with no query string, for the reason
	// [UnknownAnswerError.Path] gives.
	Path  string
	Limit int64
}

// Error implements the error interface.
func (e *ResponseTooLargeError) Error() string {
	return fmt.Sprintf("plex API %s %s: response exceeds %d-byte limit", e.Method, e.Path, e.Limit)
}

var _ httpclient.Transient = (*ResponseTooLargeError)(nil)

// IsTransient is false: a retry reads the same body under the same cap, so it
// fails the same way. Only the caller changes that, by raising a [Client]'s
// cap ([WithMaxBodyBytes], [WithMaxListBodyBytes]) and asking again;
// [TV.SharedServers] reads under the fixed [DefaultMaxBodyBytes].
func (e *ResponseTooLargeError) IsTransient() bool {
	return false
}

// InputError is returned when a call refuses its caller's argument before
// sending anything: a base URL or CA pin [New] cannot use, a request path that
// is empty, absolute or resolves to the server root, a malformed rating key,
// an empty GUID, or a metadata type, bound or page a builder refuses. Its
// message names the rule the argument broke and renders no address, key, GUID
// or token: a refused path renders its route with the query stripped, and a
// refused type, bound or page renders its numbers. It wraps the cause a refusal delegated:
// [httpclient.ErrNoCertsInPEM] for a CA pin holding no certificate.
type InputError struct {
	err error
}

// refuse forwards format and args to fmt.Errorf, so a %w verb names the cause
// the *InputError unwraps to.
func refuse(format string, args ...any) error {
	return &InputError{err: fmt.Errorf(format, args...)}
}

// Error implements the error interface.
func (e *InputError) Error() string {
	if e.err == nil {
		return "plexapi: invalid input"
	}
	return e.err.Error()
}

// Unwrap returns the cause a refusal delegated, nil for one the package made.
func (e *InputError) Unwrap() error {
	return errors.Unwrap(e.err)
}

var _ httpclient.Transient = (*InputError)(nil)

// IsTransient is false: a retry sends the same argument, which is refused the
// same way.
func (e *InputError) IsTransient() bool {
	return false
}

// IsInputError reports whether err is (or wraps) an *InputError.
func IsInputError(err error) bool {
	_, ok := errors.AsType[*InputError](err)
	return ok
}
