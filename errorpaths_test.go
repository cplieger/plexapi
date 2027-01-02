package plexapi

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"iter"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/core/masked"
	"github.com/cplieger/go/httpclient/v2"
)

// Error-path coverage: every typed endpoint must propagate a transport-level
// failure rather than swallowing it, and the invalid-path guards must fire
// before any request.

func TestEndpointsPropagateServerErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()
	c := newTestClient(t, srv, WithMaxAttempts(1))
	ctx := t.Context()

	checks := []struct {
		name string
		call func() error
	}{
		{"Identity", func() error { _, err := c.Identity(ctx); return err }},
		{"Accounts", func() error { _, err := c.Accounts(ctx); return err }},
		{"AdminAccount", func() error { _, err := c.AdminAccount(ctx); return err }},
		{"Providers", func() error { _, err := c.Providers(ctx); return err }},
		{"StatisticsBandwidth", func() error { _, err := c.StatisticsBandwidth(ctx, 6); return err }},
		{"Sections", func() error { _, err := c.Sections(ctx); return err }},
		{"SectionItems", func() error { _, err := c.SectionItems(ctx, "1"); return err }},
		{"RecentlyAdded", func() error { _, err := c.RecentlyAdded(ctx, "1", MetadataTypeEpisode, 0); return err }},
		{"Metadata", func() error { _, err := c.Metadata(ctx, "1"); return err }},
		{"RefreshMetadata", func() error { return c.RefreshMetadata(ctx, "1") }},
		{"Children", func() error { _, err := c.Children(ctx, "1"); return err }},
		{"AllLeaves", func() error { _, err := c.AllLeaves(ctx, "1"); return err }},
		{"ItemsByGUID", func() error { _, err := c.ItemsByGUID(ctx, "imdb://tt1"); return err }},
		{"ShowForEpisodeGUID", func() error { _, err := c.ShowForEpisodeGUID(ctx, "plex://episode/x"); return err }},
		{"CountSectionItems", func() error { _, err := c.CountSectionItems(ctx, "1", 0); return err }},
		{"Sessions", func() error { _, err := c.Sessions(ctx); return err }},
		{"History", func() error { _, err := c.History(ctx, 0); return err }},
		{"SectionItemsPage", func() error { _, _, err := c.SectionItemsPage(ctx, "1", 0, Page{Size: 10}); return err }},
		{"Activities", func() error { _, err := c.Activities(ctx); return err }},
		{"UpdateStatus", func() error { _, err := c.UpdateStatus(ctx); return err }},
	}
	for _, tc := range checks {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.call(); err == nil {
				t.Errorf("%s returned nil error on 502", tc.name)
			}
		})
	}
}

func TestKeyedEndpointsRejectInvalidKeys(t *testing.T) {
	c, err := New("http://plex:32400", masked.NewSecret("tok"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	checks := []struct {
		name string
		call func() error
	}{
		{"Metadata", func() error { _, err := c.Metadata(ctx, "abc"); return err }},
		{"RefreshMetadata", func() error { return c.RefreshMetadata(ctx, "abc") }},
		{"Children", func() error { _, err := c.Children(ctx, "abc"); return err }},
		{"AllLeaves", func() error { _, err := c.AllLeaves(ctx, "abc"); return err }},
		{"RecentlyAdded", func() error { _, err := c.RecentlyAdded(ctx, "abc", 4, 0); return err }},
		{"SectionItems", func() error { _, err := c.SectionItems(ctx, "abc"); return err }},
		{"SectionItemsPage", func() error { _, _, err := c.SectionItemsPage(ctx, "abc", 0, Page{Size: 10}); return err }},
	}
	for _, tc := range checks {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.call()
			if err == nil || !strings.Contains(err.Error(), "invalid rating key") {
				t.Errorf("%s(abc) error = %v, want invalid-rating-key rejection", tc.name, err)
			}
		})
	}
}

func statusCodes() []int {
	codes := []int{-1, 1000}
	for code := range 1000 {
		codes = append(codes, code)
	}
	return codes
}

