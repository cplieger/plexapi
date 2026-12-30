package plexapi

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/cplieger/go/httpclient/v2"
)

// UnknownAnswerError is returned when Plex's answer does not say whether this
// server holds what the request named. Its Plex-marked 404 answers a call
// naming an object (an item, a section, a media part) and one no builder
// classified ([RawPath], [RawListPath]); its 200 answers a body the read that
// got it cannot use, or a write with content Plex did not mark, which its
// message names. A 404 names no server, so four different causes answer
// identically (testdata/README.md).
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
	// Code is the answer's status: 404, or 200 for an answer the call cannot use.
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

	// cause is what encoding/json said of a body that is no enveloped JSON.
	cause error
}

// Unwrap returns the decoder's *json.SyntaxError for a body that is not JSON, a web
// page for one, its *json.UnmarshalTypeError for a JSON value that is no object, and
// nil otherwise. Neither quotes more of the answer than its first bad character.
func (e *UnknownAnswerError) Unwrap() error { return e.cause }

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
	// answerNotJSON is a body that is not JSON, such as a web page.
	answerNotJSON
	// answerCountless is a count read's envelope carrying no totalSize.
	answerCountless
	// answerInvalidKey is a row naming a key that breaks the rating key rule.
	answerInvalidKey
	// answerIdentityless is an identity envelope naming no machineIdentifier.
	answerIdentityless
	// answerForeign is a write answered with content and no X-Plex-Protocol.
	answerForeign
	// answerSearchUncounted is a file search's envelope carrying no totalSize.
	answerSearchUncounted
	// answerSearchMissized is a file search's size missing or not its rows'.
	answerSearchMissized
	// answerSearchOverflow is a file search counting more matches than it lists.
	answerSearchOverflow
	// answerSearchUndercounted is a file search counting fewer than it lists.
	answerSearchUndercounted
	// answerSearchPartless is a file search row with no part naming a file.
	answerSearchPartless
)

// Error implements the error interface.
func (e *UnknownAnswerError) Error() string {
	if e.Code == http.StatusOK {
		return e.unusable()
	}
	meaning := "does not hold or does not serve what the request named, which no builder " +
		"classified, so whether that is an object or a route is unknown too"
	if e.namedObject {
		meaning = "does not hold the item, section or media part the request named, which is not " +
			"the same as that object being gone"
	}
	return fmt.Sprintf("plexapi: %s %s: Plex answered %d, so this server %s: "+
		"the answer names no server, so a base URL pointing at another Plex server, or a path a "+
		"proxy rewrote, answers the same request the same way",
		e.Method, e.Path, e.Code, meaning)
}

