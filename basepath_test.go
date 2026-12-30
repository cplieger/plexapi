package plexapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/core/masked"
)

// prefixHost is one host holding two backends: Plex under prefix and another
// origin at every other path. It records each Plex request's target with the
// prefix cut, and each request the other origin got. The prefix is matched on
// the raw request target, so an escaped prefix matches only as sent.
func prefixHost(t *testing.T, prefix string) (srv *httptest.Server, plex, other *[]string) {
	t.Helper()
	var plexSeen, otherSeen []string
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rest, ok := strings.CutPrefix(r.RequestURI, prefix)
		if !ok || (rest != "" && rest[0] != '/' && rest[0] != '?') {
			otherSeen = append(otherSeen, r.Method+" "+r.RequestURI)
			http.NotFound(w, r)
			return
		}
		plexSeen = append(plexSeen, r.Method+" "+rest)
		w.Header().Set(plexProtocolHeader, "1.0")
		_, _ = w.Write([]byte(`{"MediaContainer":{"size":0,"totalSize":0}}`))
	}))
	t.Cleanup(srv.Close)
	return srv, &plexSeen, &otherSeen
}

// callEveryRoute sends one call through every public request method. Errors
// are ignored: an answer holding no rows is refused by some reads, and only the
// request each one sent is under test.
func callEveryRoute(ctx context.Context, c *Client) {
	var into MC[struct{}]
	calls := []func() error{
		func() error { _, err := c.Sections(ctx); return err },
		func() error { _, err := c.SectionItems(ctx, "1"); return err },
		func() error { _, _, err := c.SectionItemsPage(ctx, "1", 1, Page{Size: 10}); return err },
		func() error { _, err := c.RecentlyAdded(ctx, "1", 1, 1700000000); return err },
		func() error { _, err := c.Metadata(ctx, "7"); return err },
		func() error { return c.RefreshMetadata(ctx, "7") },
		func() error { _, err := c.Children(ctx, "7"); return err },
		func() error { _, err := c.AllLeaves(ctx, "7"); return err },
		func() error { _, err := c.ItemsByGUID(ctx, "plex://movie/abc"); return err },
		func() error { _, err := c.ItemsByFile(ctx, "1", 1, "/media/a b.mkv"); return err },
		func() error { _, err := c.ShowForEpisodeGUID(ctx, "plex://episode/abc"); return err },
		func() error { _, err := c.CountSectionItems(ctx, "1", 1); return err },
		func() error { _, err := c.Identity(ctx); return err },
		func() error { _, err := c.Accounts(ctx); return err },
		func() error { _, err := c.AdminAccount(ctx); return err },
		func() error { _, err := c.Providers(ctx); return err },
		func() error { _, err := c.StatisticsResources(ctx, 6); return err },
		func() error { _, err := c.StatisticsBandwidth(ctx, 6); return err },
		func() error { _, err := c.Activities(ctx); return err },
		func() error { _, err := c.UpdateStatus(ctx); return err },
		func() error { _, err := c.Sessions(ctx); return err },
		func() error { _, err := c.History(ctx, 1700000000); return err },
		func() error { return c.SetAudioStream(ctx, StreamSelection{PartID: 10, StreamID: 100}) },
		func() error { return c.SetSubtitleStream(ctx, StreamSelection{PartID: 10, StreamID: 200}) },
		func() error { return c.DisableSubtitles(ctx, 10) },
		func() error { _, err := c.FetchMetadata[Item](ctx, SessionsPath()); return err },
		func() error { _, err := c.FetchMetadataByKey[Item](ctx, "7"); return err },
		func() error {
			_, err := c.FetchMetadataList[Item](ctx, RawListPath("/library/sections/1/all"))
			return err
		},
		func() error { _, err := c.FetchDirectory[Section](ctx, SectionsPath()); return err },
		func() error { return c.Get(ctx, "/library/sections/a%2Fb/all?type=1", nil) },
		func() error { return c.Get(ctx, "/../../library/sections", nil) },
		func() error { return c.GetInto(ctx, "/:/prefs", &into) },
		func() error { _, err := c.ForToken(masked.NewSecret("other")).Sessions(ctx); return err },
	}
	for _, call := range calls {
		_ = call()
	}
	for _, err := range c.WalkSectionItems(ctx, "1", 1, Page{Size: 10}) {
		_ = err
		break
	}
	for _, err := range c.UpdatedSince(ctx, "1", 1, 1700000000, 10) {
		_ = err
		break
	}
	for _, err := range c.WalkHistory(ctx, 1700000000, Page{Size: 10}) {
		_ = err
		break
	}
}