func TestStatusErrorTransient(t *testing.T) {
	for _, code := range statusCodes() {
		want := httpclient.NewStatusError(code, 0).IsTransient()
		e := &StatusError{Method: http.MethodGet, Path: "/x", Code: code}
		if got := e.IsTransient(); got != want {
			t.Errorf("HTTP %d: IsTransient() = %v, want %v", code, got, want)
		}
		if got := httpclient.IsTransient(fmt.Errorf("wrapped: %w", e)); got != want {
			t.Errorf("HTTP %d: httpclient.IsTransient = %v, want %v", code, got, want)
		}
	}
}

func TestStatusErrorIsMatchesHTTPClient(t *testing.T) {
	sentinels := []error{
		httpclient.ErrUnauthorized, httpclient.ErrForbidden, httpclient.ErrRateLimited, httpclient.ErrServerError,
		ErrRouteNotServed, fs.ErrNotExist, context.DeadlineExceeded,
	}
	for _, code := range statusCodes() {
		se := &StatusError{Method: http.MethodGet, Path: "/library/sections", Code: code}
		for _, target := range sentinels {
			want := errors.Is(httpclient.NewStatusError(code, 0), target)
			if got := errors.Is(se, target); got != want {
				t.Errorf("HTTP %d: errors.Is(%v) = %v, want %v", code, target, got, want)
			}
			if got := errors.Is(fmt.Errorf("wrapped: %w", se), target); got != want {
				t.Errorf("HTTP %d wrapped: errors.Is(%v) = %v, want %v", code, target, got, want)
			}
		}
	}
	if errors.Is(&StatusError{Code: http.StatusUnauthorized}, errors.New("unauthorized")) {
		t.Error("errors.Is matched a sentinel that is not httpclient's")
	}
}

func TestReturnedStatusErrorsMatchHTTPClient(t *testing.T) {
	sentinels := []error{httpclient.ErrUnauthorized, httpclient.ErrForbidden, httpclient.ErrRateLimited, httpclient.ErrServerError}
	for _, code := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(code)
		}))
		pmsErr := newTestClient(t, srv, WithMaxAttempts(1)).Get(t.Context(), "/x", nil)
		_, tvErr := mustTV(t, masked.NewSecret("t"), WithTVBaseURL(srv.URL)).SharedServers(t.Context(), "m")
		srv.Close()
		for client, err := range map[string]error{"Get": pmsErr, "SharedServers": tvErr} {
			if se, ok := errors.AsType[*StatusError](err); !ok || se.Code != code {
				t.Errorf("%s on HTTP %d = %v, want a *StatusError with that code", client, code, err)
				continue
			}
			for _, target := range sentinels {
				want := errors.Is(httpclient.NewStatusError(code, 0), target)
				if got := errors.Is(err, target); got != want {
					t.Errorf("%s on HTTP %d: errors.Is(%v) = %v, want %v", client, code, target, got, want)
				}
			}
		}
	}
}

