package plexapi

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/cplieger/go/core/masked"
	"github.com/cplieger/go/httpclient/v2"
)

// Every 404 flavour the library distinguishes, each driven by a recorded
// answer from testdata/answers. The recordings show four different causes
// behind one byte-identical PMS 404, and a credential fault behind a 401, so
// no flavour reports absence.

func TestByKey404IsUnknownAnswer(t *testing.T) {
	srv := answerServer(t, "answer-item-missing")
	_, err := newTestClient(t, srv).Metadata(t.Context(), "99999999")
	if !IsUnknownAnswer(err) {
		t.Fatalf("err = %v, want *UnknownAnswerError", err)
	}
	ua, _ := errors.AsType[*UnknownAnswerError](err)
	if ua.Code != http.StatusNotFound {
		t.Errorf("Code = %d, want 404", ua.Code)
	}
	if !httpclient.IsTransient(err) {
		t.Error("a 404 is transient: a remounted section, a finished scan or a corrected base URL changes the answer")
	}
	if !strings.Contains(err.Error(), "GET /library/metadata/99999999") {
		t.Errorf("message %q does not name the call", err)
	}
	if !strings.Contains(err.Error(), "this server does not hold the item, section or media part the request named") {
		t.Errorf("message %q does not say what the answer means", err)
	}
	if !strings.Contains(err.Error(), "another Plex server") {
		t.Errorf("message %q does not warn that a wrong base URL answers the same way", err)
	}
	if strings.Contains(err.Error(), "token") {
		t.Errorf("message %q blames a credential, which answers 401 on a key this server holds", err)
	}
}

// TestKeyless200IsNotTransient pins the other arm of the unknown answer: Plex
// answered 200 and the answer held no asked key, either because its envelope
// listed none or because it carried no envelope at all, so re-asking the same
// origin decodes the same answer. The false is not absence: another server
// answers this way.
func TestKeyless200IsNotTransient(t *testing.T) {
	bodies := []struct {
		name string
		body string
		says string
	}{
		{name: "empty body", body: "", says: "no MediaContainer envelope"},
		{name: "empty object", body: "{}", says: "no MediaContainer envelope"},
		{name: "no rows", body: `{"MediaContainer":{"Metadata":[]}}`, says: "without the rating key"},
		{name: "another key", body: `{"MediaContainer":{"Metadata":[{"ratingKey":"43"}]}}`, says: "without the rating key"},
	}
	for _, tt := range bodies {
		t.Run(tt.name, func(t *testing.T) {
			c := newTestClient(t, keylessAnswerServer(tt.body)(t))
			_, err := c.Metadata(t.Context(), "99999999")
			if !IsUnknownAnswer(err) {
				t.Fatalf("err = %v, want *UnknownAnswerError", err)
			}
			ua, _ := errors.AsType[*UnknownAnswerError](err)
			if ua.Code != http.StatusOK {
				t.Errorf("Code = %d, want 200", ua.Code)
			}
			if httpclient.IsTransient(err) {
				t.Error("a complete answer without the key decodes the same rows on a retry")
			}
			if !strings.Contains(err.Error(), tt.says) {
				t.Errorf("message %q does not say which answer it got", err)
			}
			if !strings.Contains(err.Error(), "wrong base URL") {
				t.Errorf("message %q does not say a wrong base URL answers the same way", err)
			}
		})
	}
}

// TestKeyedReadIntoCallerType pins the by-key read a consumer with its own row
// type gets: FetchMetadataByKey builds the single-item path itself, so the
// keyed-answer check and the by-key 404 class hold for the caller's type
// exactly as they do for Item.
func TestKeyedReadIntoCallerType(t *testing.T) {
	t.Run("recorded answer holding the key", func(t *testing.T) {
		got, err := newTestClient(t, answerServer(t, "answer-item-present")).
			FetchMetadataByKey[consumerItem](t.Context(), "677391")
		if err != nil {
			t.Fatal(err)
		}
		if got.RatingKey != "677391" {
			t.Errorf("RatingKey = %q, want the recording's 677391", got.RatingKey)
		}
	})
	t.Run("recorded missing key", func(t *testing.T) {
		_, err := newTestClient(t, answerServer(t, "answer-item-missing")).
			FetchMetadataByKey[consumerItem](t.Context(), "99999999")
		if !IsUnknownAnswer(err) {
			t.Fatalf("err = %v, want *UnknownAnswerError", err)
		}
		ua, _ := errors.AsType[*UnknownAnswerError](err)
		if ua.Code != http.StatusNotFound {
			t.Errorf("Code = %d, want 404", ua.Code)
		}
		if !httpclient.IsTransient(err) {
			t.Error("a by-key 404 is transient whatever row type decoded the answer")
		}
		if errors.Is(err, ErrRouteNotServed) {
			t.Error("a by-key 404 reported as an unserved route invites a consumer to read it as absence")
		}
	})
	t.Run("answer carrying another key", func(t *testing.T) {
		c := newTestClient(t, keylessAnswerServer(`{"MediaContainer":{"Metadata":[{"ratingKey":"43"}]}}`)(t))
		_, err := c.FetchMetadataByKey[consumerItem](t.Context(), "99999999")
		if !IsUnknownAnswer(err) {
			t.Fatalf("err = %v, want *UnknownAnswerError", err)
		}
		ua, _ := errors.AsType[*UnknownAnswerError](err)
		if ua.Code != http.StatusOK {
			t.Errorf("Code = %d, want 200", ua.Code)
		}
		if httpclient.IsTransient(err) {
			t.Error("a complete answer without the key decodes the same rows on a retry")
		}
	})
	t.Run("asked row read past another", func(t *testing.T) {
		srv, _ := fixtureServer(t, map[string]string{"/library/metadata/7": `{"MediaContainer":{"Metadata":[
			{"ratingKey":"43","index":"3"},{"ratingKey":"7","index":"5"}]}}`})
		got, err := newTestClient(t, srv).FetchMetadataByKey[consumerItem](t.Context(), "7")
		if err != nil {
			t.Fatal(err)
		}
		if got.RatingKey != "7" || got.Index != 5 {
			t.Errorf("row = %+v, want the row carrying key 7", *got)
		}
	})
	t.Run("malformed key sends nothing", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			t.Errorf("a malformed key reached the server: %s %s", r.Method, r.RequestURI)
		}))
		t.Cleanup(srv.Close)
		_, err := newTestClient(t, srv).FetchMetadataByKey[consumerItem](t.Context(), "007")
		if err == nil || !strings.Contains(err.Error(), "invalid rating key") {
			t.Errorf("err = %v, want an invalid-rating-key rejection", err)
		}
	})
}

// TestHandBuiltPathReturnsNoRowsWithItsError pins that the escape hatch's 404
// reaches no caller as rows. Its class is pinned by
// TestUnclassifiedDescriptor404IsUnknownAnswer.
func TestHandBuiltPathReturnsNoRowsWithItsError(t *testing.T) {
	rows, err := newTestClient(t, answerServer(t, "answer-item-missing")).
		FetchMetadata[consumerItem](t.Context(), RawPath("/library/metadata/99999999"))
	if err == nil {
		t.Fatalf("rows = %+v, nil error: a caller reads that as an answer", rows)
	}
	if rows != nil {
		t.Errorf("rows = %+v with an error, want none", rows)
	}
}

// TestUnknownAnswerNamesEverySubject pins the message against every call whose
// path names an object: a section listing's key names a section and a stream
// write names a media part, so an operator whose section key is wrong must not
// read a sentence about an item.
func TestUnknownAnswerNamesEverySubject(t *testing.T) {
	srv := answerServer(t, "answer-item-missing")
	_, err := newTestClient(t, srv).SectionItems(t.Context(), "99999999")
	if !IsUnknownAnswer(err) {
		t.Fatalf("err = %v, want *UnknownAnswerError", err)
	}
	if !strings.Contains(err.Error(), "GET /library/sections/99999999/all") {
		t.Errorf("message %q does not name the call", err)
	}
	if !strings.Contains(err.Error(), "item, section or media part") {
		t.Errorf("message %q does not name every subject a 404 can address", err)
	}
}

func TestRoute404IsRouteNotServed(t *testing.T) {
	srv := answerServer(t, "answer-route-missing")
	var out map[string]any
	err := newTestClient(t, srv).Get(t.Context(), "/this/route/does/not/exist", &out)
	if !errors.Is(err, ErrRouteNotServed) {
		t.Fatalf("err = %v, want ErrRouteNotServed", err)
	}
	if !strings.Contains(err.Error(), "GET /this/route/does/not/exist") {
		t.Errorf("message %q does not name the call", err)
	}
	if httpclient.IsTransient(err) {
		t.Error("an unserved route is not transient")
	}
	if IsConfigError(err) {
		t.Error("a Plex answer is not a configuration fault")
	}
	if IsUnknownAnswer(err) {
		t.Error("a route 404 says nothing about any item, so it is not an unknown answer")
	}
}

func TestMarkerless404IsConfigFault(t *testing.T) {
	srv := answerServer(t, "answer-wrong-base")
	c := newTestClient(t, srv)
	calls := []struct {
		name string
		call func() error
	}{
		{name: "by-key read", call: func() error { _, err := c.Metadata(t.Context(), "99999999"); return err }},
		{name: "route read", call: func() error { var o map[string]any; return c.Get(t.Context(), "/identity", &o) }},
	}
	for _, tc := range calls {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.call()
			se, ok := errors.AsType[*StatusError](err)
			if !ok || se.Code != http.StatusNotFound {
				t.Fatalf("err = %v, want *StatusError with code 404", err)
			}
			if !IsConfigError(err) {
				t.Error("a 404 carrying no X-Plex-Protocol header is a configuration fault")
			}
			if se.IsTransient() {
				t.Error("a wrong base URL does not fix itself")
			}
			if IsUnknownAnswer(err) {
				t.Error("an answer from something other than Plex is not an unknown Plex answer")
			}
		})
	}
}

