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
	// Path is the request's route, with no query string, for the reason
	// [UnknownAnswerError.Path] gives.
	Path  string
	Limit int64
}

// Error implements the error interface.
func (e *ResponseTooLargeError) Error() string {
	return fmt.Sprintf("plex API %s %s: response exceeds %d-byte limit", e.Method, e.Path, e.Limit)
}

// ReadStop names which answer ended a listing read short of the rows it
// accounted for, so a consumer matches the fault rather than reading a number.
type ReadStop int

const (
	// StopNoTotal is an answer carrying rows under no totalSize, which places
	// none of them in a listing: with no count to read them against, nothing
	// says whether they are the whole of it. IncompleteReadError.Total is the
	// highest count an earlier answer of the read gave, 0 when none did.
	StopNoTotal ReadStop = iota + 1
	// StopBelowTotal is an answer that listed no row while a totalSize the
	// read had already seen, that answer's own or an earlier one's, advertised
	// more rows than it had delivered: rows the server itself counted never
	// arrived. A read starting at or past that count is not this stop: it
	// ends complete with no row, there being none at or past its offset.
	StopBelowTotal
	// StopRowLimit is a read asked to hold more rows than the row cap in force
	// ([WithMaxListRows]) allows: its own rows, or the count its answers
	// advertised for the rows at or past its offset, passed the cap with a
	// further request still to go out. An answer that completed the listing is
	// not weighed, having nothing left to accumulate, and no origin's count
	// sets a caller's budget. An offset read yields the answer that reached the
	// cap; [Client.UpdatedSince] weighs a count its answer left undelivered
	// before yielding, and ends as an offset read does once its own yielded
	// rows pass the cap.
	StopRowLimit
	// StopNoProgress is a page repeating the rows the page before it
	// delivered: the server is answering every offset with the same window,
	// so the rest of the listing cannot be reached by paging. That page's
	// rows are yielded a second time before the stop and Read counts them.
	StopNoProgress
)

// String names the stop, so a log line or a metric label carries the name
// rather than the number. A value this package did not produce renders as
// its number.
func (s ReadStop) String() string {
	switch s {
	case StopNoTotal:
		return "StopNoTotal"
	case StopBelowTotal:
		return "StopBelowTotal"
	case StopRowLimit:
		return "StopRowLimit"
	case StopNoProgress:
		return "StopNoProgress"
	}
	return fmt.Sprintf("ReadStop(%d)", int(s))
}

// IncompleteReadError is returned when a listing read did not deliver the
// rows it accounted for: Stop names which stop happened, Read is the rows the
// read got through, and Total the highest row count its answers advertised (0
// when none did). A walk ending with no error read every row at or past
// page.Start its answers advertised, and any error ends it incomplete. No end
// here is a verdict on an item: no listing answer names the server that
// answered it, so absence stays the caller's conclusion from a complete walk
// plus a pinned server ([Client.Identity]).
type IncompleteReadError struct {
	// Method is the request method.
	Method string
	// Path is the request's route, with no query string, for the reason
	// [UnknownAnswerError] gives. Read and Total place the stop inside the
	// listing that route named.
	Path string
	// Stop names which answer ended the read.
	Stop ReadStop
	// Total is the row count the read had been told to expect, the highest
	// totalSize it saw, and 0 when no answer carried one.
	Total int64
	// Read is the rows the read got through before it stopped, the rows a
	// StopNoProgress page handed over twice included. A one-shot read
	// ([Client.SectionItemsPage], [Client.CountSectionItems]) reads no
	// page, so it reports 0, and [Client.SectionItems] discards the rows it
	// counts here rather than handing back half a listing.
	Read int64
	// Limit is the row cap that stopped the read under StopRowLimit
	// ([WithMaxListRows]), 0 under every other stop.
	Limit int64
}