func TestResolvePathRejectsGarbage(t *testing.T) {
	c, err := New("http://plex:32400", masked.NewSecret("tok"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.resolvePath(http.MethodGet, "http://[::1]:namedport"); err == nil {
		t.Error("unparseable path accepted")
	}
	if err := c.Get(t.Context(), "http://[::1]:namedport", nil); err == nil {
		t.Error("Get with unparseable path succeeded")
	}
}

func TestCountSectionItemsRejectsBadSection(t *testing.T) {
	c, err := New("http://plex:32400", masked.NewSecret("tok"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.CountSectionItems(t.Context(), "not-a-key", 0); err == nil {
		t.Error("non-numeric section key accepted")
	}
}

func TestWithTVHTTPClientOption(t *testing.T) {
	hc := &http.Client{Timeout: time.Minute}
	tv := mustTV(t, masked.NewSecret("tok"), WithTVHTTPClient(hc))
	if tv.httpClient == hc || tv.timeout != time.Minute || hc.Timeout != time.Minute || hc.Transport != nil || hc.CheckRedirect != nil {
		t.Error("WithTVHTTPClient did not install a copy of the client")
	}
}

func TestSharedServersTransportError(t *testing.T) {
	tv := mustTV(t, masked.NewSecret("tok"), WithTVBaseURL("http://127.0.0.1:1"))
	if _, err := tv.SharedServers(t.Context(), "m"); err == nil {
		t.Error("nil error for unreachable plex.tv")
	}
}

func TestSharedServersMalformedXML(t *testing.T) {
	const route = "plexapi: plex.tv GET " + sharedServersRoute + ": parsing XML: "
	tests := []struct {
		name, body, want string
		cause            error
	}{
		{
			name: "cut document", body: "<MediaContainer>\n<SharedServer",
			want: route + "malformed document at line 2",
		},
		{
			name: "wrong root", body: "<Other/>",
			want:  route + "the document is not a shared_servers answer",
			cause: xml.UnmarshalError("expected element type <MediaContainer> but have <Other>"),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(tt.body))
			}))
			defer srv.Close()
			_, err := mustTV(t, masked.NewSecret("t"), WithTVBaseURL(srv.URL)).SharedServers(t.Context(), "m")
			if err == nil || err.Error() != tt.want {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
			if tt.cause != nil && !errors.Is(err, tt.cause) {
				t.Errorf("errors.Is(%v, %#v) = false, want the parse error reachable", err, tt.cause)
			}
			if errors.Unwrap(err) != nil {
				t.Errorf("Unwrap(%v) hands the parse error's text to a caller", err)
			}
		})
	}
}

// OwnPart, OwnNumber and OwnTagged are parts of a type that an app hands to Get.
type (
	OwnPart   struct{}
	OwnNumber int
	OwnTagged struct {
		N int `json:"n"`
	}
)

// A decode error names the field of an app's own type, also after fields that JSON never fills.
func TestADecodeErrorNamesTheFieldOfAnOwnType(t *testing.T) {
	type own struct {
		_       int
		Skipped int `json:"-"`
		*OwnPart
		OwnNumber
		OwnTagged `json:"tagged"`
		Plain     int
		Last      int `json:"last"`
	}
	for body, want := range map[string]string{
		`{"tagged":{"n":"x1"}}`: "tagged.n",
		`{"OwnNumber":"x1"}`:    "OwnNumber",
		`{"Plain":"x1"}`:        "Plain",
		`{"last":"x1"}`:         "last",
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }))
		t.Cleanup(srv.Close)
		err := newTestClient(t, srv, WithMaxAttempts(1)).Get(t.Context(), "/x", new(own))
		if ute, ok := errors.AsType[*json.UnmarshalTypeError](err); !ok || ute.Field != want {
			t.Errorf("%s: err = %v, want one that names the field %q", body, err, want)
		}
	}
}