// TestRefreshPUT404IsUnknownAnswer pins that a refresh PUT's 404 shows
// nothing about the item: PMS answers a refresh of a missing key exactly as
// it answers an unserved route.
func TestRefreshPUT404IsUnknownAnswer(t *testing.T) {
	srv := answerServer(t, "answer-refresh-missing")
	err := newTestClient(t, srv).RefreshMetadata(t.Context(), "99999999")
	if !IsUnknownAnswer(err) {
		t.Fatalf("err = %v, want *UnknownAnswerError", err)
	}
	ua, _ := errors.AsType[*UnknownAnswerError](err)
	if ua.Code != http.StatusNotFound {
		t.Errorf("Code = %d, want 404", ua.Code)
	}
}

// TestProxied404KeepsItsKind reads the marker from the proxied capture, whose
// name HTTP/2 delivered lowercased.
func TestProxied404KeepsItsKind(t *testing.T) {
	srv := answerServer(t, "answer-proxy-route-missing")
	c := newTestClient(t, srv)
	var out map[string]any
	if err := c.Get(t.Context(), "/this/route/does/not/exist", &out); !errors.Is(err, ErrRouteNotServed) {
		t.Errorf("Get through the proxy = %v, want ErrRouteNotServed", err)
	}
	if _, err := c.Metadata(t.Context(), "99999999"); !IsUnknownAnswer(err) {
		t.Errorf("Metadata through the proxy = %v, want *UnknownAnswerError", err)
	}

	// The capture holds the marker under the name HTTP/2 delivered, which the
	// test server writes to the wire verbatim; net/http canonicalises it on
	// read, which is what makes the classification above case-insensitive.
	t.Run("marker name as HTTP/2 delivered it", func(t *testing.T) {
		answer := loadAnswer(t, "answer-proxy-route-missing")
		if !slices.Contains(slices.Collect(maps.Keys(answer.Header)), "x-plex-protocol") {
			t.Errorf("headers = %v, want the lowercased marker the proxy capture recorded", answer.Header)
		}
	})
}

// TestProxyAddedMarker404ClassifiesByCall pins the rule's one fail-open
// direction against its capture: an intermediary can put the marker on an
// answer no Plex server wrote, which takes the configuration fault to the
// Plex branch. The cost is diagnostic, so the route call reads as an unserved
// route and the by-key read as an unknown answer; neither reads as absence,
// and no check can recover the injection because nothing in the answer
// exposes it.
func TestProxyAddedMarker404ClassifiesByCall(t *testing.T) {
	c := newTestClient(t, answerServer(t, "answer-proxy-added-marker"))

	var out map[string]any
	err := c.Get(t.Context(), "/this/route/does/not/exist", &out)
	if !errors.Is(err, ErrRouteNotServed) {
		t.Errorf("route read = %v, want ErrRouteNotServed", err)
	}
	if IsConfigError(err) {
		t.Error("the injected marker hides the configuration fault, which is the cost the capture records")
	}

	_, err = c.Metadata(t.Context(), "99999999")
	if !IsUnknownAnswer(err) {
		t.Fatalf("by-key read = %v, want *UnknownAnswerError", err)
	}
	ua, _ := errors.AsType[*UnknownAnswerError](err)
	if ua.Code != http.StatusNotFound {
		t.Errorf("Code = %d, want 404", ua.Code)
	}
	if !httpclient.IsTransient(err) {
		t.Error("an unknown answer is transient, so the caller retries instead of acting on it")
	}
}

// TestCredentialFaultIsNot404 pins the order Plex answers questions in: a key
// this server does not hold answers 404 whatever token is sent, including none,
// and a key it holds answers 401 without a usable one. So a by-key 404 carries
// no credential meaning and no message may claim it does, and a route call's
// credential fault does not arrive as ErrRouteNotServed.
func TestCredentialFaultIsNot404(t *testing.T) {
	t.Run("missing key with no token", func(t *testing.T) {
		srv := answerServer(t, "answer-no-token")
		if _, err := newTestClient(t, srv).Metadata(t.Context(), "99999999"); !IsUnknownAnswer(err) {
			t.Errorf("err = %v, want *UnknownAnswerError", err)
		}
	})
	t.Run("missing key with a wrong token", func(t *testing.T) {
		srv := answerServer(t, "answer-missing-key-bad-token")
		if _, err := newTestClient(t, srv).Metadata(t.Context(), "99999999"); !IsUnknownAnswer(err) {
			t.Errorf("err = %v, want *UnknownAnswerError", err)
		}
	})
	t.Run("held key with no token", func(t *testing.T) {
		srv := answerServer(t, "answer-held-key-no-token")
		_, err := newTestClient(t, srv).Metadata(t.Context(), "677391")
		se, ok := errors.AsType[*StatusError](err)
		if !ok || se.Code != http.StatusUnauthorized {
			t.Fatalf("err = %v, want *StatusError with code 401", err)
		}
		if !IsConfigError(err) {
			t.Error("a credential fault will not fix itself, so it is a configuration fault")
		}
		if IsUnknownAnswer(err) {
			t.Error("a 401 says nothing about the item and must not read as an unknown answer")
		}
	})
	t.Run("route call with no token", func(t *testing.T) {
		srv := answerServer(t, "answer-route-no-token")
		var out map[string]any
		err := newTestClient(t, srv).Get(t.Context(), "/status/sessions", &out)
		if !IsConfigError(err) {
			t.Fatalf("err = %v, want a configuration fault", err)
		}
		if errors.Is(err, ErrRouteNotServed) {
			t.Error("degrading on an unserved route must not swallow a credential fault")
		}
	})
}

// TestStreamWrite404IsUnknownAnswer pins the class of a write whose path names
// an object, against its recording: a stream write against a part this server
// does not hold is an unknown answer, so a caller degrading on an unserved
// route never swallows the failed write, and nothing says the part is gone.
func TestStreamWrite404IsUnknownAnswer(t *testing.T) {
	writes := []struct {
		name string
		call func(*Client) error
	}{
		{name: "SetAudioStream", call: func(c *Client) error {
			return c.SetAudioStream(t.Context(), StreamSelection{PartID: 99999999, StreamID: 1})
		}},
		{name: "SetSubtitleStream", call: func(c *Client) error {
			return c.SetSubtitleStream(t.Context(), StreamSelection{PartID: 99999999, StreamID: 1})
		}},
		{name: "DisableSubtitles", call: func(c *Client) error {
			return c.DisableSubtitles(t.Context(), 99999999)
		}},
	}
	for _, tc := range writes {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.call(newTestClient(t, answerServer(t, "answer-stream-write-missing")))
			if !IsUnknownAnswer(err) {
				t.Fatalf("err = %v, want *UnknownAnswerError", err)
			}
			ua, _ := errors.AsType[*UnknownAnswerError](err)
			if ua.Code != http.StatusNotFound {
				t.Errorf("Code = %d, want 404", ua.Code)
			}
			if errors.Is(err, ErrRouteNotServed) {
				t.Error("a failed write reported as an unserved route is degraded away by an exporter's arm")
			}
			if !strings.Contains(err.Error(), "PUT /library/parts/99999999") {
				t.Errorf("message %q does not name the call", err)
			}
			if !strings.Contains(err.Error(), "media part") {
				t.Errorf("message %q does not name what the path named", err)
			}
		})
	}
}

// TestWrite404IsNotTransient pins the method half of the transience verdict.
// IsTransient is what a generic retry wrapper reads, so a write whose outcome
// is unknown and whose effect may already have landed must not report "worth
// another attempt"; only a read's 404 does, and re-reading the key or part is
// what a caller does with that budget.
func TestWrite404IsNotTransient(t *testing.T) {
	writes := []struct {
		name   string
		answer string
		call   func(*Client) error
	}{
		{name: "RefreshMetadata", answer: "answer-refresh-missing", call: func(c *Client) error {
			return c.RefreshMetadata(t.Context(), "99999999")
		}},
		{name: "SetAudioStream", answer: "answer-stream-write-missing", call: func(c *Client) error {
			return c.SetAudioStream(t.Context(), StreamSelection{PartID: 99999999, StreamID: 1})
		}},
		{name: "SetSubtitleStream", answer: "answer-stream-write-missing", call: func(c *Client) error {
			return c.SetSubtitleStream(t.Context(), StreamSelection{PartID: 99999999, StreamID: 1})
		}},
		{name: "DisableSubtitles", answer: "answer-stream-write-missing", call: func(c *Client) error {
			return c.DisableSubtitles(t.Context(), 99999999)
		}},
	}
	for _, tc := range writes {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.call(newTestClient(t, answerServer(t, tc.answer)))
			if !IsUnknownAnswer(err) {
				t.Fatalf("err = %v, want *UnknownAnswerError", err)
			}
			if httpclient.IsTransient(err) {
				t.Error("a write's 404 reported transient tells a retry wrapper to re-send a mutation whose effect may already have landed")
			}
		})
	}

	t.Run("a read's 404 stays transient", func(t *testing.T) {
		_, err := newTestClient(t, answerServer(t, "answer-item-missing")).Metadata(t.Context(), "99999999")
		if !httpclient.IsTransient(err) {
			t.Error("a read's 404 can change: a remounted section, a finished scan or a corrected base URL answers differently")
		}
	})
}

// TestTransienceKeysOnTheMethodKind pins what the transient verdict keys on: a
// read's 404 is worth re-asking and a write's is not, decided by whether the
// method is one RFC 9110 calls safe rather than by the methods the client
// happens to send, so a read added later is not classed as a write.
func TestTransienceKeysOnTheMethodKind(t *testing.T) {
	methods := []struct {
		name   string
		method string
		want   bool
	}{
		{name: "GET", method: http.MethodGet, want: true},
		{name: "HEAD", method: http.MethodHead, want: true},
		{name: "OPTIONS", method: http.MethodOptions, want: true},
		{name: "PUT", method: http.MethodPut, want: false},
		{name: "POST", method: http.MethodPost, want: false},
		{name: "DELETE", method: http.MethodDelete, want: false},
		{name: "unset", method: "", want: false},
	}
	for _, tc := range methods {
		t.Run(tc.name, func(t *testing.T) {
			e := &UnknownAnswerError{Method: tc.method, Path: "/library/metadata/7", Code: http.StatusNotFound}
			if got := e.IsTransient(); got != tc.want {
				t.Errorf("IsTransient() = %v, want %v", got, tc.want)
			}
		})
	}
	t.Run("a 200 is never transient", func(t *testing.T) {
		e := &UnknownAnswerError{Method: http.MethodGet, Path: "/library/metadata/7", Code: http.StatusOK}
		if e.IsTransient() {
			t.Error("Plex answered completely, so the identical request decodes the identical rows")
		}
	})
}

