package plexapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/cplieger/go/httpclient/v2"
)

// ErrorKind is the class of a failed call: what the caller can do about it.
type ErrorKind int

// The kinds KindOf reports.
const (
	KindUnknown        ErrorKind = iota // nil, or an error no other kind names, such as an [InputError]
	KindOutcomeUnknown                  // a track change or RefreshMetadata got no clear answer, so Plex may have done it; read the item before you change a track again
	KindNotSent                         // a track change or RefreshMetadata found no connection, so Plex got nothing
	KindCanceled                        // the caller canceled the call
	KindNotAPI                          // something else than Plex answers at this address
	KindUnsupported                     // ErrRouteNotServed: this server does not serve the route
	KindRedirect                        // the server redirects, which plexapi does not follow
	KindRefused                         // a status no kind below names, or Plex's 404 to a path of the caller's own
	KindUnauthorized                    // 401, which a sign-in proxy can answer too, as each status below
	KindForbidden                       // 403
	KindNotFound                        // Plex's own 404 for an item, a section or a media part; another Plex at a wrong address answers it too, so it is no reason to delete anything (docs/how-it-works.md)
	KindRateLimited                     // 429
	KindTransient                       // another status that a later call can get past, such as 503
	KindBadAnswer                       // the answer is incomplete, damaged or over its cap
	KindNoAnswer                        // the server gave no whole answer: a connection that failed or broke off, a proxy that refused, a deadline
)

var kindWords = [...]string{
	"unknown", "outcome_unknown", "not_sent", "canceled", "not_api", "unsupported", "redirect", "refused",
	"unauthorized", "forbidden", "not_found", "rate_limited", "transient", "bad_answer", "no_answer",
}

// String is the kind's word for a log field, such as "no_answer".
func (k ErrorKind) String() string {
	if k < 0 || int(k) >= len(kindWords) {
		return "ErrorKind(" + strconv.Itoa(int(k)) + ")"
	}
	return kindWords[k]
}

// KindOf is err's kind. The error's own type holds the details.
func KindOf(err error) ErrorKind {
	if e, ok := errors.AsType[*kindError](err); ok {
		return e.kind
	}
	if e, ok := errors.AsType[*UnknownAnswerError](err); ok {
		return e.kind()
	}
	if e, ok := errors.AsType[*StatusError](err); ok {
		return e.kind()
	}
	switch {
	case errors.Is(err, ErrRouteNotServed):
		return KindUnsupported
	case has[*IncompleteReadError](err), has[*ResponseTooLargeError](err), has[*answerDecodeError](err),
		has[*sharedServersXMLError](err), errors.Is(err, ErrAmbiguousGUID):
		return KindBadAnswer
	case errors.Is(err, context.Canceled):
		return KindCanceled
	case errors.Is(err, context.DeadlineExceeded):
		return KindNoAnswer
	}
	return KindUnknown
}

func has[T error](err error) bool {
	_, ok := errors.AsType[T](err)
	return ok
}

// kindError gives an error with no type of its own its kind, and its text over a cause
// that may have another.
type kindError struct {
	error
	cause error
	kind  ErrorKind
}

func (e *kindError) Unwrap() error { return e.cause }

func fail(kind ErrorKind, format string, args ...any) error {
	err := fmt.Errorf("plexapi: "+format, args...)
	return &kindError{error: err, cause: err, kind: kind}
}

func badAnswer(format string, args ...any) error { return fail(KindBadAnswer, format, args...) }

// unanswered is the kind of a request that err kept from an answer.
func unanswered(method string, err error) ErrorKind {
	if isSafeMethod(method) {
		if errors.Is(err, context.Canceled) {
			return KindCanceled
		}
		return KindNoAnswer
	}
	switch httpclient.CauseOf(err) {
	case httpclient.CauseDNS, httpclient.CauseRefused: // a TLS failure can come after the request
		return KindNotSent
	}
	return KindOutcomeUnknown
}

// ownError is err, or ctx's error when the caller ended ctx with a cause, such as the
// refused connection of another call: net/http hands that over as this call's error.
func ownError(ctx context.Context, err error) error {
	if ended := ctx.Err(); ended != nil && context.Cause(ctx) != ended { //nolint:errorlint // Cause is Err itself without a cause of the caller's
		return ended
	}
	return err
}

func (e *UnknownAnswerError) kind() ErrorKind {
	switch {
	case e.Code == http.StatusNotFound && e.namedObject:
		return KindNotFound
	case e.Code == http.StatusNotFound:
		return KindRefused
	case !isSafeMethod(e.Method):
		return KindOutcomeUnknown
	}
	switch e.flaw {
	case answerEnvelopeless, answerTrailingData, answerValueless, answerNotJSON, answerIdentityless:
		return KindNotAPI
	}
	return KindBadAnswer
}

func (e *StatusError) kind() ErrorKind {
	if !isSafeMethod(e.Method) {
		switch e.Code { // from a proxy that may have passed the call on, 520 and 524 from Cloudflare's
		case http.StatusBadGateway, http.StatusGatewayTimeout, 520, 524:
			return KindOutcomeUnknown
		}
		if e.Code < 300 {
			return KindOutcomeUnknown
		}
	}
	switch {
	case e.Code == http.StatusUnauthorized:
		return KindUnauthorized
	case e.Code == http.StatusForbidden:
		return KindForbidden
	case e.Code == http.StatusNotFound && e.Path != sharedServersRoute:
		return KindNotAPI // Plex marks its own 404, plex.tv does not
	case e.Code == http.StatusTooManyRequests:
		return KindRateLimited
	case httpclient.IsRetryableStatus(e.Code):
		return KindTransient
	case e.Code >= 300 && e.Code < 400 && e.Code != http.StatusNotModified:
		return KindRedirect
	}
	return KindRefused
}