// TestAnswerDecodeErrorsKeepTheirMatch pins what a decode error keeps once its
// answer text is gone: the *json.UnmarshalTypeError with its kind word, type,
// struct and field path, and the strconv sentinel a failed parse carried.
func TestAnswerDecodeErrorsKeepTheirMatch(t *testing.T) {
	tests := []struct {
		name, body   string
		target       func() any
		wantType     reflect.Type
		wantValue    string
		wantField    string
		wantStruct   string
		wantSentinel error
	}{
		{
			name: "FlexInt string", body: `{"viewCount":"x1"}`, target: func() any { return new(Item) },
			wantType: reflect.TypeFor[FlexInt](), wantValue: "string", wantSentinel: strconv.ErrSyntax,
		},
		{
			name: "FlexInt float", body: `{"viewCount":1.5}`, target: func() any { return new(Item) },
			wantType: reflect.TypeFor[FlexInt](), wantValue: "number", wantSentinel: strconv.ErrSyntax,
		},
		{
			name: "FlexInt64 overflow", body: `{"lastViewedAt":"9223372036854775808"}`,
			target:   func() any { return new(Item) },
			wantType: reflect.TypeFor[FlexInt64](), wantValue: "string", wantSentinel: strconv.ErrRange,
		},
		{
			name: "FlexInt object", body: `{"viewCount":{}}`, target: func() any { return new(Item) },
			wantType: reflect.TypeFor[FlexInt](), wantValue: "object",
		},
		{
			name: "field of the root type", body: `{"ratingKey":[]}`, target: func() any { return new(Item) },
			wantType: reflect.TypeFor[string](), wantValue: "array",
			wantField: "ratingKey", wantStruct: "Item",
		},
		{
			name: "integer map key", body: `{"x1":1}`, target: func() any { return new(map[int]int) },
			wantType: reflect.TypeFor[int](), wantValue: "number", wantField: "{key}",
		},
		{
			name: "map key under a struct field", body: `{"m":{"x1":{"n":"x2"}}}`,
			target: func() any {
				return new(struct {
					M map[string]struct {
						N int `json:"n"`
					} `json:"m"`
				})
			},
			wantType: reflect.TypeFor[int](), wantValue: "string", wantField: "m.{key}.n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			target := tt.target()
			raw := json.Unmarshal([]byte(tt.body), target)
			decoded, ok := raw.(*json.UnmarshalTypeError)
			if !ok {
				t.Fatalf("json.Unmarshal returned %T, want a *json.UnmarshalTypeError", raw)
			}
			err := answerSafe(decoded, target)
			ute, ok := errors.AsType[*json.UnmarshalTypeError](err)
			if !ok {
				t.Fatalf("err = %v, want a *json.UnmarshalTypeError", err)
			}
			if ute.Type != tt.wantType || ute.Value != tt.wantValue || ute.Field != tt.wantField {
				t.Errorf("got Type %v Value %q Field %q, want %v %q %q",
					ute.Type, ute.Value, ute.Field, tt.wantType, tt.wantValue, tt.wantField)
			}
			if ute.Struct != tt.wantStruct {
				t.Errorf("got Struct %q, want %q", ute.Struct, tt.wantStruct)
			}
			if tt.wantSentinel != nil && !errors.Is(err, tt.wantSentinel) {
				t.Errorf("errors.Is(%v, %v) = false", err, tt.wantSentinel)
			}
			if strings.Contains(err.Error(), "x1") || strings.Contains(err.Error(), "x2") {
				t.Errorf("Error() = %q renders the answer's text", err)
			}
		})
	}
	t.Run("a type's own error renders none of its strings", func(t *testing.T) {
		const answer = "x1"
		raw := &json.UnmarshalTypeError{
			Value:  answer,
			Type:   reflect.TypeFor[FlexInt](),
			Struct: answer,
			Field:  answer,
		}
		err := answerSafe(raw, new(Item))
		ute, ok := errors.AsType[*json.UnmarshalTypeError](err)
		if !ok {
			t.Fatalf("err = %v, want a *json.UnmarshalTypeError", err)
		}
		if ute.Value != "" || ute.Struct != "" || ute.Field != "{key}" {
			t.Errorf("got Value %q Struct %q Field %q, want %q %q %q",
				ute.Value, ute.Struct, ute.Field, "", "", "{key}")
		}
		if strings.Contains(err.Error(), answer) {
			t.Errorf("Error() = %q renders the answer's text", err)
		}
	})
	t.Run("a type and a path the target does not have", func(t *testing.T) {
		type stranger struct{}
		err := answerSafe(&json.UnmarshalTypeError{
			Value: jsonKindNumber,
			Type:  reflect.TypeFor[stranger](),
			Field: "ratingKey.x1",
		}, new(Item))
		ute, ok := errors.AsType[*json.UnmarshalTypeError](err)
		if !ok {
			t.Fatalf("err = %v, want a *json.UnmarshalTypeError", err)
		}
		if ute.Type != reflect.TypeFor[Item]() || ute.Field != "ratingKey.{key}" {
			t.Errorf("got Type %v Field %q, want the target's own type and %q", ute.Type, ute.Field, "ratingKey.{key}")
		}
	})
	t.Run("a fold variant of a declared field renders the declaration", func(t *testing.T) {
		const foldVariant = "rating\u212Aey" // U+212A folds to the k of the ratingKey tag
		raw := &json.UnmarshalTypeError{
			Value: jsonKindArray,
			Type:  reflect.TypeFor[string](),
			Field: foldVariant,
		}
		err := answerSafe(raw, new(Item))
		ute, ok := errors.AsType[*json.UnmarshalTypeError](err)
		if !ok {
			t.Fatalf("err = %v, want a *json.UnmarshalTypeError", err)
		}
		if ute.Field != "ratingKey" {
			t.Errorf("got Field %q, want the declared tag %q byte for byte", ute.Field, "ratingKey")
		}
		for _, r := range renderings(err) {
			if strings.Contains(r, "\u212A") {
				t.Errorf("%q renders the bytes the answer matched the tag with", r)
			}
		}
	})
	t.Run("an answer's integer never reaches the offset", func(t *testing.T) {
		const answerInteger = 4000000112233445
		raw := &json.UnmarshalTypeError{
			Value:  jsonKindString,
			Type:   reflect.TypeFor[FlexInt](),
			Offset: answerInteger,
		}
		err := answerSafe(raw, new(Item))
		ute, ok := errors.AsType[*json.UnmarshalTypeError](err)
		if !ok {
			t.Fatalf("err = %v, want a *json.UnmarshalTypeError", err)
		}
		if ute.Offset != 0 {
			t.Errorf("got Offset %d, want 0", ute.Offset)
		}
		for _, r := range renderings(err) {
			if strings.Contains(r, strconv.Itoa(answerInteger)) {
				t.Errorf("%q renders the integer the answer sent", r)
			}
		}
	})
	t.Run("a syntax error carries no offset", func(t *testing.T) {
		const answerInteger = 4000000112233446
		raw, ok := errors.AsType[*json.SyntaxError](json.Unmarshal([]byte(`{"a":x}`), new(Item)))
		if !ok {
			t.Fatal("json.Unmarshal returned no *json.SyntaxError")
		}
		raw.Offset = answerInteger
		err := decodeFailure(http.MethodGet, "/x", raw, new(Item))
		se, ok := errors.AsType[*json.SyntaxError](err)
		if !ok {
			t.Fatalf("err = %v, want a *json.SyntaxError", err)
		}
		if se.Offset != 0 {
			t.Errorf("got Offset %d, want 0", se.Offset)
		}
		if raw.Offset != answerInteger {
			t.Errorf("decodeFailure wrote %d over the Offset of the error it was handed", raw.Offset)
		}
		for _, r := range renderings(err) {
			if strings.Contains(r, strconv.Itoa(answerInteger)) {
				t.Errorf("%q renders the integer the answer sent", r)
			}
		}
	})
	t.Run("a nil target names the caller's mistake", func(t *testing.T) {
		raw := json.Unmarshal([]byte(`{"ratingKey":"1"}`), (*Item)(nil))
		if _, ok := raw.(*json.InvalidUnmarshalError); !ok {
			t.Fatalf("json.Unmarshal returned %T, want a *json.InvalidUnmarshalError", raw)
		}
		err := decodeFailure(http.MethodGet, "/x", raw, (*Item)(nil))
		if !strings.Contains(err.Error(), raw.Error()) {
			t.Errorf("err = %q, want it to render %q", err, raw)
		}
	})
	t.Run("syntax error renders", func(t *testing.T) {
		raw := json.Unmarshal([]byte(`{"a":x}`), new(Item))
		err := decodeFailure(http.MethodGet, "/x", raw, new(Item))
		if !strings.Contains(err.Error(), raw.Error()) {
			t.Errorf("err = %q, want it to render the *json.SyntaxError %q", err, raw)
		}
	})
	t.Run("an error wrapping a bounded type answers the category", func(t *testing.T) {
		for _, raw := range []error{
			json.Unmarshal([]byte(`{"a":x}`), new(Item)),
			json.Unmarshal([]byte(`{"viewCount":"x1"}`), new(Item)),
		} {
			err := decodeFailure(http.MethodGet, "/x", fmt.Errorf("embedded payload %q: %w", "x1", raw), new(Item))
			if strings.Contains(err.Error(), "x1") {
				t.Errorf("err = %q renders the wrapper's text", err)
			}
			if !errors.Is(err, raw) {
				t.Errorf("errors.Is no longer reaches %v under %v", raw, err)
			}
		}
	})
}