// TestGUIDSearch404IsARouteAnswer pins which class a consumer sees when the
// GUID search gets a 404: the search filters a listing and names no object, so
// Plex answering 404 says the route is not served, and the class is
// ErrRouteNotServed. Both entry points answer a non-nil error and no rows, so
// the library never reports "no match" for it; a consumer that degrades
// quietly on that class turns a failed search into one, which is why
// docs/migrating.md tells it to report this error instead.
func TestGUIDSearch404IsARouteAnswer(t *testing.T) {
	t.Run("ItemsByGUID", func(t *testing.T) {
		got, err := newTestClient(t, answerServer(t, "answer-route-missing")).
			ItemsByGUID(t.Context(), "plex://episode/abc")
		if !errors.Is(err, ErrRouteNotServed) {
			t.Fatalf("err = %v (%T), want ErrRouteNotServed", err, err)
		}
		if len(got) != 0 {
			t.Errorf("ItemsByGUID = %+v with an error, want no rows", got)
		}
	})
	t.Run("ShowForEpisodeGUID", func(t *testing.T) {
		got, err := newTestClient(t, answerServer(t, "answer-route-missing")).
			ShowForEpisodeGUID(t.Context(), "plex://episode/abc")
		if !errors.Is(err, ErrRouteNotServed) {
			t.Fatalf("err = %v (%T), want ErrRouteNotServed", err, err)
		}
		if got != "" {
			t.Errorf("ShowForEpisodeGUID = %q with an error, want no show", got)
		}
	})
}

// TestPlexPassEndpointsDegrade pins the contract an exporter degrades on: a
// Plex-Pass-gated or unimplemented endpoint answers ErrRouteNotServed, the
// class a degradation arm matches. A call whose path names an object, and an
// unclassified one, answer *UnknownAnswerError instead
// (TestUnclassifiedDescriptor404IsUnknownAnswer), so the arm swallows only a
// path [Client.Get] or a route builder stamped as a route.
func TestPlexPassEndpointsDegrade(t *testing.T) {
	srv := answerServer(t, "answer-route-missing")
	c := newTestClient(t, srv)
	calls := []struct {
		name string
		call func() error
	}{
		{name: "StatisticsResources", call: func() error { _, err := c.StatisticsResources(t.Context(), 6); return err }},
		{name: "StatisticsBandwidth", call: func() error { _, err := c.StatisticsBandwidth(t.Context(), 6); return err }},
		{name: "UpdateStatus", call: func() error { _, err := c.UpdateStatus(t.Context()); return err }},
		{name: "Get prefs", call: func() error { var o map[string]any; return c.Get(t.Context(), "/:/prefs", &o) }},
	}
	for _, tc := range calls {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.call(); !errors.Is(err, ErrRouteNotServed) {
				t.Errorf("err = %v, want ErrRouteNotServed", err)
			}
		})
	}
}

// TestByKeyPathThroughGetIsRouteNotServed pins the one route from a by-key 404
// to a degradation arm that the library discloses: [Client.Get] and
// [Client.GetInto] stamp every path handed to them as a route, so a hand-built
// single-item path answers ErrRouteNotServed and a degrading caller swallows
// it. Reading the same answer by key gives *UnknownAnswerError
// (TestByKey404IsUnknownAnswer).
func TestByKeyPathThroughGetIsRouteNotServed(t *testing.T) {
	srv := answerServer(t, "answer-item-missing")
	calls := []struct {
		name string
		call func(*Client) error
	}{
		{name: "Get", call: func(c *Client) error {
			var out map[string]any
			return c.Get(t.Context(), "/library/metadata/99999999", &out)
		}},
		{name: "GetInto", call: func(c *Client) error {
			var out MC[map[string]any]
			return c.GetInto(t.Context(), "/library/metadata/99999999", &out)
		}},
	}
	for _, tc := range calls {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.call(newTestClient(t, srv))
			if !errors.Is(err, ErrRouteNotServed) {
				t.Fatalf("err = %v, want ErrRouteNotServed", err)
			}
			if IsUnknownAnswer(err) {
				t.Errorf("%s classifies by the call it sends, not by the shape of the path", tc.name)
			}
		})
	}
}

// TestIdentityCall404IsFatalShaped pins the startup check that reads a 404 on
// the server-identity call as "reached a server that is not Plex's API".
// Client.Identity reads / (server.go), a route call, so ErrRouteNotServed is
// the class that check matches.
func TestIdentityCall404IsFatalShaped(t *testing.T) {
	srv := answerServer(t, "answer-route-missing")
	_, err := newTestClient(t, srv).Identity(t.Context())
	if !errors.Is(err, ErrRouteNotServed) {
		t.Fatalf("err = %v, want ErrRouteNotServed", err)
	}
	if IsUnknownAnswer(err) {
		t.Error("the identity call addresses no item, so its 404 is not an unknown answer")
	}
}

// TestIdentityRoute200Decodes drives the recorded GET /identity answer and
// pins that a route call's real Plex 200 decodes with no error, so only a 404
// makes the check above fatal. [Client.Identity] reads / (server.go), which no
// recording covers, so this reads the path the capture holds.
func TestIdentityRoute200Decodes(t *testing.T) {
	srv := answerServer(t, "answer-identity")
	var got MC[ServerIdentity]
	if err := newTestClient(t, srv).Get(t.Context(), "/identity", &got); err != nil {
		t.Fatalf("Get /identity against the recorded answer: %v", err)
	}
	if got.MediaContainer.MachineIdentifier != "machine-id-0" {
		t.Errorf("MachineIdentifier = %q, want the recording's machine-id-0", got.MediaContainer.MachineIdentifier)
	}
	if got.MediaContainer.Version != "1.43.7.11114-4b588ea35" {
		t.Errorf("Version = %q, want the recording's 1.43.7.11114-4b588ea35", got.MediaContainer.Version)
	}
}

// TestMalformedKeySendsNothing pins that a non-canonical key is refused with
// an error before any request, never read as absence.
func TestMalformedKeySendsNothing(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("a malformed key reached the server: %s %s", r.Method, r.RequestURI)
	}))
	defer srv.Close()
	c := newTestClient(t, srv)
	for _, key := range []RatingKey{"0", "007", "-7", "abc"} {
		t.Run(string(key), func(t *testing.T) {
			calls := []struct {
				name string
				call func() error
			}{
				{name: "Metadata", call: func() error { _, err := c.Metadata(t.Context(), key); return err }},
				{name: "Children", call: func() error { _, err := c.Children(t.Context(), key); return err }},
				{name: "AllLeaves", call: func() error { _, err := c.AllLeaves(t.Context(), key); return err }},
				{name: "RefreshMetadata", call: func() error { return c.RefreshMetadata(t.Context(), key) }},
				{name: "SectionItems", call: func() error { _, err := c.SectionItems(t.Context(), key); return err }},
			}
			for _, tc := range calls {
				t.Run(tc.name, func(t *testing.T) {
					err := tc.call()
					if err == nil || !strings.Contains(err.Error(), "invalid rating key") {
						t.Errorf("err = %v, want an invalid-rating-key rejection", err)
					}
				})
			}
		})
	}
}

// builder404Row drives one exported path builder through the generic fetchers
// a consumer uses with its own decode type. TestEveryBuilder404Class reads the
// rows for the 404 class each path carries, and
// TestNoExportedBuilderAddressesOneItem for what each path addresses.
type builder404Row struct {
	name string
	call func(t *testing.T, c *Client) error
	// kind decides the 404's class and whether the message names a subject:
	// only an object-naming path knows what it addressed.
	kind callKind
	// answer overrides the recording kind would choose; the two 404 captures
	// are byte-identical and differ only in provenance.
	answer string
}

func builder404Rows() []builder404Row {
	return []builder404Row{
		{name: "RawPath", kind: callUnclassified, answer: "answer-route-missing", call: func(t *testing.T, c *Client) error {
			_, err := c.FetchMetadata[consumerItem](t.Context(), RawPath("/this/route/does/not/exist"))
			return err
		}},
		{name: "RawListPath", kind: callUnclassified, answer: "answer-route-missing", call: func(t *testing.T, c *Client) error {
			_, err := c.FetchMetadataList[consumerItem](t.Context(), RawListPath("/this/route/does/not/exist"))
			return err
		}},
		{name: "SessionsPath", kind: callRoute, call: func(t *testing.T, c *Client) error {
			_, err := c.FetchMetadata[consumerItem](t.Context(), SessionsPath())
			return err
		}},
		{name: "SectionsPath", kind: callRoute, call: func(t *testing.T, c *Client) error {
			_, err := c.FetchDirectory[consumerSection](t.Context(), SectionsPath())
			return err
		}},
		{name: "HistoryPath", kind: callRoute, call: func(t *testing.T, c *Client) error {
			_, err := c.FetchMetadata[consumerItem](t.Context(), HistoryPath(1700000000))
			return err
		}},
		{name: "HistoryPagePath", kind: callRoute, call: func(t *testing.T, c *Client) error {
			p, err := HistoryPagePath(1700000000, Page{Size: 100})
			if err != nil {
				t.Fatal(err)
			}
			_, err = c.FetchMetadata[consumerItem](t.Context(), p)
			return err
		}},
		{name: "ChildrenPath", kind: callByObject, call: func(t *testing.T, c *Client) error {
			p, err := ChildrenPath("99999999")
			if err != nil {
				t.Fatal(err)
			}
			_, err = c.FetchDirectory[consumerSection](t.Context(), p)
			return err
		}},
		{name: "AllLeavesPath", kind: callByObject, call: func(t *testing.T, c *Client) error {
			p, err := AllLeavesPath("99999999")
			if err != nil {
				t.Fatal(err)
			}
			_, err = c.FetchMetadata[consumerItem](t.Context(), p)
			return err
		}},
		{name: "SectionItemsPath", kind: callByObject, call: func(t *testing.T, c *Client) error {
			p, err := SectionItemsPath("99999999")
			if err != nil {
				t.Fatal(err)
			}
			_, err = c.FetchMetadataList[consumerItem](t.Context(), p)
			return err
		}},
		{name: "SectionItemsPagePath", kind: callByObject, call: func(t *testing.T, c *Client) error {
			p, err := SectionItemsPagePath("99999999", MetadataTypeEpisode, Page{Size: 100})
			if err != nil {
				t.Fatal(err)
			}
			_, err = c.FetchMetadataList[consumerItem](t.Context(), p)
			return err
		}},
		{name: "RecentlyAddedPath", kind: callByObject, call: func(t *testing.T, c *Client) error {
			p, err := RecentlyAddedPath("99999999", MetadataTypeEpisode, 1700000000)
			if err != nil {
				t.Fatal(err)
			}
			_, err = c.FetchMetadataList[consumerItem](t.Context(), p)
			return err
		}},
		{name: "UpdatedSincePath", kind: callByObject, call: func(t *testing.T, c *Client) error {
			p, err := UpdatedSincePath("99999999", MetadataTypeEpisode, 1700000000)
			if err != nil {
				t.Fatal(err)
			}
			_, err = c.FetchMetadataList[consumerItem](t.Context(), p)
			return err
		}},
	}
}