// unusable is Error for a 200, by its flaw.
func (e *UnknownAnswerError) unusable() string {
	switch e.flaw {
	case answerEnvelopeless:
		return fmt.Sprintf("plexapi: %s %s: Plex answered 200 with no MediaContainer envelope: "+
			"an empty body, null, {} or a list is what a wrong base URL or a non-Plex origin answers, "+
			"while a Plex server answers an envelope whatever it holds, one with zero rows "+
			"when it holds nothing", e.Method, e.Path)
	case answerTrailingData:
		return fmt.Sprintf("plexapi: %s %s: Plex answered 200 with data after the JSON value, so "+
			"the body is not one Plex answer: two concatenated answers, a stream of JSON "+
			"values or an error page appended to an envelope is what a wrong base URL or a "+
			"proxy answers, while a Plex server answers exactly one JSON value", e.Method, e.Path)
	case answerValueless:
		return fmt.Sprintf("plexapi: %s %s: Plex answered 200 with a body that starts no JSON "+
			"value, so the answer carries no payload at all: whitespace alone is what a wrong "+
			"base URL, a non-Plex origin or a proxy answers, and the same origin answers it "+
			"the same way, while a Plex server answers exactly one JSON value", e.Method, e.Path)
	case answerNotJSON:
		return fmt.Sprintf("plexapi: %s %s: a 200 answered with a body that is not JSON (%v), such as "+
			"a web page, so no read can use it: check the base URL and any proxy in front of "+
			"Plex", e.Method, e.Path, e.cause)
	case answerCountless:
		return fmt.Sprintf("plexapi: %s %s: Plex answered 200 with an envelope carrying no "+
			"totalSize, so the answer counts nothing: a count read as 0 there would say the "+
			"section holds no item, which is what an intermediary stripping the field answers "+
			"too, while a Plex server counts the rows a listing holds", e.Method, e.Path)
	case answerInvalidKey:
		return fmt.Sprintf("plexapi: %s %s: Plex answered 200 with a grandparentRatingKey that breaks "+
			"the rating key rule (%s), so the answer names no show a read can use: a Plex server "+
			"writes every rating key that way, while a wrong base URL, a non-Plex origin or a "+
			"proxy answers whatever it holds", e.Method, e.Path, invalidKeyRule)
	case answerIdentityless:
		return fmt.Sprintf("plexapi: %s %s: Plex answered 200 with an envelope carrying no "+
			"machineIdentifier or an empty one, so the answer names no server: pinned as \"\", "+
			"it would match the next answer naming none and refuse the real server, while a "+
			"Plex server names itself in every identity answer", e.Method, e.Path)
	case answerForeign:
		return fmt.Sprintf("plexapi: %s %s: a 200 with content and without Plex's X-Plex-Protocol "+
			"header answered, so nothing says that Plex made the change: a proxy's sign-in page "+
			"or a wrong base URL answers that way, while Plex answers a change that worked with "+
			"an empty body", e.Method, e.Path)
	case answerSearchUncounted:
		return fmt.Sprintf("plexapi: %s %s: Plex answered a file search with an envelope carrying no "+
			"totalSize, so nothing says its rows are every match: the search asks for a page, which "+
			"Plex counts, and an empty answer read without the count would say no item holds the "+
			"file", e.Method, e.Path)
	case answerSearchMissized:
		return fmt.Sprintf("plexapi: %s %s: Plex answered a file search with a size that is missing or "+
			"differs from the rows it lists, so the answer does not say it holds what it carries: a "+
			"cut or rewritten body answers that way, while a Plex server sizes every answer by its "+
			"rows", e.Method, e.Path)
	case answerSearchOverflow:
		return fmt.Sprintf("plexapi: %s %s: Plex answered a file search counting more matches than the "+
			"rows it lists, so the matches did not all arrive in the one page the search asks for "+
			"and the file's holders cannot be told from the rows that came", e.Method, e.Path)
	case answerSearchUndercounted:
		return fmt.Sprintf("plexapi: %s %s: Plex answered a file search counting fewer matches than the "+
			"rows it lists, so its count and its rows contradict each other and neither places "+
			"the rows", e.Method, e.Path)
	case answerSearchPartless:
		return fmt.Sprintf("plexapi: %s %s: Plex answered a file search with a row carrying no media "+
			"part that names a file, so the row cannot be matched against the file asked for: Plex "+
			"sends every part of a row its section search matched", e.Method, e.Path)
	default:
		return fmt.Sprintf("plexapi: %s %s: Plex answered 200 without the rating key the request "+
			"asked for, so whether this server holds that key is unknown: another Plex server "+
			"behind a wrong base URL answers a read naming a key the same way", e.Method, e.Path)
	}
}

var _ httpclient.Transient = (*UnknownAnswerError)(nil)

// IsTransient keys on whether the method is a write. A read's 404 is
// transient, since a remounted section, a finished scan or a corrected base
// URL answers differently and the transport never retries a 404; a write's is
// not, since the same write finds the same.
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

// ErrRouteNotServed is returned when Plex answers 404 for a call classified as
// a route, whose path names no object: this server does not serve it, as with a
// Plex Pass-gated statistics endpoint. A call naming an object and an
// unclassified one ([RawPath], [RawListPath]) answer *UnknownAnswerError, so no
// hand-built by-key read reaches a degradation arm; a by-key path handed to
// [Client.Get] or [Client.GetInto] still does, so read by key through
// [Client.FetchMetadataByKey]. Nothing is reported gone and the answer names no
// server; a bad token is a 401. errors.Is matches it wrapped.
var ErrRouteNotServed = errors.New("route not served by this Plex server")

