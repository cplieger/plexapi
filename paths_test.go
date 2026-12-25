package plexapi

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cplieger/go/masked"
)

// TestPathBuilders pins the exact wire path each builder produces. The
// `>=` assertions are the wire contract: one literal `>`, never doubled
// and never URL-encoded (Plex silently ignores a malformed operator and
// returns the unfiltered set).
func TestPathBuilders(t *testing.T) {
	tests := []struct {
		name    string
		build   func() (string, error)
		want    string
		wantErr bool
	}{
		{
			name: "sessions", build: func() (string, error) { return SessionsPath().String(), nil },
			want: "/status/sessions",
		},
		{
			name: "sections", build: func() (string, error) { return SectionsPath().String(), nil },
			want: "/library/sections",
		},
		{
			name: "history", build: func() (string, error) { return HistoryPath(1700000000).String(), nil },
			want: "/status/sessions/history/all?sort=viewedAt:desc&viewedAt>=1700000000",
		},
		{
			name: "section items", build: func() (string, error) { p, err := SectionItemsPath("2"); return p.String(), err },
			want: "/library/sections/2/all",
		},
		{
			name: "section items invalid key", build: func() (string, error) { p, err := SectionItemsPath("2; DROP"); return p.String(), err },
			wantErr: true,
		},
		{
			name: "recently added", build: func() (string, error) { p, err := RecentlyAddedPath("5", 4, 1700000000); return p.String(), err },
			want: "/library/sections/5/all?type=4&sort=addedAt:desc&addedAt>=1700000000&includeGuids=1",
		},
		{
			name: "recently added invalid key", build: func() (string, error) { p, err := RecentlyAddedPath("abc", 4, 0); return p.String(), err },
			wantErr: true,
		},
		{
			name: "metadata", build: func() (string, error) { p, err := metadataPath("42"); return p.String(), err },
			want: "/library/metadata/42",
		},
		{
			name: "metadata invalid key", build: func() (string, error) { p, err := metadataPath("../etc"); return p.String(), err },
			wantErr: true,
		},
		{
			name: "children", build: func() (string, error) { p, err := ChildrenPath("7"); return p.String(), err },
			want: "/library/metadata/7/children",
		},
		{
			name: "children invalid key", build: func() (string, error) { p, err := ChildrenPath("x"); return p.String(), err },
			wantErr: true,
		},
		{
			name: "all leaves", build: func() (string, error) { p, err := AllLeavesPath("7"); return p.String(), err },
			want: "/library/metadata/7/allLeaves",
		},
		{
			name: "all leaves invalid key", build: func() (string, error) { p, err := AllLeavesPath(""); return p.String(), err },
			wantErr: true,
		},
		{
			name: "section items page typed", build: func() (string, error) {
				p, err := SectionItemsPagePath("2", 4, Page{Start: 500, Size: 250})
				return p.String(), err
			},
			want: "/library/sections/2/all?X-Plex-Container-Size=250&X-Plex-Container-Start=500&includeGuids=1&type=4",
		},
		{
			name: "section items page unfiltered", build: func() (string, error) {
				p, err := SectionItemsPagePath("2", 0, Page{Size: 500})
				return p.String(), err
			},
			want: "/library/sections/2/all?X-Plex-Container-Size=500&X-Plex-Container-Start=0&includeGuids=1",
		},
		{
			name: "section items page invalid key", build: func() (string, error) {
				p, err := SectionItemsPagePath("2/../1", 4, Page{Size: 500})
				return p.String(), err
			},
			wantErr: true,
		},
		{
			name: "history page", build: func() (string, error) {
				p, err := HistoryPagePath(1700000000, Page{Start: 250, Size: 250})
				return p.String(), err
			},
			want: "/status/sessions/history/all?sort=viewedAt:asc&viewedAt>=1700000000&X-Plex-Container-Start=250&X-Plex-Container-Size=250",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.build()
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr {
				if !strings.Contains(err.Error(), "invalid rating key") {
					t.Errorf("err = %v, want the invalid-rating-key wording", err)
				}
				return
			}
			if got != tt.want {
				t.Errorf("path = %q, want %q", got, tt.want)
			}
			if strings.Contains(got, ">>") {
				t.Errorf("path %q contains a doubled > operator; Plex silently ignores it", got)
			}
			if strings.Contains(got, "%3E") {
				t.Errorf("path %q URL-encodes the > operator; Plex silently ignores encoded operators", got)
			}
		})
	}
}