// TestEveryBuilder404Class pins the 404 class of every exported path builder:
// the class follows the builder behind the path, never the fetcher or the
// method that sent it, and so does whether the message names a subject. The
// census subtest fails when paths.go grows a builder with no row, so a builder
// that stamps no call kind is caught: it falls to the unclassified arm, where a
// row claiming a route goes red on the class and a row claiming an
// object-naming path goes red on the missing subject.
func TestEveryBuilder404Class(t *testing.T) {
	rows := builder404Rows()

	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			answer := row.answer
			if answer == "" {
				answer = "answer-route-missing"
				if row.kind != callRoute {
					answer = "answer-item-missing"
				}
			}
			err := row.call(t, newTestClient(t, answerServer(t, answer)))
			if row.kind != callRoute {
				if !IsUnknownAnswer(err) {
					t.Fatalf("err = %v, want *UnknownAnswerError", err)
				}
				if errors.Is(err, ErrRouteNotServed) {
					t.Error("a 404 reported as an unserved route is degraded away, which invites a consumer to read it as absence")
				}
				named := strings.Contains(err.Error(), "the item, section or media part the request named")
				if want := row.kind == callByObject; named != want {
					t.Errorf("message %q names a subject = %v, want %v: an unclassified call cannot name what it asked for", err, named, want)
				}
				return
			}
			if !errors.Is(err, ErrRouteNotServed) {
				t.Fatalf("err = %v, want ErrRouteNotServed", err)
			}
			if IsUnknownAnswer(err) {
				t.Error("a path naming no object says nothing about any item")
			}
		})
	}

	t.Run("every exported builder has a row", func(t *testing.T) {
		covered := make(map[string]bool, len(rows))
		for _, row := range rows {
			covered[row.name] = true
		}
		for _, name := range exportedPathBuilders(t) {
			if !covered[name] {
				t.Errorf("%s produces a path descriptor whose 404 class no row pins", name)
			}
		}
	})
}

// TestNoExportedBuilderAddressesOneItem pins why a keyless answer cannot reach
// a caller as zero rows: every exported builder addresses a listing or a route,
// so a fetched row set is never one item's answer, and a by-key read counts
// only when it holds the asked key, which [Client.Metadata] and
// [Client.FetchMetadataByKey] check and no fetcher decoding straight into the
// caller's rows can. The screen catches a path ending in an object id; one
// without an id segment (an image URL keyed by a query) passes it, where only
// TestEveryBuilder404Class's census forces a 404 class.
func TestNoExportedBuilderAddressesOneItem(t *testing.T) {
	oneItem := regexp.MustCompile(`/[0-9]+$`)
	item, err := metadataPath("99999999")
	if err != nil {
		t.Fatal(err)
	}
	if !oneItem.MatchString(item.String()) {
		t.Fatalf("the single-item path is %q, which the screen below no longer recognises", item)
	}

	for _, row := range builder404Rows() {
		t.Run(row.name, func(t *testing.T) {
			srv, asked := recordingAnswerServer(t, "answer-item-missing")
			_ = row.call(t, newTestClient(t, srv))
			paths := asked()
			if len(paths) == 0 {
				t.Fatalf("%s sent no request, so what it addresses is unpinned", row.name)
			}
			for _, path := range paths {
				if oneItem.MatchString(path) {
					t.Errorf("%s addressed %q, one item: a fetcher decoding straight into the caller's rows reads a keyless answer there as zero rows", row.name, path)
				}
			}
		})
	}
}

// recordingAnswerServer replays one recorded answer like answerServer and
// reports every path it was asked for, so a census can assert what a builder
// addressed rather than what the test meant it to address.
func recordingAnswerServer(t *testing.T, name string) (*httptest.Server, func() []string) {
	t.Helper()
	a := loadAnswer(t, name)
	var mu sync.Mutex
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.URL.Path)
		mu.Unlock()
		writeAnswer(w, a)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(asked)
	}
}

// exportedPathBuilders reads every non-test file in the package for an
// exported function returning a Path or a ListPath, so the table above is
// checked against the builders that exist rather than against a list typed
// into the test or the contents of one file.
func exportedPathBuilders(t *testing.T) []string {
	t.Helper()
	sources, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, source := range sources {
		if strings.HasSuffix(source, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), source, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || !fn.Name.IsExported() || fn.Type.Results == nil {
				continue
			}
			for _, res := range fn.Type.Results.List {
				if id, ok := res.Type.(*ast.Ident); ok && (id.Name == "Path" || id.Name == "ListPath") {
					names = append(names, fn.Name.Name)
					break
				}
			}
		}
	}
	if len(names) == 0 {
		t.Fatal("no exported path builder found in the package")
	}
	return names
}

// TestZeroDescriptorSendsNothing pins that a zero Path or ListPath, an empty
// path handed to Get, and a descriptor path that resolves to the server root
// are refused before anything is sent. The root is the route Client.Identity
// reads, which a live Plex answers 200 with an envelope holding no rows, so
// classifying such a call instead of refusing it would hand a caller zero rows
// with a nil error from an unset field or a reduced path rather than from any
// answer. The server below answers every request the way that root route does,
// and fails the test if one arrives.
func TestZeroDescriptorSendsNothing(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("a path addressing nothing reached the server: %s %s", r.Method, r.RequestURI)
		w.Header().Set(plexProtocolHeader, "1.0")
		_, _ = w.Write([]byte(`{"MediaContainer":{"size":0}}`))
	}))
	defer srv.Close()
	c := newTestClient(t, srv)
	type refusal struct {
		name string
		want string
		call func() error
	}
	calls := []refusal{
		{name: "FetchMetadata", want: "empty request path", call: func() error {
			_, err := c.FetchMetadata[consumerItem](t.Context(), Path{})
			return err
		}},
		{name: "FetchDirectory", want: "empty request path", call: func() error {
			_, err := c.FetchDirectory[consumerSection](t.Context(), Path{})
			return err
		}},
		{name: "FetchMetadataList", want: "empty request path", call: func() error {
			_, err := c.FetchMetadataList[consumerItem](t.Context(), ListPath{})
			return err
		}},
		{name: "Get", want: "empty request path", call: func() error {
			var out map[string]any
			return c.Get(t.Context(), "", &out)
		}},
	}
	for _, spelling := range []string{"/", ".", "./", "..", "/.", "a/../..", "/?type=1"} {
		calls = append(calls, refusal{
			name: "RawPath " + spelling,
			want: "addresses nothing",
			call: func() error {
				_, err := c.FetchMetadata[consumerItem](t.Context(), RawPath(spelling))
				return err
			},
		}, refusal{
			name: "RawListPath " + spelling,
			want: "addresses nothing",
			call: func() error {
				_, err := c.FetchMetadataList[consumerItem](t.Context(), RawListPath(spelling))
				return err
			},
		})
	}
	for _, tc := range calls {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.call()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want a refusal naming %q", err, tc.want)
			}
			if IsUnknownAnswer(err) || errors.Is(err, ErrRouteNotServed) {
				t.Errorf("err = %v, want a refusal rather than an answer's class", err)
			}
		})
	}
}

// TestUnclassifiedDescriptor404IsUnknownAnswer pins the call kind's fail-closed
// zero value: a descriptor no builder classified, a hand-built RawPath, gets
// the unknown answer. That is the only class that can neither be read as
// absence nor be swallowed by a degradation arm, so a
// hand-built by-key read cannot reach a caller through the arm a Plex
// Pass-gated endpoint degrades on, and a builder added without a kind cannot
// inherit that arm. Its message names no subject either: nothing classified
// the call, so the library does not know what the path addressed.
func TestUnclassifiedDescriptor404IsUnknownAnswer(t *testing.T) {
	c := newTestClient(t, answerServer(t, "answer-item-missing"))
	descriptors := []struct {
		name string
		call func() error
	}{
		{name: "RawPath naming one item", call: func() error {
			_, err := c.FetchMetadata[consumerItem](t.Context(), RawPath("/library/metadata/99999999"))
			return err
		}},
		{name: "RawPath naming a route", call: func() error {
			_, err := c.FetchMetadata[consumerItem](t.Context(), RawPath("/this/route/does/not/exist"))
			return err
		}},
	}
	for _, tc := range descriptors {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.call()
			if !IsUnknownAnswer(err) {
				t.Fatalf("err = %v, want *UnknownAnswerError", err)
			}
			if errors.Is(err, ErrRouteNotServed) {
				t.Error("an unclassified 404 on a degradation arm swallows a read meaning this server does not hold that key")
			}
			if strings.Contains(err.Error(), "the item, section or media part the request named") {
				t.Errorf("message %q names a subject no builder claimed", err)
			}
			if !strings.Contains(err.Error(), "which no builder classified") {
				t.Errorf("message %q does not say the call went unclassified", err)
			}
		})
	}
}

// TestMarkerCountsByPresence pins how the classifier reads Plex's marker: any
// non-empty value is Plex's answer, so a protocol version the recordings do
// not cover keeps its 404 classified by the call instead of turning every one
// into a configuration fault. The server below is that rule, not a recording:
// no capture holds a value other than 1.0.
func TestMarkerCountsByPresence(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set(plexProtocolHeader, "2.7")
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	c := newTestClient(t, srv)

	if _, err := c.Metadata(t.Context(), "99999999"); !IsUnknownAnswer(err) {
		t.Errorf("by-key read = %v, want *UnknownAnswerError", err)
	}
	var out map[string]any
	if err := c.Get(t.Context(), "/this/route/does/not/exist", &out); !errors.Is(err, ErrRouteNotServed) {
		t.Errorf("route read = %v, want ErrRouteNotServed", err)
	}
}