// TestNoJSONErrorNamesTheCause holds that the error for an answer that is no
// JSON says what to check, and quotes no more of it than its first bad byte.
func TestNoJSONErrorNamesTheCause(t *testing.T) {
	for name, body := range map[string]string{
		"a sign-in page": "<html><body>Sign in as s3cr3t</body></html>",
		"plain text":     "s3cr3t is up",
		"a bracket":      "[error] s3cr3t is down",
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(body))
			}))
			defer srv.Close()
			_, err := newTestClient(t, srv).Identity(t.Context())
			if cause, ok := errors.AsType[*json.SyntaxError](err); !ok || cause.Offset != 0 {
				t.Fatalf("err = %v, want it to wrap a *json.SyntaxError with no offset", err)
			}
			if ua, ok := errors.AsType[*UnknownAnswerError](err); !ok || ua.Code != http.StatusOK || ua.IsTransient() || httpclient.IsTransient(err) {
				t.Errorf("err = %#v, want an *UnknownAnswerError with code 200 that is not transient", err)
			}
			if msg := err.Error(); !strings.Contains(msg, "base URL") || !strings.Contains(msg, "proxy") || strings.Contains(msg, "s3cr3t") {
				t.Errorf("err = %q, want it to name the base URL, the proxy and none of the answer's text", msg)
			}
		})
	}
	t.Run("a JSON answer that breaks later", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("\n{\"MediaContainer\":{\"size\":1,}}"))
		}))
		defer srv.Close()
		_, err := newTestClient(t, srv).Identity(t.Context())
		if _, ok := errors.AsType[*json.SyntaxError](err); !ok || IsUnknownAnswer(err) {
			t.Errorf("err = %v, want a *json.SyntaxError that is no unknown answer: Plex itself can have sent it", err)
		}
	})
	t.Run("a field's own syntax error in a JSON answer", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"MediaContainer":{"field":"x"}}`))
		}))
		defer srv.Close()
		var out MC[struct {
			Field syntaxErrorField `json:"field"`
		}]
		err := newTestClient(t, srv).GetInto(t.Context(), "/x", &out)
		if _, ok := errors.AsType[*json.SyntaxError](err); !ok {
			t.Fatalf("err = %v, want a *json.SyntaxError", err)
		}
		if strings.Contains(err.Error(), "base URL") || IsUnknownAnswer(err) {
			t.Errorf("err = %q, want no word on the base URL and no unknown answer: the answer is JSON", err)
		}
	})
}

// TestAnotherJSONValueIsNoAnswerOfPlex: a JSON value that is no object carries no
// envelope, as {} carries none, and a wrong value inside one is a decode error.
func TestAnotherJSONValueIsNoAnswerOfPlex(t *testing.T) {
	for body, unknown := range map[string]bool{
		`[]`: true, `"ok"`: true, `200`: true, `true`: true, `{}`: true,
		`{"MediaContainer":[]}`: false, `{"MediaContainer":{"Directory":{}}}`: false,
	} {
		t.Run(body, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(body))
			}))
			defer srv.Close()
			_, err := newTestClient(t, srv).Sections(t.Context())
			if err == nil || IsUnknownAnswer(err) != unknown {
				t.Fatalf("Sections = %v, want an error that is an unknown answer: %v", err, unknown)
			}
			if _, refused := errors.AsType[*json.UnmarshalTypeError](err); refused != (body != `{}`) {
				t.Errorf("err = %v, want the decoder's *json.UnmarshalTypeError below it: %v", err, body != `{}`)
			}
		})
	}
}

// secondsField is a caller-owned field type that hands on the decoder's error.
type secondsField int64

func (s *secondsField) UnmarshalJSON(b []byte) error {
	var v int64
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*s = secondsField(v)
	return nil
}

// TestAFieldsOwnRefusalInsideTheEnvelopeIsNoUnknownAnswer: Plex sent its envelope, so a
// value that the caller's type refuses is a decode error.
func TestAFieldsOwnRefusalInsideTheEnvelopeIsNoUnknownAnswer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"MediaContainer":{"size":1,"Metadata":[{"title":"a","addedAt":"x"}]}}`))
	}))
	defer srv.Close()
	type row struct {
		AddedAt secondsField `json:"addedAt"`
	}
	var out MC[struct{ Metadata []row }]
	if err := newTestClient(t, srv).GetInto(t.Context(), "/x", &out); err == nil || IsUnknownAnswer(err) {
		t.Errorf("GetInto = %v, want a decode error that is no unknown answer", err)
	}
}