// TestBuilderCapClasses pins each builder's descriptor type: the
// compile-time contract binding an endpoint to its read-cap class.
func TestBuilderCapClasses(t *testing.T) {
	requirePath := func(Path) {}
	requireListPath := func(ListPath) {}

	requirePath(SessionsPath())
	requirePath(SectionsPath())
	requirePath(HistoryPath(0)) // deliberate: the general cap is the unfiltered-fallback tripwire

	items, err := SectionItemsPath("1")
	if err != nil {
		t.Fatal(err)
	}
	requireListPath(items)

	recent, err := RecentlyAddedPath("1", 4, 0)
	if err != nil {
		t.Fatal(err)
	}
	requireListPath(recent)

	updated, err := UpdatedSincePath("1", MetadataTypeEpisode, 0)
	if err != nil {
		t.Fatal(err)
	}
	requireListPath(updated)

	meta, err := metadataPath("1")
	if err != nil {
		t.Fatal(err)
	}
	requirePath(meta)

	children, err := ChildrenPath("1")
	if err != nil {
		t.Fatal(err)
	}
	requirePath(children)

	leaves, err := AllLeavesPath("1")
	if err != nil {
		t.Fatal(err)
	}
	requirePath(leaves)

	page, err := SectionItemsPagePath("1", 4, Page{Size: 500})
	if err != nil {
		t.Fatal(err)
	}
	requireListPath(page)

	history, err := HistoryPagePath(0, Page{Size: 500})
	if err != nil {
		t.Fatal(err)
	}
	requirePath(history) // the same tripwire as HistoryPath
}

func TestUpdatedSincePathValidates(t *testing.T) {
	t.Run("valid", func(t *testing.T) {
		got, err := UpdatedSincePath("3", MetadataTypeEpisode, 1792199733)
		if err != nil {
			t.Fatal(err)
		}
		if want := "/library/sections/3/all?type=4&sort=updatedAt:asc&updatedAt>=1792199733&includeGuids=1"; got.String() != want {
			t.Errorf("path = %q, want %q", got.String(), want)
		}
		movies, err := UpdatedSincePath("1", MetadataTypeMovie, 0)
		if err != nil {
			t.Fatal(err)
		}
		if want := "/library/sections/1/all?type=1&sort=updatedAt:asc&updatedAt>=0&includeGuids=1"; movies.String() != want {
			t.Errorf("path = %q, want %q", movies.String(), want)
		}
	})

	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_, _ = w.Write([]byte(`{"MediaContainer":{"totalSize":0,"Metadata":[]}}`))
	}))
	t.Cleanup(srv.Close)
	c := newTestClient(t, srv)

	tests := []struct {
		name         string
		section      RatingKey
		metadataType int
		since        int64
		wantErr      string
	}{
		{name: "empty section", section: "", metadataType: MetadataTypeEpisode, since: 0, wantErr: RatingKey("").Validate().Error()},
		{name: "path in section", section: "3/../1", metadataType: MetadataTypeEpisode, since: 0, wantErr: RatingKey("3/../1").Validate().Error()},
		{name: "query in section", section: "3?type=2", metadataType: MetadataTypeMovie, since: 0, wantErr: RatingKey("3?type=2").Validate().Error()},
		{name: "unfiltered type", section: "3", metadataType: 0, since: 0, wantErr: "metadata type 0"},
		{name: "show type", section: "3", metadataType: 2, since: 0, wantErr: "metadata type 2"},
		{name: "season type", section: "3", metadataType: 3, since: 0, wantErr: "metadata type 3"},
		{name: "negative type", section: "3", metadataType: -4, since: 0, wantErr: "metadata type -4"},
		{name: "negative bound", section: "3", metadataType: MetadataTypeEpisode, since: -1, wantErr: "bound -1"},
		{name: "min bound", section: "3", metadataType: MetadataTypeMovie, since: math.MinInt64, wantErr: "bound -9223372036854775808"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if p, err := UpdatedSincePath(tt.section, tt.metadataType, tt.since); err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("UpdatedSincePath = %q, %v, want an error naming %q", p.String(), err, tt.wantErr)
			}
			before := requests.Load()
			_, errs := collectItems(c.UpdatedSince(t.Context(), tt.section, tt.metadataType, tt.since, 10))
			if len(errs) != 1 || !strings.Contains(errs[0].Error(), tt.wantErr) {
				t.Errorf("UpdatedSince errors = %v, want one naming %q", errs, tt.wantErr)
			}
			if n := requests.Load() - before; n != 0 {
				t.Errorf("UpdatedSince sent %d requests, want none", n)
			}
		})
	}
}