// keylessAnswerServer serves one 200 whose envelope does not hold the asked
// rating key, with the marker PMS sets on every answer it writes.
func keylessAnswerServer(body string) func(t *testing.T) *httptest.Server {
	return func(t *testing.T) *httptest.Server {
		t.Helper()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set(plexProtocolHeader, "1.0")
			_, _ = w.Write([]byte(body))
		}))
		t.Cleanup(srv.Close)
		return srv
	}
}

func recordedAnswerServer(name string) func(t *testing.T) *httptest.Server {
	return func(t *testing.T) *httptest.Server {
		t.Helper()
		return answerServer(t, name)
	}
}

// TestNoAnswerReadsAsAbsent is the regression test for the data-loss path: no
// answer a caller can get from a by-key read may come back as "the item is
// gone". Each row returns a non-nil error of a class whose documented meaning
// is not absence.
func TestNoAnswerReadsAsAbsent(t *testing.T) {
	answers := []struct {
		name   string
		server func(t *testing.T) *httptest.Server
	}{
		{name: "recorded missing key", server: recordedAnswerServer("answer-item-missing")},
		{name: "recorded unserved route", server: recordedAnswerServer("answer-route-missing")},
		{name: "recorded refresh of a missing key", server: recordedAnswerServer("answer-refresh-missing")},
		{name: "recorded stream write to a missing part", server: recordedAnswerServer("answer-stream-write-missing")},
		{name: "recorded request with no token", server: recordedAnswerServer("answer-no-token")},
		{name: "recorded request with a wrong token", server: recordedAnswerServer("answer-missing-key-bad-token")},
		{name: "recorded 401 on a held key", server: recordedAnswerServer("answer-held-key-no-token")},
		{name: "recorded proxied 404", server: recordedAnswerServer("answer-proxy-route-missing")},
		{name: "recorded 404 from another site", server: recordedAnswerServer("answer-wrong-base")},
		{name: "recorded 404 whose marker a proxy added", server: recordedAnswerServer("answer-proxy-added-marker")},
		{name: "empty body", server: keylessAnswerServer("")},
		{name: "null", server: keylessAnswerServer("null")},
		{name: "empty object", server: keylessAnswerServer("{}")},
		{name: "empty container", server: keylessAnswerServer(`{"MediaContainer":{}}`)},
		{name: "no rows", server: keylessAnswerServer(`{"MediaContainer":{"Metadata":[]}}`)},
		{name: "another key", server: keylessAnswerServer(`{"MediaContainer":{"Metadata":[{"ratingKey":"43"}]}}`)},
	}
	for _, tt := range answers {
		t.Run(tt.name, func(t *testing.T) {
			c := newTestClient(t, tt.server(t))
			it, err := c.Metadata(t.Context(), "99999999")
			if err == nil {
				t.Fatalf("Metadata = %+v, nil error: a caller reads that as an answer", it)
			}
			_, isStatus := errors.AsType[*StatusError](err)
			if !IsUnknownAnswer(err) && !errors.Is(err, ErrRouteNotServed) && !isStatus {
				t.Errorf("err = %v (%T), want one of *UnknownAnswerError, ErrRouteNotServed, *StatusError", err, err)
			}
		})
	}
}

// rowRead is one read that answers rows, with the path its error must name and
// a call returning how many rows reached the caller.
type rowRead struct {
	name string
	path string
	call func(*testing.T, *Client) (int, error)
	// paged is a read that walks a listing by pages, which reads a rowless
	// answer carrying no totalSize as an end it could not measure rather
	// than as a listing holding nothing.
	paged bool
}

// rowReads lists every read whose answer is a row list a caller can read as a
// library, a section or an item's children holding nothing.
func rowReads() []rowRead {
	page := Page{Size: 100}
	return []rowRead{
		{name: "Sections", path: "GET /library/sections", call: func(t *testing.T, c *Client) (int, error) {
			rows, err := c.Sections(t.Context())
			return len(rows), err
		}},
		{name: "SectionItems", path: "GET /library/sections/5/all", paged: true, call: func(t *testing.T, c *Client) (int, error) {
			rows, err := c.SectionItems(t.Context(), "5")
			return len(rows), err
		}},
		{name: "SectionItemsPage", path: "GET /library/sections/5/all", call: func(t *testing.T, c *Client) (int, error) {
			rows, _, err := c.SectionItemsPage(t.Context(), "5", MetadataTypeEpisode, page)
			return len(rows), err
		}},
		{name: "WalkSectionItems", path: "GET /library/sections/5/all", paged: true, call: func(t *testing.T, c *Client) (int, error) {
			n := 0
			for _, err := range c.WalkSectionItems(t.Context(), "5", MetadataTypeEpisode, page) {
				if err != nil {
					return n, err
				}
				n++
			}
			return n, nil
		}},
		{name: "RecentlyAdded", path: "GET /library/sections/5/all", call: func(t *testing.T, c *Client) (int, error) {
			rows, err := c.RecentlyAdded(t.Context(), "5", MetadataTypeEpisode, 1700000000)
			return len(rows), err
		}},
		{name: "UpdatedSince", path: "GET /library/sections/5/all", paged: true, call: func(t *testing.T, c *Client) (int, error) {
			n := 0
			for _, err := range c.UpdatedSince(t.Context(), "5", MetadataTypeEpisode, 1700000000, 100) {
				if err != nil {
					return n, err
				}
				n++
			}
			return n, nil
		}},
		{name: "CountSectionItems", path: "GET /library/sections/5/all", call: func(t *testing.T, c *Client) (int, error) {
			count, err := c.CountSectionItems(t.Context(), "5", MetadataTypeEpisode)
			return int(count), err
		}},
		{name: "Children", path: "GET /library/metadata/7/children", call: func(t *testing.T, c *Client) (int, error) {
			rows, err := c.Children(t.Context(), "7")
			return len(rows), err
		}},
		{name: "AllLeaves", path: "GET /library/metadata/7/allLeaves", call: func(t *testing.T, c *Client) (int, error) {
			rows, err := c.AllLeaves(t.Context(), "7")
			return len(rows), err
		}},
		{name: "ItemsByGUID", path: "GET /library/all", call: func(t *testing.T, c *Client) (int, error) {
			rows, err := c.ItemsByGUID(t.Context(), "plex://episode/abc")
			return len(rows), err
		}},
		{name: "Sessions", path: "GET /status/sessions", call: func(t *testing.T, c *Client) (int, error) {
			rows, err := c.Sessions(t.Context())
			return len(rows), err
		}},
		{name: "History", path: "GET /status/sessions/history/all", call: func(t *testing.T, c *Client) (int, error) {
			rows, err := c.History(t.Context(), 1700000000)
			return len(rows), err
		}},
		{name: "WalkHistory", path: "GET /status/sessions/history/all", paged: true, call: func(t *testing.T, c *Client) (int, error) {
			n := 0
			for _, err := range c.WalkHistory(t.Context(), 1700000000, page) {
				if err != nil {
					return n, err
				}
				n++
			}
			return n, nil
		}},
		{name: "Accounts", path: "GET /accounts", call: func(t *testing.T, c *Client) (int, error) {
			rows, err := c.Accounts(t.Context())
			return len(rows), err
		}},
		{name: "StatisticsResources", path: "GET /statistics/resources", call: func(t *testing.T, c *Client) (int, error) {
			rows, err := c.StatisticsResources(t.Context(), 6)
			return len(rows), err
		}},
		{name: "StatisticsBandwidth", path: "GET /statistics/bandwidth", call: func(t *testing.T, c *Client) (int, error) {
			rows, err := c.StatisticsBandwidth(t.Context(), 6)
			return len(rows), err
		}},
		{name: "Activities", path: "GET /activities", call: func(t *testing.T, c *Client) (int, error) {
			rows, err := c.Activities(t.Context())
			return len(rows), err
		}},
	}
}