// syntaxErrorField is a caller-owned field type that returns the syntax error
// of the text inside its string.
type syntaxErrorField struct{}

func (*syntaxErrorField) UnmarshalJSON(b []byte) error {
	var text string
	if err := json.Unmarshal(b, &text); err != nil {
		return err
	}
	return json.Unmarshal([]byte(text), new(any))
}

func TestSharedServersOversizedBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(make([]byte, DefaultMaxBodyBytes+10))
	}))
	defer srv.Close()
	_, err := mustTV(t, masked.NewSecret("t"), WithTVBaseURL(srv.URL)).SharedServers(t.Context(), "m")
	if err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Errorf("err = %v, want too-large rejection", err)
	}
	if err != nil && !strings.Contains(err.Error(), "GET "+sharedServersRoute) {
		t.Errorf("message %q does not name the call that blew the cap", err)
	}
}

// The two error types a listing read builds take their Path from the one
// chokepoint every other error here uses, so no request's query can ride into
// a consumer's log store. What the route drops, which window the read stopped
// at, Read and Total carry instead. TestErrorPathsRenderNoCredential covers
// what a rendered error may hold.
func TestListingReadErrorsCarryTheRouteOnly(t *testing.T) {
	c, _ := newPageServer(t, func(Page) pageReply { return pageReply{keys: []int{1}, noTotal: true} })
	_, _, pageErr := c.SectionItemsPage(t.Context(), "2", MetadataTypeEpisode, Page{Size: 2})
	_, countErr := c.CountSectionItems(t.Context(), "2", MetadataTypeEpisode)
	_, walkErrs := collectItems(c.WalkSectionItems(t.Context(), "2", MetadataTypeEpisode, Page{Size: 2}))
	if len(walkErrs) != 1 {
		t.Fatalf("WalkSectionItems errors = %v, want exactly one", walkErrs)
	}
	for _, err := range []error{pageErr, countErr, walkErrs[0]} {
		ir, ok := errors.AsType[*IncompleteReadError](err)
		if !ok {
			t.Errorf("err = %v (%T), want *IncompleteReadError", err, err)
			continue
		}
		if ir.Path != "/library/sections/2/all" {
			t.Errorf("Path = %q, want the route with no query on it", ir.Path)
		}
	}
}