// ErrAmbiguousGUID is returned when one episode GUID matches library items
// under more than one show, so no single show key answers the lookup. The
// matches Plex listed all exist, so it is no evidence that a show is gone.
// Returned wrapped with method and path, so errors.Is matches it.
var ErrAmbiguousGUID = errors.New("episode GUID matches items under more than one show")

// StatusError is returned for a non-200 answer other than a Plex-marked 404,
// after any transparent retries are exhausted: an unmarked 404, whoever wrote
// it (docs/migrating.md), and the 401 a bad token gets
// (testdata/answers/answer-held-key-no-token.json) among them. The plex.tv
// client ([TV.SharedServers]) returns one for every non-200 answer, 404
// included, and checks no marker.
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
	msg := fmt.Sprintf("plexapi: %s %s: %d", e.Method, e.Path, e.Code)
	if text := http.StatusText(e.Code); text != "" {
		msg += " " + text
	}
	if e.kind() == KindRedirect && e.Path != sharedServersRoute {
		msg += ": the server sends you on to another address, which plexapi does not follow; check the address, its path and any sign-in page in front of it"
	}
	return msg
}

// Describe is the status in one plain sentence, which [httpclient.Describe] finds.
func (e *StatusError) Describe() string { return httpclient.NewStatusError(e.Code, 0).Describe() }

var _ httpclient.Transient = (*StatusError)(nil)

// Is matches target for Code as [httpclient.StatusError.Is] does.
func (e *StatusError) Is(target error) bool {
	se := httpclient.StatusError{Code: e.Code}
	return se.Is(target)
}

// IsTransient reports [httpclient.StatusError.IsTransient] for Code. A track change's
// error is marked final around it, which httpclient.IsTransient reads.
func (e *StatusError) IsTransient() bool {
	se := httpclient.StatusError{Code: e.Code}
	return se.IsTransient()
}

// IsConfigError reports whether err holds a non-nil *StatusError with a 4xx
// code that [httpclient.IsRetryableStatus] does not retry.
func IsConfigError(err error) bool {
	se, ok := errors.AsType[*StatusError](err)
	if !ok || se == nil {
		return false
	}
	return se.Code >= 400 && se.Code < 500 && !httpclient.IsRetryableStatus(se.Code)
}

// ResponseTooLargeError is returned when a response body exceeds the
// endpoint's read cap.
type ResponseTooLargeError struct {
	Method string
	// Path is the route with no query string, as [UnknownAnswerError.Path].
	Path  string
	Limit int64
}

// Error implements the error interface.
func (e *ResponseTooLargeError) Error() string {
	return fmt.Sprintf("plexapi: %s %s: response exceeds %d-byte limit", e.Method, e.Path, e.Limit)
}

var _ httpclient.Transient = (*ResponseTooLargeError)(nil)

// IsTransient is false: a retry reads the same body under the same cap, so it
// fails the same way. Only the caller changes that, by raising a [Client]'s
// cap ([WithMaxBodyBytes], [WithMaxListBodyBytes]) and asking again;
// [TV.SharedServers] reads under the fixed [DefaultMaxBodyBytes].
func (*ResponseTooLargeError) IsTransient() bool {
	return false
}

// InputError is returned when a call refuses its caller's argument before
// sending anything: a base URL or CA pin [New] cannot use, a request path that
// is empty, absolute or resolves to the server root, a malformed rating key, an
// empty GUID, a stream selection that cannot exist, or a metadata type, bound or
// page a builder refuses. Its message
// names the rule the argument broke and renders no address, key, GUID or token:
// a refused path renders its route with the query stripped, and a refused type,
// bound or page renders its numbers. It wraps the cause a refusal delegated:
// [httpclient.ErrNoCertsInPEM] for a CA pin holding no certificate.
type InputError struct {
	err   error
	setup bool // refused by New or NewTV
}

// ErrConfig is what every refusal of [New] and [NewTV] matches: the program or its
// settings gave it something no client can be built from.
var ErrConfig = errors.New("plexapi: invalid configuration")

// Is matches [ErrConfig] when New or NewTV refused the argument.
func (e *InputError) Is(target error) bool { return e.setup && target == ErrConfig }

// refuse gives format and args to fmt.Errorf, so a %w verb names the cause
// the *InputError unwraps to.
func refuse(format string, args ...any) error {
	return &InputError{err: fmt.Errorf("plexapi: "+format, args...)}
}