// TestNoEnvelopeReadsAsEmptyLibrary is the 200-shaped half of the same
// regression, over every read that answers rows. An answer carrying no
// MediaContainer envelope holds no row list at all, which is not a row list
// holding nothing, and neither answer names a server, so a wrong base URL and
// a non-Plex JSON origin both reach here. A listing walk is the only absence
// evidence this release leaves, so every read it is built from refuses that
// answer rather than emptying an index with it.
func TestNoEnvelopeReadsAsEmptyLibrary(t *testing.T) {
	noEnvelope := []struct {
		name string
		body string
	}{
		{name: "empty body", body: ""},
		{name: "null", body: "null"},
		{name: "empty object", body: "{}"},
		{name: "null container", body: `{"MediaContainer":null}`},
	}
	for _, read := range rowReads() {
		for _, tt := range noEnvelope {
			t.Run(read.name+", "+tt.name, func(t *testing.T) {
				got, err := read.call(t, newTestClient(t, keylessAnswerServer(tt.body)(t)))
				if err == nil {
					t.Fatalf("%s = %d rows, nil error: a caller rebuilds an empty index from that", read.name, got)
				}
				if got != 0 {
					t.Errorf("%s = %d rows with an error, want none", read.name, got)
				}
				if !IsUnknownAnswer(err) {
					t.Fatalf("err = %v (%T), want *UnknownAnswerError", err, err)
				}
				ua, _ := errors.AsType[*UnknownAnswerError](err)
				if ua.Code != http.StatusOK {
					t.Errorf("Code = %d, want 200", ua.Code)
				}
				if httpclient.IsTransient(err) {
					t.Error("the same origin answers the same way, so this is not worth re-asking")
				}
				if !strings.Contains(err.Error(), read.path) {
					t.Errorf("message %q does not name the call", err)
				}
				if !strings.Contains(err.Error(), "no MediaContainer envelope") {
					t.Errorf("message %q does not say what the answer was missing", err)
				}
			})
		}
	}
	// An envelope listing no row under no totalSize is the answer a one-shot
	// row read takes at face value, refusing it being refusing a truth. A
	// paged read is the arm below: the count field is what would have
	// measured that emptiness, and these bodies carry none.
	rowless := []struct {
		name string
		body string
	}{
		{name: "bare envelope", body: `{"MediaContainer":{}}`},
		{name: "envelope sized zero", body: `{"MediaContainer":{"size":0}}`},
		{name: "envelope listing no row", body: `{"MediaContainer":{"Directory":[],"Metadata":[]}}`},
	}
	for _, read := range rowReads() {
		if read.name == "CountSectionItems" || read.name == "SectionItemsPage" || read.paged {
			continue // each asks the envelope for a count; the arms below cover them
		}
		for _, tt := range rowless {
			t.Run("complete "+read.name+", "+tt.name, func(t *testing.T) {
				got, err := read.call(t, newTestClient(t, keylessAnswerServer(tt.body)(t)))
				if err != nil {
					t.Fatalf("%s = %v, want the empty answer a server holding nothing writes", read.name, err)
				}
				if got != 0 {
					t.Errorf("%s = %d rows, want none", read.name, got)
				}
			})
		}
	}
	// A paged read asked for a window of a listing, and the totalSize these
	// bodies carry none of is what would say the server counted the window it
	// answered. So every one of them hands over no row and reports an end it
	// could not measure, which is the verdict SectionItemsPage and
	// CountSectionItems reach on the same bytes.
	for _, read := range rowReads() {
		if !read.paged {
			continue
		}
		for _, tt := range rowless {
			t.Run("unconfirmed "+read.name+", "+tt.name, func(t *testing.T) {
				got, err := read.call(t, newTestClient(t, keylessAnswerServer(tt.body)(t)))
				if got != 0 {
					t.Errorf("%s = %d rows, want none", read.name, got)
				}
				ir, ok := errors.AsType[*IncompleteReadError](err)
				if !ok {
					t.Fatalf("%s = %v (%T), want *IncompleteReadError", read.name, err, err)
				}
				if ir.Stop != StopEndUnconfirmed || ir.Total != 0 || ir.Read != 0 {
					t.Errorf("Stop, Total, Read = %v, %d, %d, want %v, 0 and 0", ir.Stop, ir.Total, ir.Read, StopEndUnconfirmed)
				}
				if !strings.Contains(err.Error(), read.path) {
					t.Errorf("message %q does not name the call", err)
				}
			})
		}
	}
	// SectionItemsPage hands back a page and the count that places it, so an
	// envelope carrying no totalSize stops that read too: a page nothing
	// places in a listing is not a page of one, whether it listed a row or
	// not.
	for _, tt := range rowless {
		t.Run("SectionItemsPage stops, "+tt.name, func(t *testing.T) {
			items, total, err := newTestClient(t, keylessAnswerServer(tt.body)(t)).SectionItemsPage(t.Context(), "5", MetadataTypeEpisode, Page{Size: 1})
			if len(items) != 0 || total != 0 {
				t.Errorf("SectionItemsPage = %d rows and total %d, want none and 0", len(items), total)
			}
			ir, ok := errors.AsType[*IncompleteReadError](err)
			if !ok {
				t.Fatalf("err = %v (%T), want *IncompleteReadError", err, err)
			}
			if ir.Stop != StopNoTotal || ir.Total != 0 || ir.Read != 0 {
				t.Errorf("Stop, Total, Read = %v, %d, %d, want %v, 0 and 0", ir.Stop, ir.Total, ir.Read, StopNoTotal)
			}
		})
	}
	// A count read asks the envelope for a number rather than for rows, so an
	// envelope carrying no totalSize counts nothing: read as 0 it would hand a
	// consumer alerting on an empty library the answer an intermediary that
	// strips the field writes.
	for _, tt := range rowless {
		t.Run("CountSectionItems counts nothing, "+tt.name, func(t *testing.T) {
			n, err := newTestClient(t, keylessAnswerServer(tt.body)(t)).CountSectionItems(t.Context(), "5", MetadataTypeEpisode)
			if n != 0 || !IsUnknownAnswer(err) {
				t.Fatalf("CountSectionItems = %d, %v, want 0 and *UnknownAnswerError", n, err)
			}
			if !strings.Contains(err.Error(), "carrying no totalSize") {
				t.Errorf("message %q does not say the answer counted nothing", err)
			}
			if httpclient.IsTransient(err) {
				t.Error("the same origin answers the same way, so this is not worth re-asking")
			}
		})
	}
	// No envelope at all reads differently from an envelope without the key,
	// and the one message a caller sees must not describe the other answer.
	t.Run("Metadata names the missing envelope", func(t *testing.T) {
		_, err := newTestClient(t, keylessAnswerServer("{}")(t)).Metadata(t.Context(), "7")
		if !IsUnknownAnswer(err) {
			t.Fatalf("err = %v (%T), want *UnknownAnswerError", err, err)
		}
		if !strings.Contains(err.Error(), "no MediaContainer envelope") {
			t.Errorf("message %q describes a keyless envelope, not the missing one", err)
		}
	})
}

// valueRead is one read that answers a single value out of the envelope rather
// than a row list, with the path its error must name and a call that asserts
// nothing came back and yields the error.
type valueRead struct {
	name string
	path string
	call func(*testing.T, *Client) error
}

// valueReads lists every read whose answer is one value, each of which would
// otherwise decode an envelope-less answer into that value's zero.
func valueReads() []valueRead {
	return []valueRead{
		{name: "Identity", path: "GET /", call: func(t *testing.T, c *Client) error {
			got, err := c.Identity(t.Context())
			if got != nil {
				t.Errorf("Identity = %+v, want no identity", got)
			}
			return err
		}},
		{name: "Providers", path: "GET /media/providers", call: func(t *testing.T, c *Client) error {
			got, err := c.Providers(t.Context())
			if got != nil {
				t.Errorf("Providers = %+v, want no provider tree", got)
			}
			return err
		}},
		{name: "UpdateStatus", path: "GET /updater/status", call: func(t *testing.T, c *Client) error {
			got, err := c.UpdateStatus(t.Context())
			if got != nil {
				t.Errorf("UpdateStatus = %+v, want no update status", got)
			}
			return err
		}},
	}
}

// TestNoEnvelopeOnSingleValueReadIsUnknownAnswer is the single-value half of
// TestNoEnvelopeReadsAsEmptyLibrary: an answer with no MediaContainer envelope
// is an error on every read, not only on one that answers rows. These three
// decode one value, so such an answer would hand back that value's zero, and
// Identity's is the one the release tells a caller to pin the server with: a
// MachineIdentifier of "" compares equal to the next empty answer and unequal
// to the real server, so a consumer learning the identifier on first contact
// must not be able to remember it.
func TestNoEnvelopeOnSingleValueReadIsUnknownAnswer(t *testing.T) {
	noEnvelope := []struct {
		name string
		body string
	}{
		{name: "empty body", body: ""},
		{name: "null", body: "null"},
		{name: "empty object", body: "{}"},
		{name: "null container", body: `{"MediaContainer":null}`},
	}
	for _, read := range valueReads() {
		for _, tt := range noEnvelope {
			t.Run(read.name+", "+tt.name, func(t *testing.T) {
				err := read.call(t, newTestClient(t, keylessAnswerServer(tt.body)(t)))
				if err == nil {
					t.Fatalf("%s = nil error: a caller reads the zero value as the server's answer", read.name)
				}
				if !IsUnknownAnswer(err) {
					t.Fatalf("err = %v (%T), want *UnknownAnswerError", err, err)
				}
				ua, _ := errors.AsType[*UnknownAnswerError](err)
				if ua.Code != http.StatusOK {
					t.Errorf("Code = %d, want 200", ua.Code)
				}
				if httpclient.IsTransient(err) {
					t.Error("the same origin answers the same way, so this is not worth re-asking")
				}
				if !strings.Contains(err.Error(), read.path) {
					t.Errorf("message %q does not name the call", err)
				}
				if !strings.Contains(err.Error(), "no MediaContainer envelope") {
					t.Errorf("message %q does not say what the answer was missing", err)
				}
			})
		}
	}
	// An envelope that arrived is a complete answer, so the value's fields
	// staying zero is the server's answer rather than a missing one.
	t.Run("bare envelope answers the value", func(t *testing.T) {
		got, err := newTestClient(t, keylessAnswerServer(`{"MediaContainer":{}}`)(t)).Providers(t.Context())
		if err != nil {
			t.Fatalf("Providers = %v, want the answer a server writing a bare envelope gives", err)
		}
		if len(got.MediaProviders) != 0 {
			t.Errorf("MediaProviders = %+v, want the empty value the envelope carried", got.MediaProviders)
		}
	})
}

// TestGetIntoRefusesAnEnvelopelessAnswer drives the typed door over the four
// answers that carry no MediaContainer at all. GetInto takes a *MC[T], so the
// refusal is the compiler's and nothing infers an envelope from the result:
// the answer a wrong base URL or a non-Plex JSON origin writes cannot decode
// as rows the server holds.
func TestGetIntoRefusesAnEnvelopelessAnswer(t *testing.T) {
	noEnvelope := []struct {
		name string
		body string
	}{
		{name: "empty body", body: ""},
		{name: "null", body: "null"},
		{name: "empty object", body: "{}"},
		{name: "null container", body: `{"MediaContainer":null}`},
	}
	for _, tt := range noEnvelope {
		t.Run(tt.name, func(t *testing.T) {
			var got MC[struct {
				Setting []struct {
					ID string `json:"id"`
				} `json:"Setting"`
			}]
			err := newTestClient(t, keylessAnswerServer(tt.body)(t)).GetInto(t.Context(), "/:/prefs", &got)
			if err == nil {
				t.Fatalf("GetInto = nil error: a caller reads the zero value as the server's answer")
			}
			if !IsUnknownAnswer(err) {
				t.Fatalf("err = %v (%T), want *UnknownAnswerError", err, err)
			}
			ua, _ := errors.AsType[*UnknownAnswerError](err)
			if ua.Code != http.StatusOK {
				t.Errorf("Code = %d, want 200", ua.Code)
			}
			if httpclient.IsTransient(err) {
				t.Error("the same origin answers the same way, so this is not worth re-asking")
			}
			if got.MediaContainer.Setting != nil {
				t.Errorf("Setting = %+v, want nothing decoded", got.MediaContainer.Setting)
			}
			if !strings.Contains(err.Error(), "GET /:/prefs") {
				t.Errorf("message %q does not name the call", err)
			}
			if !strings.Contains(err.Error(), "no MediaContainer envelope") {
				t.Errorf("message %q does not say what the answer was missing", err)
			}
		})
	}
	// An envelope that arrived is a complete answer whatever it carries, so a
	// bare one is a server holding nothing rather than a refusal.
	t.Run("bare envelope answers what it carried", func(t *testing.T) {
		var got MC[struct {
			Setting []struct{ ID string } `json:"Setting"`
		}]
		if err := newTestClient(t, keylessAnswerServer(`{"MediaContainer":{}}`)(t)).
			GetInto(t.Context(), "/:/prefs", &got); err != nil {
			t.Fatalf("GetInto = %v, want the answer a server holding nothing writes", err)
		}
		if got.MediaContainer.Setting != nil {
			t.Errorf("Setting = %+v, want the empty answer the envelope carried", got.MediaContainer.Setting)
		}
	})
	t.Run("decodes the rows the envelope held", func(t *testing.T) {
		var got MC[struct {
			Setting []struct {
				ID string `json:"id"`
			} `json:"Setting"`
		}]
		body := `{"MediaContainer":{"Setting":[{"id":"ScheduledLibraryUpdatesEnabled"}]}}`
		if err := newTestClient(t, keylessAnswerServer(body)(t)).GetInto(t.Context(), "/:/prefs", &got); err != nil {
			t.Fatalf("GetInto = %v, want the rows the envelope held", err)
		}
		if len(got.MediaContainer.Setting) != 1 || got.MediaContainer.Setting[0].ID != "ScheduledLibraryUpdatesEnabled" {
			t.Errorf("Setting = %+v, want the one row the answer carried", got.MediaContainer.Setting)
		}
	})
}

