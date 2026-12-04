package plexapi

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cplieger/go/httpclient"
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
	c, err := New("http://plex:32400", "tok")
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

// retryableByStatusRule is the status rule as the defining RFCs (9110, 6585,
// 2295, 5842, 2774) define the codes: 408 and 429 ask for a later retry, and a
// 5xx may succeed on one except those that repeat (501 Not Implemented, 505
// HTTP Version Not Supported, 506 Variant Also Negotiates, 508 Loop Detected,
// 510 Not Extended, 511 Network Authentication Required).
func retryableByStatusRule(code int) bool {
	switch code {
	case 408, 429:
		return true
	case 501, 505, 506, 508, 510, 511:
		return false
	}
	return code >= 500 && code <= 599
}

func TestStatusErrorTransient(t *testing.T) {
	for code := 100; code <= 699; code++ {
		want := retryableByStatusRule(code)
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			e := &StatusError{Method: http.MethodGet, Path: "/x", Code: code}
			if got := e.IsTransient(); got != want {
				t.Errorf("IsTransient() = %v, want %v", got, want)
			}
			if got := httpclient.IsTransient(fmt.Errorf("wrapped: %w", e)); got != want {
				t.Errorf("httpclient.IsTransient(StatusError %d) = %v, want %v", code, got, want)
			}
		})
	}
}

func TestResolvePathRejectsGarbage(t *testing.T) {
	c, err := New("http://plex:32400", "tok")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.resolvePath("http://[::1]:namedport"); err == nil {
		t.Error("unparseable path accepted")
	}
	if err := c.Get(t.Context(), "http://[::1]:namedport", nil); err == nil {
		t.Error("Get with unparseable path succeeded")
	}
}

func TestCountSectionItemsRejectsBadSection(t *testing.T) {
	c, err := New("http://plex:32400", "tok")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.CountSectionItems(t.Context(), "not-a-key", 0); err == nil {
		t.Error("non-numeric section key accepted")
	}
}

func TestWithTVHTTPClientOption(t *testing.T) {
	hc := &http.Client{}
	tv := NewTV("tok", WithTVHTTPClient(hc))
	if tv.httpClient != hc {
		t.Error("WithTVHTTPClient did not install the client")
	}
}

func TestSharedServersTransportError(t *testing.T) {
	tv := NewTV("tok", WithTVBaseURL("http://127.0.0.1:1"))
	if _, err := tv.SharedServers(t.Context(), "m"); err == nil {
		t.Error("nil error for unreachable plex.tv")
	}
}

func TestSharedServersMalformedXML(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("<MediaContainer><SharedServer"))
	}))
	defer srv.Close()
	if _, err := NewTV("t", WithTVBaseURL(srv.URL)).SharedServers(t.Context(), "m"); err == nil {
		t.Error("nil error for malformed XML")
	}
}

func TestSharedServersOversizedBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(make([]byte, DefaultMaxBodyBytes+10))
	}))
	defer srv.Close()
	_, err := NewTV("t", WithTVBaseURL(srv.URL)).SharedServers(t.Context(), "m")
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
	_, walkErrs := collectItems(c.WalkSectionItems(t.Context(), "2", MetadataTypeEpisode, Page{Size: 2}, nil))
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