func driveHost(t *testing.T, prefix, basePath string) (plex, other []string) {
	t.Helper()
	srv, plexSeen, otherSeen := prefixHost(t, prefix)
	c, err := New(srv.URL+basePath, masked.NewSecret("test-token"), WithMaxAttempts(1))
	if err != nil {
		t.Fatal(err)
	}
	callEveryRoute(t.Context(), c)
	return *plexSeen, *otherSeen
}

// TestBasePathPrefixesEveryRoute pins that a path on the base URL prefixes
// every request: each public method sends, under the prefix, the request a
// client at the server root sends, and nothing reaches the origin at the root.
func TestBasePathPrefixesEveryRoute(t *testing.T) {
	want, _ := driveHost(t, "", "")
	for _, route := range []string{
		"GET /library/sections/a%2Fb/all?type=1",
		"GET /library/sections",
		"GET /:/prefs",
		"GET /",
	} {
		if !slices.Contains(want, route) {
			t.Fatalf("a client at the root sent no %q; it sent %q", route, want)
		}
	}

	for _, tc := range []struct{ name, prefix, base string }{
		{"root with trailing slash", "", "/"},
		{"prefix", "/plex", "/plex"},
		{"prefix with trailing slash", "/plex", "/plex/"},
		{"escaped space in prefix", "/pl%20ex", "/pl%20ex"},
		{"prefix that begins with web", "/webplex", "/webplex"},
		{"Plex's own page", "", "/web/index.html#!/"},
		{"Plex's own page without a fragment", "", "/web/index.html"},
		{"Plex's own page without its file", "", "/web/#!/"},
		{"prefix called web", "/web", "/web"},
		{"prefix called web with trailing slash", "/web", "/web/"},
		{"the page of a show", "", "/web/index.html?made=up#!/server/0123456789abcdef/details?key=%2Flibrary%2Fmetadata%2F1&X-Plex-Token=made-up"},
		{"Plex's own page under a prefix", "/plex", "/plex/web/index.html#!/"},
		{"Plex's own page under a prefix called web", "/web", "/web/web/index.html#!/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, other := driveHost(t, tc.prefix, tc.base)
			if len(other) > 0 {
				t.Errorf("requests left the prefix %q: %q", tc.prefix, other)
			}
			if !slices.Equal(got, want) {
				t.Errorf("routes under %q = %q, want the root client's %q", tc.prefix, got, want)
			}
		})
	}
}

// TestBasePathKeepsRefusals pins that a prefixed client still refuses a path
// naming another origin and a row-returning read of the server root, and sends
// nothing for either.
func TestBasePathKeepsRefusals(t *testing.T) {
	srv, plex, other := prefixHost(t, "/plex")
	c, err := New(srv.URL+"/plex/", masked.NewSecret("test-token"), WithMaxAttempts(1))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"http://other.example/library", "//other.example/library"} {
		if err := c.Get(t.Context(), path, nil); !IsInputError(err) {
			t.Errorf("Get(%q) = %v, want an *InputError", path, err)
		}
	}
	for _, path := range []string{"/", ".", "../..", "/plex/.."} {
		if _, err := c.FetchMetadata[Item](t.Context(), RawPath(path)); !IsInputError(err) {
			t.Errorf("FetchMetadata(RawPath(%q)) = %v, want an *InputError", path, err)
		}
	}
	if len(*plex)+len(*other) > 0 {
		t.Errorf("refused paths sent requests: plex %q, other %q", *plex, *other)
	}
	for _, path := range []string{"/%2e%2e/x", "/library/..%2f..%2fx", "/a/.%2E"} {
		if err := c.Get(t.Context(), path, nil); !IsInputError(err) {
			t.Errorf("Get(%q) = %v, want an *InputError: a proxy that decodes it would leave /plex", path, err)
		}
	}
	if len(*plex) > 0 || len(*other) > 0 {
		t.Errorf("sent %q and %q, want nothing", *plex, *other)
	}
}