// TestGetDecodesTheCallersResultUnchecked pins what Get's one sentence says:
// it decodes what the server sent into the caller's result and judges no
// answer's shape, so an answer carrying no payload decodes nothing and the
// caller owns noticing. The nil pointer is that signal, and it is the one a
// library writing into a result it does not check would destroy.
func TestGetDecodesTheCallersResultUnchecked(t *testing.T) {
	noEnvelope := []struct {
		name string
		body string
	}{
		{name: "empty body", body: ""},
		{name: "null", body: "null"},
		{name: "empty object", body: "{}"},
		{name: "null container", body: `{"MediaContainer":null}`},
	}
	for _, tt := range noEnvelope {
		t.Run("caller-defined result, "+tt.name, func(t *testing.T) {
			var got struct {
				MediaContainer struct{ Size int } `json:"MediaContainer"`
			}
			if err := newTestClient(t, keylessAnswerServer(tt.body)(t)).Get(t.Context(), "/:/prefs", &got); err != nil {
				t.Fatalf("Get = %v, want the decode a result plexapi judges nothing about still gets", err)
			}
			if got.MediaContainer.Size != 0 {
				t.Errorf("Size = %d, want the zero value nothing decoded into", got.MediaContainer.Size)
			}
		})
		// The MC shape is the one a check inside do could key on, so the rule
		// that Get judges nothing has to hold for it too.
		t.Run("MC envelope target, "+tt.name, func(t *testing.T) {
			got := MC[struct{ Size int }]{}
			if err := newTestClient(t, keylessAnswerServer(tt.body)(t)).Get(t.Context(), "/:/prefs", &got); err != nil {
				t.Fatalf("Get = %v, want the nil error Get gives an answer it judges nothing about", err)
			}
			if got.MediaContainer.Size != 0 {
				t.Errorf("Size = %d, want the zero value docs/migrating.md promises Get leaves", got.MediaContainer.Size)
			}
		})
	}
	// Plex answers an empty body on real endpoints, and a result held behind a
	// pointer reads that pointer staying nil as "no payload arrived".
	t.Run("empty body leaves the caller's pointer nil", func(t *testing.T) {
		var got *struct {
			MediaContainer struct{ Size int } `json:"MediaContainer"`
		}
		if err := newTestClient(t, keylessAnswerServer("")(t)).Get(t.Context(), "/:/prefs", &got); err != nil {
			t.Fatalf("Get = %v, want the nil error an empty body gets", err)
		}
		if got != nil {
			t.Errorf("got = %+v, want the nil the caller checks for: nothing arrived to decode", got)
		}
	})
	t.Run("decodes what the answer carried", func(t *testing.T) {
		var got struct {
			MediaContainer struct {
				Size int `json:"size"`
			} `json:"MediaContainer"`
		}
		body := `{"MediaContainer":{"size":7}}`
		if err := newTestClient(t, keylessAnswerServer(body)(t)).Get(t.Context(), "/:/prefs", &got); err != nil {
			t.Fatalf("Get = %v, want the value the answer carried", err)
		}
		if got.MediaContainer.Size != 7 {
			t.Errorf("Size = %d, want the 7 the answer carried", got.MediaContainer.Size)
		}
	})
}