// Error implements the error interface.
func (e *IncompleteReadError) Error() string {
	switch e.Stop {
	case StopNoTotal:
		if e.Total == 0 {
			return fmt.Sprintf("plex %s %s: Plex's answer carried no totalSize, so its rows cannot be "+
				"placed in a listing and the read stopped after %d rows: that reports this read, never "+
				"that the listing holds nothing more", e.Method, e.Path, e.Read)
		}
		return fmt.Sprintf("plex %s %s: Plex's answer carried no totalSize, so neither its own rows nor "+
			"the %d rows an earlier answer counted can be placed and the read stopped after %d rows: "+
			"that reports this read, never that the listing holds nothing more",
			e.Method, e.Path, e.Total, e.Read)
	case StopBelowTotal:
		return fmt.Sprintf("plex %s %s: Plex answered no row while an answer of this read advertised %d, "+
			"so the read stopped after %d rows instead of reading the listing out: that reports this read, "+
			"never that the rows it did not reach are gone", e.Method, e.Path, e.Total, e.Read)
	case StopRowLimit:
		// A read whose own rows passed the cap held them; one a count alone
		// passed never received them, so the two cannot share a verb.
		carried := "advertised"
		if e.Read > e.Limit {
			carried = "held"
		}
		return fmt.Sprintf("plex %s %s: Plex's answers %s more rows than the %d-row read cap "+
			"(WithMaxListRows), so the read stopped after %d rows: raise the cap for a library larger "+
			"than it, which every paged listing read is held to",
			e.Method, e.Path, carried, e.Limit, e.Read)
	case StopNoProgress:
		return fmt.Sprintf("plex %s %s: Plex answered the next page with the rows of the page before "+
			"it, so paging cannot reach the rest of this listing and the read stopped after %d rows: "+
			"that reports this read, never that the rows it did not reach are gone", e.Method, e.Path, e.Read)
	}
	return fmt.Sprintf("plex %s %s: the read stopped after %d rows of %d",
		e.Method, e.Path, e.Read, e.Total)
}

// IsIncompleteRead reports whether err is (or wraps) an *IncompleteReadError,
// whichever stop it names.
func IsIncompleteRead(err error) bool {
	_, ok := errors.AsType[*IncompleteReadError](err)
	return ok
}

// TieOverflowError ends an [Client.UpdatedSince] walk at an updatedAt second
// holding more rows than the tie limit ([WithMaxTieRows]) allows, or at an
// answer the read cap refused inside such a second, which Cause then carries.
// The walk reads a second whole, since stepping into it by offset can skip a
// row that leaves the second mid-walk, so the limit is where it stops growing
// the request; the rows it yielded before that second stand. To get past it,
// read the section out with [Client.WalkSectionItems], or raise the cap with
// [WithMaxListBodyBytes] where Cause is set (docs/walks.md).
type TieOverflowError struct {
	// Cause is the read-cap error that stopped the walk inside the tie, nil
	// when the row limit stopped it.
	Cause error
	// Method is the request method.
	Method string
	// Path is the request's route, with no query string, for the reason
	// [UnknownAnswerError] gives. Bound names the second the walk stopped at.
	Path string
	// Bound is the updatedAt second the walk could not get past.
	Bound int64
	// Rows is the rows already read at Bound when the walk stopped.
	Rows int64
	// Limit is the row limit in force ([WithMaxTieRows]).
	Limit int64
}

// Error implements the error interface.
func (e *TieOverflowError) Error() string {
	if e.Cause != nil {
		return fmt.Sprintf("plex %s %s: the %d items already read at updatedAt %d grew this request until "+
			"Plex's answer passed the read cap, so this incremental walk cannot reach the rest of that "+
			"second: raise the cap (WithMaxListBodyBytes) or read the section out instead: %v",
			e.Method, e.Path, e.Rows, e.Bound, e.Cause)
	}
	return fmt.Sprintf("plex %s %s: at least %d items share updatedAt %d, past the %d-row tie limit "+
		"(WithMaxTieRows), so this incremental walk cannot reach the rest of that second: read the "+
		"section out instead", e.Method, e.Path, e.Rows, e.Bound, e.Limit)
}

// Unwrap returns Cause, so a read-cap stop inside a tie still matches
// *ResponseTooLargeError.
func (e *TieOverflowError) Unwrap() error { return e.Cause }