func TestPagePathsRejectBadPage(t *testing.T) {
	for _, tc := range []struct {
		name string
		page Page
	}{
		{name: "negative start", page: Page{Start: -1, Size: 500}},
		{name: "zero size", page: Page{}},
		{name: "negative size", page: Page{Size: -5}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if p, err := SectionItemsPagePath("1", 4, tc.page); err == nil {
				t.Errorf("SectionItemsPagePath(%+v) = %q, want an error", tc.page, p.String())
			}
			if p, err := HistoryPagePath(0, tc.page); err == nil {
				t.Errorf("HistoryPagePath(%+v) = %q, want an error", tc.page, p.String())
			}
		})
	}
}

// consumerItem is a consumer-owned decode type (deliberately NOT Item).
type consumerItem struct {
	RatingKey string  `json:"ratingKey"`
	Index     FlexInt `json:"index"`
}

// consumerSection is a consumer-owned Directory decode type.
type consumerSection struct {
	Type string `json:"type"`
}

// TestFetchMetadataConsumerType pins the exported decode kernel: a
// consumer-owned type decodes through the Metadata envelope, composed with
// a path builder.
func TestFetchMetadataConsumerType(t *testing.T) {
	srv, seen := fixtureServer(t, map[string]string{
		"/status/sessions/history/all": `{"MediaContainer":{"Metadata":[
			{"ratingKey":"55","title":"Ep","index":"3"}]}}`,
	})
	c := newTestClient(t, srv)
	got, err := c.FetchMetadata[consumerItem](t.Context(), HistoryPath(1700000000))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].RatingKey != "55" || int(got[0].Index) != 3 {
		t.Errorf("FetchMetadata = %+v", got)
	}
	if !strings.Contains((*seen)[0], "viewedAt>=1700000000") {
		t.Errorf("request %q lacks the literal viewedAt>= filter", (*seen)[0])
	}
}

// TestFetchDirectoryConsumerType pins the Directory counterpart.
func TestFetchDirectoryConsumerType(t *testing.T) {
	srv, _ := fixtureServer(t, map[string]string{
		"/library/sections": `{"MediaContainer":{"Directory":[
			{"key":"1","type":"movie"},{"key":"2","type":"show"}]}}`,
	})
	c := newTestClient(t, srv)
	got, err := c.FetchDirectory[consumerSection](t.Context(), SectionsPath())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[1].Type != "show" {
		t.Errorf("FetchDirectory = %+v", got)
	}
}