// TestBodyCutAfterItsValueIsAnUnfinishedTransfer pins the edge of the rule at
// the one input the probe for data after the JSON value cannot judge by
// content: a transfer that stopped short of its promised length once the value
// was complete carries no appended data, so it is an incomplete answer like a
// body cut mid-value and the same request can answer completely next time.
func TestBodyCutAfterItsValueIsAnUnfinishedTransfer(t *testing.T) {
	const body = `{"MediaContainer":{"size":1}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set(plexProtocolHeader, "1.0")
		w.Header().Set("Content-Length", strconv.Itoa(len(body)+50))
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)

	var got struct {
		MediaContainer struct {
			Size int `json:"size"`
		} `json:"MediaContainer"`
	}
	err := newTestClient(t, srv).Get(t.Context(), "/:/prefs", &got)
	if err == nil {
		t.Fatal("Get = nil error, want the unfinished transfer reported")
	}
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("err = %v (%T), want the io.ErrUnexpectedEOF the cut carries", err, err)
	}
	if IsUnknownAnswer(err) {
		t.Error("the transfer did not finish, so the answer is incomplete rather than unusable")
	}
	if !httpclient.IsTransient(err) {
		t.Error("the same request can answer completely next time, so it is worth re-asking")
	}
	if strings.Contains(err.Error(), "data after the JSON value") {
		t.Errorf("message %q names appended data, which a cut transfer does not carry", err)
	}
}

// TestFailedReadIsAFailedTransfer pins the other edge of that rule: a body
// ends only on io.EOF itself, and any other read error is a transfer that
// failed, reduced by httpclient, unless the cap or data after the value
// already decided the answer.
func TestFailedReadIsAFailedTransfer(t *testing.T) {
	const (
		value   = `{"MediaContainer":{"size":1}}`
		refused = `{"MediaContainer":{"size":"one"}}`
		cut     = `{"MediaContainer":{"size":1,"x":1}}`
		planted = "reader-planted-text"
		failed  = "plexapi: GET /x: reading body: "
	)
	errRead := errors.New("checksum mismatch at " + planted)
	tests := []struct {
		name     string
		reads    []bodyRead
		maxBytes int64
		// says is part of the error's message, empty for a body that decodes.
		says           string
		transient      bool
		unknown        bool
		tooLarge       bool
		cutFieldTarget bool
		is             []error
	}{
		{name: "io.EOF with the value's last bytes", reads: []bodyRead{{value, io.EOF}}},
		{
			name:      "a connection reset joined with io.EOF after the value",
			reads:     []bodyRead{{value, nil}, {"", errors.Join(io.EOF, syscall.ECONNRESET)}},
			says:      failed,
			transient: true,
			is:        []error{syscall.ECONNRESET, io.EOF},
		},
		{
			name:  "a wrapped io.EOF after the value",
			reads: []bodyRead{{value, nil}, {"", fmt.Errorf("closing %s: %w", planted, io.EOF)}},
			says:  failed,
		},
		{name: "a failed read with the value's last bytes, then io.EOF", reads: []bodyRead{{value, errRead}, {"", io.EOF}}, says: failed},
		{name: "a failed read with the value's last bytes, then more bytes", reads: []bodyRead{{value, errRead}, {" {}", nil}}, says: failed},
		{name: "a failed read with the last bytes of a value a field refuses", reads: []bodyRead{{refused, errRead}, {"", io.EOF}}, says: failed},
		{name: "a value a field refuses, then a failed read", reads: []bodyRead{{refused, nil}, {"", errRead}}, says: failed},
		{
			name:    "a value a field refuses with data after it, then a failed read",
			reads:   []bodyRead{{refused + " {}", nil}, {"", errRead}},
			says:    "data after the JSON value",
			unknown: true,
		},
		{name: "io.EOF after the value, then a failed read", reads: []bodyRead{{value, nil}, {"", io.EOF}, {"", errRead}}},
		{name: "a malformed value, then a failed read", reads: []bodyRead{{`{"MediaContainer":{"size":1,}}`, nil}, {"", errRead}}, says: failed},
		{
			name:  "a value a field refuses, io.EOF, then a failed read",
			reads: []bodyRead{{refused, nil}, {"", io.EOF}, {"", errRead}},
			says:  "plexapi: GET /x: decoding response: json: ",
		},
		{
			name:           "a field's own io.ErrUnexpectedEOF, then io.ErrUnexpectedEOF itself",
			reads:          []bodyRead{{cut, nil}, {"", io.ErrUnexpectedEOF}},
			cutFieldTarget: true,
			says:           "plexapi: GET /x: reading body: The connection ended before the answer was complete.",
			transient:      true,
			is:             []error{io.ErrUnexpectedEOF},
		},
		{
			name:      "a value a field refuses, then io.ErrUnexpectedEOF itself",
			reads:     []bodyRead{{refused, nil}, {"", io.ErrUnexpectedEOF}},
			says:      "plexapi: GET /x: reading body: The connection ended before the answer was complete.",
			transient: true,
			is:        []error{io.ErrUnexpectedEOF},
		},
		{
			name:      "a wrapper of io.ErrUnexpectedEOF with text of its own",
			reads:     []bodyRead{{value, nil}, {"", fmt.Errorf("cut at %s: %w", planted, io.ErrUnexpectedEOF)}},
			says:      failed,
			transient: true,
			is:        []error{io.ErrUnexpectedEOF},
		},
		{
			name:      "io.ErrUnexpectedEOF itself after the value",
			reads:     []bodyRead{{value, nil}, {"", io.ErrUnexpectedEOF}},
			says:      "plexapi: GET /x: reading body: The connection ended before the answer was complete.",
			transient: true,
			is:        []error{io.ErrUnexpectedEOF},
		},
		{
			name:    "a failed read carrying data after the value",
			reads:   []bodyRead{{value + " {}", errRead}},
			says:    "data after the JSON value",
			unknown: true,
		},
		{name: "a failed read carrying the byte past the cap", reads: []bodyRead{{value, errRead}}, maxBytes: int64(len(value)) - 1, says: "exceeds", tooLarge: true},
		{name: "a failed read carrying the last byte at the cap", reads: []bodyRead{{value, errRead}}, maxBytes: int64(len(value)), says: failed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := []Option{WithMaxAttempts(1), WithHTTPClient(&http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(&scriptedBody{reads: tt.reads}),
					Request:    r,
				}, nil
			})})}
			if tt.maxBytes > 0 {
				opts = append(opts, WithMaxBodyBytes(tt.maxBytes))
			}
			c, err := New("http://127.0.0.1:32400", masked.NewSecret("tok"), opts...)
			if err != nil {
				t.Fatal(err)
			}
			var got struct {
				MediaContainer struct {
					Size int `json:"size"`
				} `json:"MediaContainer"`
			}
			var target any = &got
			if tt.cutFieldTarget {
				target = &struct {
					MediaContainer struct {
						X cutField `json:"x"`
					} `json:"MediaContainer"`
				}{}
			}
			err = c.Get(t.Context(), "/x", target)
			if tt.says == "" {
				if err != nil || got.MediaContainer.Size != 1 {
					t.Fatalf("Get = %v with size %d, want the value decoded", err, got.MediaContainer.Size)
				}
				return
			}
			if err == nil {
				t.Fatal("Get = nil error, want the answer refused")
			}
			if !strings.Contains(err.Error(), tt.says) {
				t.Errorf("err = %q, want it to say %q", err, tt.says)
			}
			if got := httpclient.IsTransient(err); got != tt.transient {
				t.Errorf("IsTransient(%v) = %v, want %v", err, got, tt.transient)
			}
			if got := IsUnknownAnswer(err); got != tt.unknown {
				t.Errorf("IsUnknownAnswer(%v) = %v, want %v", err, got, tt.unknown)
			}
			if _, tooLarge := errors.AsType[*ResponseTooLargeError](err); tooLarge != tt.tooLarge {
				t.Errorf("err = %v, *ResponseTooLargeError in the chain %v, want %v", err, tooLarge, tt.tooLarge)
			}
			for _, target := range tt.is {
				if !errors.Is(err, target) {
					t.Errorf("err = %v, want it to match %v", err, target)
				}
			}
			for _, e := range append([]error{err}, causeTree(err)...) {
				for _, r := range []string{e.Error(), fmt.Sprintf("%+v", e), fmt.Sprintf("%#v", e)} {
					if strings.Contains(r, planted) {
						t.Errorf("%q renders the reader's own text", r)
					}
				}
			}
		})
	}
}

// bodyRead is one result scriptedBody returns.
type bodyRead struct {
	data string
	err  error
}

// scriptedBody returns its reads in order, each read's error with its last
// byte, then io.EOF, the way an app's own body reader may, whose error does
// not stand once returned.
type scriptedBody struct{ reads []bodyRead }

func (b *scriptedBody) Read(p []byte) (int, error) {
	if len(b.reads) == 0 {
		return 0, io.EOF
	}
	r := &b.reads[0]
	n := copy(p, r.data)
	r.data = r.data[n:]
	if r.data != "" {
		return n, nil
	}
	err := r.err
	b.reads = b.reads[1:]
	return n, err
}

// TestUnusable200IsUnknownAnswer pins the one rule a 200 follows: a body that
// is not a usable Plex answer is an unknown answer whatever its shape. Each
// shape below is what a wrong base URL or a proxy writes and no Plex server
// does; returned untyped, they reached a consumer as transient faults, so a
// refresh loop re-asked every few seconds behind a warning instead of naming
// the misconfiguration. A body cut mid-value is the edge of the rule: that
// transfer did not finish, so it stays a transient decode error
// (TestStreamDecodeEdges).
func TestUnusable200IsUnknownAnswer(t *testing.T) {
	bodies := []struct {
		name string
		body string
		says string
	}{
		{
			name: "two concatenated envelopes",
			body: `{"MediaContainer":{"machineIdentifier":"id1"}}{"MediaContainer":{}}`,
			says: "data after the JSON value",
		},
		{
			name: "an envelope with an error page appended",
			body: `{"MediaContainer":{"machineIdentifier":"id1"}}<html>502 Bad Gateway</html>`,
			says: "data after the JSON value",
		},
		{name: "two empty objects", body: `{}{}`, says: "data after the JSON value"},
		{
			name: "a stream of JSON values",
			body: "{\"MediaContainer\":{}}\n{\"MediaContainer\":{}}\n",
			says: "data after the JSON value",
		},
		{name: "a single space", body: " ", says: "starts no JSON value"},
		{name: "a newline alone", body: "\n", says: "starts no JSON value"},
		{name: "whitespace alone", body: " \t\r\n ", says: "starts no JSON value"},
		// A trailer that begins a JSON scalar and stops mid-token makes
		// encoding/json synthesise the io.ErrUnexpectedEOF a cut transfer
		// also produces, so the presence of the byte, not what it parses
		// as, is what separates these from TestBodyCutAfter...Transfer.
		{
			name: "a trailing true that runs out",
			body: `{"MediaContainer":{}} tru`,
			says: "data after the JSON value",
		},
		{
			name: "a trailing false that runs out",
			body: `{"MediaContainer":{}} fals`,
			says: "data after the JSON value",
		},
		{
			name: "a trailing null that runs out",
			body: `{"MediaContainer":{}} nul`,
			says: "data after the JSON value",
		},
		{
			name: "a trailing string left unterminated",
			body: `{"MediaContainer":{}} "abc`,
			says: "data after the JSON value",
		},
	}
	reads := []struct {
		name  string
		route string
		call  func(t *testing.T, c *Client) error
	}{
		{name: "Identity", route: "GET /", call: func(t *testing.T, c *Client) error {
			got, err := c.Identity(t.Context())
			if got != nil {
				t.Errorf("Identity = %+v, want no identity", got)
			}
			return err
		}},
		{name: "Sections", route: "GET /library/sections", call: func(t *testing.T, c *Client) error {
			rows, err := c.Sections(t.Context())
			if len(rows) != 0 {
				t.Errorf("Sections = %d rows, want none", len(rows))
			}
			return err
		}},
		// Get with a caller-owned decode target is the call shape where this
		// class replaces what used to be a decode error, so the rule is pinned
		// on an endpoint the library has no typed method for too.
		{name: "Get", route: "GET /:/prefs", call: func(t *testing.T, c *Client) error {
			var got struct {
				MediaContainer struct {
					Size int `json:"size"`
				} `json:"MediaContainer"`
			}
			err := c.Get(t.Context(), "/:/prefs", &got)
			if got.MediaContainer.Size != 0 {
				t.Errorf("Get decoded size %d, want nothing", got.MediaContainer.Size)
			}
			return err
		}},
	}
	for _, read := range reads {
		for _, tt := range bodies {
			t.Run(read.name+", "+tt.name, func(t *testing.T) {
				err := read.call(t, newTestClient(t, keylessAnswerServer(tt.body)(t)))
				if err == nil {
					t.Fatalf("%s = nil error: a caller reads this answer as the server's own", read.name)
				}
				if !IsUnknownAnswer(err) {
					t.Fatalf("err = %v (%T), want *UnknownAnswerError", err, err)
				}
				ua, _ := errors.AsType[*UnknownAnswerError](err)
				if ua.Code != http.StatusOK {
					t.Errorf("Code = %d, want 200", ua.Code)
				}
				if httpclient.IsTransient(err) {
					t.Error("the same origin answers the same way, so this is not worth re-asking")
				}
				if IsConfigError(err) {
					t.Error("IsConfigError reports a 4xx StatusError, not an unusable 200")
				}
				if !strings.Contains(err.Error(), tt.says) {
					t.Errorf("message %q does not say what made the answer unusable", err)
				}
				if !strings.Contains(err.Error(), read.route) {
					t.Errorf("message %q does not name the call", err)
				}
			})
		}
	}
}

// eofField and cutField refuse every value with a bare io sentinel, as a field
// type forwarding a nested decoder's error unwrapped does. encoding/json turns
// a bare io.EOF into a syntax error itself, so only cutField's sentinel reaches
// the decoder's caller.
type eofField struct{}

func (*eofField) UnmarshalJSON([]byte) error { return io.EOF }

type cutField struct{}

func (*cutField) UnmarshalJSON([]byte) error { return io.ErrUnexpectedEOF }

func TestFieldTypeSentinelIsTheFieldsRefusal(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"MediaContainer":{"size":1,"x":1}}`))
	}))
	t.Cleanup(srv.Close)
	c, err := New(srv.URL, masked.NewSecret("tok"), WithMaxAttempts(1))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		target any
		// is is the sentinel the error still matches, nil where encoding/json
		// has already replaced it.
		is error
	}{
		{"io.EOF", &struct {
			MediaContainer struct {
				X eofField `json:"x"`
			} `json:"MediaContainer"`
		}{}, nil},
		{"io.ErrUnexpectedEOF", &struct {
			MediaContainer struct {
				X cutField `json:"x"`
			} `json:"MediaContainer"`
		}{}, io.ErrUnexpectedEOF},
	} {
		err := c.Get(t.Context(), "/x", tc.target)
		if err == nil || !strings.Contains(err.Error(), "plexapi: GET /x: decoding response: ") {
			t.Errorf("a field returning %s: Get = %v, want a decode failure", tc.name, err)
			continue
		}
		if httpclient.IsTransient(err) || IsUnknownAnswer(err) {
			t.Errorf("a field returning %s: err %v transient %v, unknown answer %v, want neither", tc.name, err, httpclient.IsTransient(err), IsUnknownAnswer(err))
		}
		if tc.is != nil && !errors.Is(err, tc.is) {
			t.Errorf("a field returning %s: err %v, want it to match %v", tc.name, err, tc.is)
		}
	}
}