type inputRefusal struct {
	name string
	want string
	call func() error
}

func firstErr[T any](seq iter.Seq2[T, error]) error {
	for _, err := range seq {
		if err != nil {
			return err
		}
	}
	return nil
}

func inputRefusals(t *testing.T) []inputRefusal {
	t.Helper()
	c, err := New("http://plex:32400", masked.NewSecret("tok"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	newErr := func(base string, opts ...Option) func() error {
		return func() error { _, err := New(base, masked.NewSecret("tok"), opts...); return err }
	}
	const key = "invalid rating key: a rating key must be a canonical decimal integer"
	return []inputRefusal{
		{"New address", "invalid Plex server URL: httpclient: not a base address: its host has to be a name or an IP address", newErr("http://:32400")},
		{"New CA pin", "pinning Plex CA: httpclient: no PEM-encoded certificates found", newErr("https://plex", WithCACertPEM(nil))},
		{"New CA pin with a caller's client", "WithCACertPEM cannot be combined with WithHTTPClient, whose client brings its own transport", newErr("https://plex", WithCACertPEM([]byte("pem")), WithHTTPClient(&http.Client{}))},
		{"New proxy with a caller's client", "WithProxy cannot be combined with WithHTTPClient, whose client brings its own transport", newErr("http://plex", WithProxy(http.ProxyFromEnvironment), WithHTTPClient(&http.Client{}))},
		{"NewTV proxy with a caller's client", "WithTVProxy cannot be combined with WithTVHTTPClient, whose client brings its own transport", func() error {
			_, err := NewTV(masked.NewSecret("tok"), WithTVProxy(http.ProxyFromEnvironment), WithTVHTTPClient(&http.Client{}))
			return err
		}},
		{"Get unparsable path", "GET: the request path does not parse as a URL reference", func() error { return c.Get(ctx, "/%zz", nil) }},
		{"Get absolute path", "GET: the request path must be relative to the configured server", func() error { return c.Get(ctx, "//evil/x", nil) }},
		{"Get empty path", "GET: empty request path; a zero Path or ListPath addresses nothing, so nothing was sent: build the path with a path builder or RawPath", func() error { return c.Get(ctx, "", nil) }},
		{"FetchMetadata root", "GET /: request path addresses nothing; it resolves to the server root, whose answer holds no rows, so nothing was sent: build the path with a path builder or RawPath, and read the root through Client.Identity", func() error { _, err := c.FetchMetadata[Item](ctx, RawPath("/")); return err }},
		{"Validate", key, func() error { return RatingKey("007").Validate() }},
		{"Metadata", key, func() error { _, err := c.Metadata(ctx, "abc"); return err }},
		{"ItemsByGUID empty", "GET /library/all: invalid GUID for a library search: an empty GUID names nothing to match", func() error { _, err := c.ItemsByGUID(ctx, ""); return err }},
		{"ShowForEpisodeGUID empty", "GET /library/all: invalid GUID for a library search: an empty GUID names nothing to match", func() error { _, err := c.ShowForEpisodeGUID(ctx, ""); return err }},
		{"UpdatedSincePath type", "invalid metadata type 2 for an updated-since listing", func() error { _, err := UpdatedSincePath("1", 2, 0); return err }},
		{"UpdatedSincePath bound", "invalid updated-since bound -1", func() error { _, err := UpdatedSincePath("1", MetadataTypeMovie, -1); return err }},
		{"UpdatedSince size", "invalid page size 0 for /library/sections/1/all", func() error { return firstErr(c.UpdatedSince(ctx, "1", MetadataTypeMovie, 0, 0)) }},
		{"SectionItemsPagePath page", "invalid page: start -1, size 10", func() error { _, err := SectionItemsPagePath("1", 0, Page{Start: -1, Size: 10}); return err }},
		{"HistoryPagePath page", "invalid page: start 0, size 0", func() error { _, err := HistoryPagePath(0, Page{}); return err }},
		{"WalkSectionItems page", "invalid page: start 0, size 0 for /library/sections/1/all", func() error { return firstErr(c.WalkSectionItems(ctx, "1", 0, Page{})) }},
	}
}

// TestInputRefusalsAreInputErrors pins that every refusal of a caller's
// argument is an *InputError, never transient nor a config fault, and that the
// type left each message's text as it was.
func TestInputRefusalsAreInputErrors(t *testing.T) {
	for _, tc := range inputRefusals(t) {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.call()
			if err == nil {
				t.Fatal("err = nil, want a refusal")
			}
			if _, ok := errors.AsType[*InputError](err); !ok || !IsInputError(err) {
				t.Errorf("err = %T %v, want an *InputError", err, err)
			}
			if got := err.Error(); got != "plexapi: "+tc.want {
				t.Errorf("message = %q, want plexapi: %s", got, tc.want)
			}
			if httpclient.IsTransient(err) || IsConfigError(err) || IsUnknownAnswer(err) {
				t.Errorf("err = %v reports transient, a config fault or an unknown answer", err)
			}
		})
	}
	t.Run("CA pin wraps its cause", func(t *testing.T) {
		_, err := New("https://plex", masked.NewSecret("tok"), WithCACertPEM([]byte("not a pem")))
		if !errors.Is(err, httpclient.ErrNoCertsInPEM) {
			t.Errorf("err = %v, want it to wrap httpclient.ErrNoCertsInPEM", err)
		}
	})
	t.Run("zero value", func(t *testing.T) {
		var e InputError
		if e.Error() == "" || e.Unwrap() != nil || e.IsTransient() {
			t.Errorf("zero InputError = %q, unwrap %v, transient %v", e.Error(), e.Unwrap(), e.IsTransient())
		}
	})
}