// TestFetchCapClasses pins the cap split: FetchMetadata enforces the
// general cap while FetchMetadataList admits the same body under a raised
// list cap, for a hand-built descriptor as for a builder's, which is why the
// escape hatch has a list half.
func TestFetchCapClasses(t *testing.T) {
	payload := `{"MediaContainer":{"Metadata":[{"ratingKey":"1","title":"` + strings.Repeat("x", 200) + `"}]}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(payload))
	}))
	t.Cleanup(srv.Close)
	c := newTestClient(t, srv, WithMaxBodyBytes(16), WithMaxListBodyBytes(1<<20))

	list, err := SectionItemsPath("1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.FetchMetadata[consumerItem](t.Context(), RawPath(list.String())); err == nil {
		t.Error("FetchMetadata under a tiny general cap should overflow")
	}
	if _, err := c.FetchMetadataList[consumerItem](t.Context(), list); err != nil {
		t.Errorf("FetchMetadataList under the raised list cap: %v", err)
	}
	if _, err := c.FetchMetadataList[consumerItem](t.Context(), RawListPath(list.String())); err != nil {
		t.Errorf("RawListPath under the raised list cap: %v", err)
	}
}

// TestLibraryCallCapClasses pins the same split on the typed library calls: a
// section listing reads under the list cap and every other read under the
// general cap, so the cap a call decodes under follows its descriptor's type
// rather than the call site.
func TestLibraryCallCapClasses(t *testing.T) {
	payload := `{"MediaContainer":{"totalSize":1,"Metadata":[{"ratingKey":"1","title":"` +
		strings.Repeat("x", 200) + `"}]}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(payload))
	}))
	t.Cleanup(srv.Close)
	c := newTestClient(t, srv, WithMaxBodyBytes(16), WithMaxListBodyBytes(1<<20))

	listings := []struct {
		name string
		call func() error
	}{
		{name: "SectionItems", call: func() error { _, err := c.SectionItems(t.Context(), "1"); return err }},
		{name: "RecentlyAdded", call: func() error {
			_, err := c.RecentlyAdded(t.Context(), "1", MetadataTypeMovie, 0)
			return err
		}},
		{name: "SectionItemsPage", call: func() error {
			_, _, err := c.SectionItemsPage(t.Context(), "1", 0, Page{Size: 1})
			return err
		}},
	}
	for _, tc := range listings {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.call(); err != nil {
				t.Errorf("under the raised list cap: %v", err)
			}
		})
	}

	general := []struct {
		name string
		call func() error
	}{
		{name: "Children", call: func() error { _, err := c.Children(t.Context(), "1"); return err }},
		{name: "AllLeaves", call: func() error { _, err := c.AllLeaves(t.Context(), "1"); return err }},
		{name: "CountSectionItems", call: func() error {
			_, err := c.CountSectionItems(t.Context(), "1", 0)
			return err
		}},
		{name: "Metadata", call: func() error { _, err := c.Metadata(t.Context(), "1"); return err }},
		{name: "History", call: func() error { _, err := c.History(t.Context(), 0); return err }},
	}
	for _, tc := range general {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.call()
			if _, ok := errors.AsType[*ResponseTooLargeError](err); !ok {
				t.Errorf("err = %v (%T), want *ResponseTooLargeError under the tiny general cap", err, err)
			}
		})
	}
}

// TestBaseTransport pins the protocol-upgrade seam: the accessor returns an
// independent clone of the configured base transport, and returns nil when
// the caller supplied its own http.Client.
func TestBaseTransport(t *testing.T) {
	t.Run("nil for WithHTTPClient", func(t *testing.T) {
		c, err := New("http://plex:32400", masked.NewSecret("tok"), WithHTTPClient(&http.Client{}))
		if err != nil {
			t.Fatal(err)
		}
		if c.BaseTransport() != nil {
			t.Error("BaseTransport must be nil when the caller owns the transport")
		}
	})
	t.Run("clone carries header timeout and is independent", func(t *testing.T) {
		c, err := New("http://plex:32400", masked.NewSecret("tok"))
		if err != nil {
			t.Fatal(err)
		}
		if c.baseTransport.TLSClientConfig == nil {
			c.baseTransport.TLSClientConfig = &tls.Config{}
		}
		c.baseTransport.TLSClientConfig.NextProtos = []string{"h2", "http/1.1"}
		bt := c.BaseTransport()
		if bt == nil {
			t.Fatal("BaseTransport = nil for a default-constructed client")
		}
		if bt.ResponseHeaderTimeout != perAttemptHeaderTimeout {
			t.Errorf("ResponseHeaderTimeout = %v, want %v", bt.ResponseHeaderTimeout, perAttemptHeaderTimeout)
		}
		bt.ResponseHeaderTimeout = 0
		if again := c.BaseTransport(); again.ResponseHeaderTimeout != perAttemptHeaderTimeout {
			t.Error("mutating a returned clone leaked into the client's base transport")
		}
		if bt.TLSClientConfig == nil || len(bt.TLSClientConfig.NextProtos) == 0 {
			t.Fatal("BaseTransport carries no protocol list")
		}
		bt.TLSClientConfig.NextProtos[0] = "changed"
		if again := c.BaseTransport(); again.TLSClientConfig.NextProtos[0] == "changed" {
			t.Error("editing a returned clone's protocol list reached the client's")
		}
	})
	t.Run("carries the pinned CA in a pool of its own", func(t *testing.T) {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`ok`))
		}))
		t.Cleanup(srv.Close)
		pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
		c, err := New(srv.URL, masked.NewSecret("tok"), WithCACertPEM(pemBytes))
		if err != nil {
			t.Fatal(err)
		}
		// A bare client over the returned base transport must complete the
		// TLS handshake against the pinned self-signed server.
		hc := &http.Client{Transport: c.BaseTransport()}
		resp, err := hc.Get(srv.URL)
		if err != nil {
			t.Fatalf("GET over BaseTransport: %v", err)
		}
		resp.Body.Close()
		// A DefaultTransport-based client must NOT trust it, proving the
		// pin (not the OS store) carried the handshake above.
		plain := &http.Client{}
		if resp, err := plain.Get(srv.URL); err == nil {
			resp.Body.Close()
			t.Error("unpinned client trusted the self-signed server; pin assertion is vacuous")
		}
		c.BaseTransport().TLSClientConfig.RootCAs.AddCert(&x509.Certificate{Raw: []byte("other"), RawSubject: []byte("other")})
		want := x509.NewCertPool()
		want.AppendCertsFromPEM(pemBytes)
		if !c.BaseTransport().TLSClientConfig.RootCAs.Equal(want) {
			t.Error("a CA added to a returned clone's pool reached the client's trust")
		}
	})
	t.Run("ForToken derivation shares the base transport", func(t *testing.T) {
		c, err := New("http://plex:32400", masked.NewSecret("tok"))
		if err != nil {
			t.Fatal(err)
		}
		u := c.ForToken(masked.NewSecret("other"))
		if u.BaseTransport() == nil {
			t.Error("ForToken clone lost the base transport")
		}
	})
}