// refuseSetup is refuse for New and NewTV.
func refuseSetup(format string, args ...any) error {
	return &InputError{err: fmt.Errorf("plexapi: "+format, args...), setup: true}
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
func (*InputError) IsTransient() bool {
	return false
}

// IsInputError reports whether err is (or wraps) an *InputError.
func IsInputError(err error) bool {
	_, ok := errors.AsType[*InputError](err)
	return ok
}

// ReadStop names which answer ended a listing read short of the rows it
// accounted for, so a consumer matches the fault rather than reading a number.
type ReadStop int

const (
	// StopNoTotal is an answer carrying rows under no totalSize after a count
	// this read weighed had counted some: with the count gone, nothing places
	// those rows in a listing. A one-shot page read
	// ([Client.SectionItemsPage]) reports it for an envelope carrying no
	// totalSize whether or not that answer listed a row, the count being half
	// of what it hands back. Total is the highest count an earlier answer
	// gave, 0 for a one-shot read.
	StopNoTotal ReadStop = iota + 1
	// StopBelowTotal is an answer that listed no row while a totalSize the
	// read had weighed, that answer's own or an earlier one's, advertised
	// more rows than it had delivered: rows the server itself counted never
	// arrived. A read starting at or past that count is not this stop: it ends
	// with no row, complete where its first answer named that offset.
	StopBelowTotal
	// StopRowLimit is a read asked to hold more rows than the row cap in force
	// ([WithMaxListRows]) allows: its own rows, or the count its answers
	// advertised for the rows at or past its offset, passed the cap with a
	// further request still to go out. An answer that completed the listing is
	// not weighed, having nothing left to accumulate. The answer that reached
	// the cap is yielded before the stop.
	StopRowLimit
	// StopNoProgress is a page repeating the rows the page before it
	// delivered: the server is answering every offset with the same window,
	// so the rest of the listing cannot be reached by paging. That page's
	// rows are yielded a second time before the stop and Read counts them.
	StopNoProgress
	// StopUnidentified is a read that could not tell the rows it handed over
	// apart: its offsets reached the count its answers advertised with fewer identities than that, or it
	// handed one identity over twice where no answer counted rows. Every row
	// is yielded before the stop, and Read holds them.
	StopUnidentified
	// StopWindowUnconfirmed is a read an answer of which named another offset
	// than the one asked for, or one resumed at a nonzero Page.Start whose
	// first answer named none: its rows are all yielded, and they may come from
	// another window than the one asked for. The doubt is
	// the read's, so it replaces any end that would be complete or
	// StopEndUnconfirmed; another stop's own reason is reported instead.
	StopWindowUnconfirmed
	// StopEndUnconfirmed is an answer listing no row in a read no answer of
	// which carried a totalSize, from offset 0 or an offset its first answer
	// named. A finished listing and a server that stopped answer alike, Total
	// being 0.
	StopEndUnconfirmed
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
	case StopUnidentified:
		return "StopUnidentified"
	case StopWindowUnconfirmed:
		return "StopWindowUnconfirmed"
	case StopEndUnconfirmed:
		return "StopEndUnconfirmed"
	}
	return fmt.Sprintf("ReadStop(%d)", int(s))
}

// IncompleteReadError is returned when a listing read did not deliver the rows
// it accounted for. A walk ending with no error handed over each row at or
// past page.Start its answers advertised, exactly once, while the listing held
// still (docs/walks.md); any error ends it incomplete. No end is a verdict on an item: absence stays the caller's conclusion from a
// complete walk plus a pinned server ([Client.Identity]).
type IncompleteReadError struct {
	// Method is the request method.
	Method string
	// Path is the route with no query string, as [UnknownAnswerError.Path].
	Path string
	// Stop names which answer ended the read.
	Stop ReadStop
	// Total is the highest row count the read's answers advertised.
	Total int64
	// Read is the rows the read got through before it stopped, the rows a
	// StopNoProgress page handed over twice included. A one-shot read reads
	// no page, so it reports 0.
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
			if e.Read == 0 {
				return fmt.Sprintf("plexapi: %s %s: Plex's answer carried no totalSize, so the count this read "+
					"hands back cannot be given and a 0 there would say the section holds no item: that "+
					"reports this read, never that the listing holds nothing more", e.Method, e.Path)
			}
			return fmt.Sprintf("plexapi: %s %s: Plex's answer carried no totalSize, so its rows cannot be "+
				"placed in a listing and the read stopped after %d rows: that reports this read, never "+
				"that the listing holds nothing more", e.Method, e.Path, e.Read)
		}
		return fmt.Sprintf("plexapi: %s %s: Plex's answer carried no totalSize, so neither its own rows nor "+
			"the %d rows an earlier answer counted can be placed and the read stopped after %d rows: "+
			"that reports this read, never that the listing holds nothing more",
			e.Method, e.Path, e.Total, e.Read)
	case StopBelowTotal:
		return fmt.Sprintf("plexapi: %s %s: Plex answered no row while an answer of this read advertised %d, "+
			"so the read stopped after %d rows instead of reading the listing out: that reports this read, "+
			"never that the rows it did not reach are gone", e.Method, e.Path, e.Total, e.Read)
	case StopRowLimit:
		// A read whose own rows passed the cap held them; one a count alone
		// passed never received them, so the two cannot share a verb.
		carried := "advertised"
		if e.Read > e.Limit {
			carried = "held"
		}
		return fmt.Sprintf("plexapi: %s %s: Plex's answers %s more rows than the %d-row read cap "+
			"(WithMaxListRows), so the read stopped after %d rows: raise the cap for a library larger "+
			"than it, which every paged listing read is held to",
			e.Method, e.Path, carried, e.Limit, e.Read)
	case StopNoProgress:
		return fmt.Sprintf("plexapi: %s %s: Plex answered the next page with the rows of the page before "+
			"it, so paging cannot reach the rest of this listing and the read stopped after %d rows: "+
			"that reports this read, never that the rows it did not reach are gone", e.Method, e.Path, e.Read)
	case StopUnidentified:
		if e.Total == 0 {
			return fmt.Sprintf("plexapi: %s %s: Plex handed one of this read's %d rows over twice, so the read "+
				"cannot say every row of the listing came over: that reports this read, never that a row "+
				"is gone", e.Method, e.Path, e.Read)
		}
		return fmt.Sprintf("plexapi: %s %s: Plex's pages reached the %d rows they advertised with %d rows "+
			"handed over, one of them sent twice, so the read cannot say every advertised row came over: "+
			"that reports this read, never that a row is gone", e.Method, e.Path, e.Total, e.Read)
	case StopEndUnconfirmed:
		if e.Read == 0 {
			// Read 0 is the first answer: a later rowless one needs rows before it.
			return fmt.Sprintf("plexapi: %s %s: Plex answered no row and no totalSize came with it, so "+
				"nothing measured whether that listing holds nothing: that reports this read, never "+
				"that the listing is empty",
				e.Method, e.Path)
		}
		return fmt.Sprintf("plexapi: %s %s: Plex answered no row where this read had already handed rows over, "+
			"and no count this read weighed placed those rows in a listing, so the read stopped after %d "+
			"rows: that reports this read, never that the rows it did not reach are gone",
			e.Method, e.Path, e.Read)
	case StopWindowUnconfirmed:
		if e.Read == 0 {
			// Read 0 leaves no row to place, so the fact is that nothing came over.
			return fmt.Sprintf("plexapi: %s %s: Plex did not name the offset this read asked for "+
				"and listed no row, so no row came over and no answer agreed which window the "+
				"read was given: that reports this read, never that the listing holds nothing more",
				e.Method, e.Path)
		}
		return fmt.Sprintf("plexapi: %s %s: Plex did not name the offset this read asked for, so "+
			"the %d rows this read handed over cannot be placed in the window asked for: that "+
			"reports this read, never that the listing holds nothing more", e.Method, e.Path, e.Read)
	}
	return fmt.Sprintf("plexapi: %s %s: the read stopped after %d rows of %d",
		e.Method, e.Path, e.Read, e.Total)
}

// IsIncompleteRead reports whether err is (or wraps) an *IncompleteReadError,
// whichever stop it names.
func IsIncompleteRead(err error) bool {
	_, ok := errors.AsType[*IncompleteReadError](err)
	return ok
}
