package plexapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/go/core/masked"
	"github.com/cplieger/go/outbound/httpclient"
)

func TestIdentityNamesTheServer(t *testing.T) {
	srv, s := serve(t, answer(200, `{"MediaContainer":{"friendlyName":"borg","machineIdentifier":"m-1","version":"1.41.0","platform":"Linux","myPlexSubscription":true,"transcoderActiveVideoSessions":2}}`))
	id, err := newTestClient(t, srv).Identity(t.Context())
	want := ServerIdentity{FriendlyName: "borg", MachineIdentifier: "m-1", Version: "1.41.0", Platform: "Linux", MyPlexSubscription: true, TranscoderActiveVideoSessions: 2}
	if err != nil || *id != want || s.requests()[0] != "GET /" {
		t.Errorf("Identity = %+v, %v from %q; want %+v from GET /", id, err, s.requests(), want)
	}
	for _, body := range []string{`{"MediaContainer":{"friendlyName":"borg"}}`, `{"MediaContainer":{"machineIdentifier":""}}`} {
		srv, _ := serve(t, answer(200, body))
		id, err := newTestClient(t, srv).Identity(t.Context())
		if id != nil {
			t.Errorf("Identity = %+v beside an error", id)
		}
		refusedAnswer(t, err, noIdentity)
	}
}

// The real answer of Plex 1.43.3: the placeholder 0 first, the owner as 1, then
// shared users under their plex.tv ids.
func TestAdminAccountIsAccount1(t *testing.T) {
	srv, s := serve(t, answer(200, `{"MediaContainer":{"Account":[{"id":0,"name":""},{"id":1,"name":"Owner"},{"id":19646554,"name":"kid"}]}}`))
	acct, err := newTestClient(t, srv).AdminAccount(t.Context())
	if err != nil || *acct != (Account{ID: 1, Name: "Owner"}) || !slices.Equal(s.requests(), []string{"GET /accounts"}) {
		t.Errorf("AdminAccount = %+v, %v from %q; want the owner from GET /accounts", acct, err, s.requests())
	}
	srv, _ = serve(t, answer(200, `{"MediaContainer":{"Account":[{"id":0,"name":""},{"id":2,"name":"kid"}]}}`))
	_, err = newTestClient(t, srv).AdminAccount(t.Context())
	refusedAnswer(t, err, noOwner)
}

func TestProvidersAndStatistics(t *testing.T) {
	srv, s := serve(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(map[string]string{
			"/media/providers": `{"MediaContainer":{"friendlyName":"borg","MediaProvider":[{"identifier":"com.plexapp.plugins.library","Feature":[
				{"type":"content","Directory":[{"title":"Movies","id":"1","type":"movie","durationTotal":1000,"storageTotal":2000}]}]}]}}`,
			"/statistics/resources": `{"MediaContainer":{"StatisticsResources":[{"hostCpuUtilization":12.5,"hostMemoryUtilization":40.0}]}}`,
			"/statistics/bandwidth": `{"MediaContainer":{"StatisticsBandwidth":[{"bytes":1024,"at":1700000000}]}}`,
		}[r.URL.Path]))
	})
	c := newTestClient(t, srv)
	prov, err := c.Providers(t.Context())
	if want := (ProviderDirectory{Title: "Movies", ID: "1", Type: "movie", DurationTotal: 1000, StorageTotal: 2000}); err != nil || prov.MediaProviders[0].Features[0].Directories[0] != want {
		t.Errorf("Providers = %+v, %v; want %+v", prov, err, want)
	}
	res, err := c.StatisticsResources(t.Context(), 6)
	if err != nil || !slices.Equal(res, []StatisticsResource{{HostCPUUtilization: 12.5, HostMemoryUtilization: 40}}) {
		t.Errorf("StatisticsResources = %v, %v", res, err)
	}
	bw, err := c.StatisticsBandwidth(t.Context(), 6)
	if err != nil || !slices.Equal(bw, []StatisticsBandwidth{{Bytes: 1024, At: 1700000000}}) {
		t.Errorf("StatisticsBandwidth = %v, %v", bw, err)
	}
	if want := []string{"GET /media/providers?includeStorage=1", "GET /statistics/resources?timespan=6", "GET /statistics/bandwidth?timespan=6"}; !slices.Equal(s.requests(), want) {
		t.Errorf("requests = %q, want %q", s.requests(), want)
	}
}

func TestActivities(t *testing.T) {
	srv, _ := serve(t, answer(200, `{"MediaContainer":{"Activity":[
		{"type":"library.update.section","progress":42.5,"Context":{"librarySectionID":"3"}},
		{"type":"media.generate.credits","progress":-1,"Context":{"librarySectionID":4,"other":{"nested":true}}},
		{"type":"provider.epg.load"},
		{"type":"butler.task","progress":7,"Context":"not-an-object"},
		{"type":"x","Context":{"librarySectionID":null}},
		{"type":"x","Context":{"librarySectionID":["5"]}},
		{"type":"x","Context":{"librarySectionID":"s-6"}}]}}`))
	got, err := newTestClient(t, srv).Activities(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	text := make([]string, len(got))
	for i, a := range got {
		progress := "absent"
		if a.Progress != nil {
			progress = strconv.FormatFloat(*a.Progress, 'f', -1, 64)
		}
		text[i] = a.Type + " " + progress + " " + a.LibrarySectionID
	}
	want := []string{"library.update.section 42.5 3", "media.generate.credits -1 4", "provider.epg.load absent ", "butler.task 7 ", "x absent ", "x absent ", "x absent s-6"}
	if !slices.Equal(text, want) {
		t.Errorf("activities = %q, want %q", text, want)
	}
}

func TestUpdateStatus(t *testing.T) {
	srv, _ := serve(t, answer(200, `{"MediaContainer":{"checkedAt":1715109491,"downloadURL":"https://plex.tv/downloads/latest/5?X-Plex-Token=`+testToken+`","status":0,
		"Release":[{"version":"1.43.4.1-abc","state":"available","downloadURL":"https://plex.tv/d?X-Plex-Token=`+testToken+`"}]}}`))
	got, err := newTestClient(t, srv).UpdateStatus(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got.CheckedAt == nil || *got.CheckedAt != 1715109491 || got.Status == nil || *got.Status != 0 || !slices.Equal(got.Releases, []UpdateRelease{{Version: "1.43.4.1-abc", State: "available"}}) {
		t.Errorf("UpdateStatus = %+v", got)
	}
	if b, err := json.Marshal(got); err != nil || strings.Contains(string(b), testToken) {
		t.Errorf("the token Plex puts in its links was read: %s, %v", b, err)
	}
	srv, _ = serve(t, answer(200, `{"MediaContainer":{}}`))
	got, err = newTestClient(t, srv).UpdateStatus(t.Context())
	if err != nil || got.CheckedAt != nil || got.Status != nil || got.Releases != nil {
		t.Errorf("UpdateStatus of an empty container = %+v, %v; want nil fields", got, err)
	}
}

// The sessions route quotes the ids that every other route sends as numbers
// (Plex 1.43.3), and one flag that cannot be read costs no other field.
func TestSessions(t *testing.T) {
	srv, _ := serve(t, answer(200, `{"MediaContainer":{"Metadata":[
		{"ratingKey":"1","sessionKey":"3","User":{"id":"7","title":"alice"},
		 "Player":{"device":"TV","product":"Plex for LG","state":"playing","local":true},
		 "Session":{"location":"lan","bandwidth":20000},
		 "TranscodeSession":{"videoDecision":"transcode","transcodeHwRequested":true,"transcodeHwDecoding":"vaapi","transcodeHwEncoding":"vaapi"},
		 "Media":[{"id":"55","bitrate":8000,"Part":[{"id":"66","size":"700","decision":"transcode","Stream":[{"id":"77","streamType":2,"selected":true}]}]}]},
		{"sessionKey":"4","TranscodeSession":{"videoDecision":"transcode"}},
		{"sessionKey":"5","User":{"title":"bob"},"TranscodeSession":{"transcodeHwRequested":"maybe"}},
		{"sessionKey":"6"}]}}`))
	got, err := newTestClient(t, srv).Sessions(t.Context())
	if err != nil || len(got) != 4 {
		t.Fatalf("Sessions = %+v, %v; want 4", got, err)
	}
	s := got[0]
	if *s.User != (SessionUser{Title: "alice"}) || *s.Player != (Player{Device: "TV", Product: "Plex for LG", State: PlayerPlaying, Local: true}) || *s.Session != (SessionBandwidth{Location: "lan", Bandwidth: 20000}) {
		t.Errorf("session = %+v %+v %+v", s.User, s.Player, s.Session)
	}
	part := s.Media[0].Part[0]
	if s.Media[0].ID != 55 || part.ID != 66 || part.Stream[0].ID != 77 || part.Size == nil || *part.Size != 700 || part.Decision != "transcode" {
		t.Errorf("media = %+v, want the quoted numbers read", s.Media)
	}
	if ts := s.TranscodeSession; !ts.TranscodeHwRequested.Bool() || ts.TranscodeHwDecoding != "vaapi" || ts.TranscodeHwEncoding != "vaapi" {
		t.Errorf("transcode = %+v", ts)
	}
	if got[1].TranscodeSession.TranscodeHwRequested != nil || got[3].TranscodeSession != nil {
		t.Error("an absent flag or element is not nil")
	}
	if f := got[2].TranscodeSession.TranscodeHwRequested; f.Valid() || f.Bool() || got[2].User.Title != "bob" {
		t.Errorf("a flag that cannot be read = %+v, want it invalid beside the other fields", f)
	}
}

// Every history row is given as it came: without a rating key, as for a deleted
// item, with others of the same second, and with fields this package lacks. A
// history key above 512 bytes is left out.
func TestWalkHistoryRows(t *testing.T) {
	long := "/status/sessions/history/" + strings.Repeat("9", maxHistoryKey-len("/status/sessions/history/"))
	srv, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("X-Plex-Container-Start") != "0" {
			_, _ = io.WriteString(w, `{"MediaContainer":{"size":0}}`)
			return
		}
		_, _ = io.WriteString(w, `{"MediaContainer":{"totalSize":7,"Metadata":[
			{"historyKey":"/status/sessions/history/12","ratingKey":"10","accountID":1,"viewedAt":1700000000},
			{"historyKey":"abc-12","ratingKey":"11","accountID":"7","viewedAt":1700000000},
			{"historyKey":"`+long+`","ratingKey":"12","accountID":"5000000000","viewedAt":1700000001},
			{"historyKey":"`+long+`9","ratingKey":"13","viewedAt":1700000002},
			{"ratingKey":"14","viewedAt":1700000003},
			{"historyKey":"h6","librarySectionID":"3","title":"Track 1","type":"track","index":1,"accountID":1,"deviceID":3,"originallyAvailableAt":"1999-09-09","viewedAt":1700000004},
			{"historyKey":"h7","ratingKey":"15"}]}}`)
	})
	var got []HistoryEntry
	for e, err := range newTestClient(t, srv).WalkHistory(t.Context(), 0, Page{Size: 10}) {
		if stop, ok := errors.AsType[*IncompleteReadError](err); err != nil && (!ok || stop.Stop != StopEndUnconfirmed) {
			t.Fatal(err)
		} else if err == nil {
			got = append(got, e)
		}
	}
	want := []HistoryEntry{
		{RatingKey: "10", HistoryKey: "/status/sessions/history/12", AccountID: 1, ViewedAt: 1700000000},
		{RatingKey: "11", HistoryKey: "abc-12", AccountID: 7, ViewedAt: 1700000000},
		{RatingKey: "12", HistoryKey: long, AccountID: 5000000000, ViewedAt: 1700000001},
		{RatingKey: "13", ViewedAt: 1700000002},
		{RatingKey: "14", ViewedAt: 1700000003},
		{HistoryKey: "h6", AccountID: 1, ViewedAt: 1700000004},
		{RatingKey: "15", HistoryKey: "h7"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("rows = %+v, want %+v", got, want)
	}
}

// tvFor sends what a TV asks of plex.tv to h.
func tvFor(t *testing.T, h http.HandlerFunc) (*TV, *seen) {
	t.Helper()
	srv, s := serve(t, h)
	tv, err := NewTV(masked.NewSecret(testToken), &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Scheme != "https" || r.URL.Host != "plex.tv" {
			t.Errorf("asked %s://%s, want https://plex.tv", r.URL.Scheme, r.URL.Host)
		}
		r = r.Clone(r.Context())
		r.URL.Scheme, r.URL.Host = "http", strings.TrimPrefix(srv.URL, "http://")
		return http.DefaultTransport.RoundTrip(r)
	})}, httpclient.WithMaxAttempts(1))
	if err != nil {
		t.Fatal(err)
	}
	return tv, s
}

func TestSharedServers(t *testing.T) {
	tv, s := tvFor(t, answer(200, `<?xml version="1.0" encoding="UTF-8"?>
		<MediaContainer friendlyName="srv" identifier="com.plexapp.plugins.library">
			<SharedServer id="1" userID="7" username="alice" email="a@example.test" accessToken="tok-a" acceptedAt="1700000000">
				<Section id="9" key="1" title="Movies" type="movie" shared="1"/>
			</SharedServer>
			<SharedServer userID="8" username="bob" accessToken="tok-b"/>
		</MediaContainer>`))
	got, err := tv.SharedServers(t.Context(), "m/../../evil")
	if err != nil || len(got) != 2 || got[0].UserID != "7" || got[0].Username != "alice" || got[0].AccessToken.Reveal() != "tok-a" || got[1].AccessToken.Reveal() != "tok-b" {
		t.Errorf("SharedServers = %+v, %v; want alice and bob", got, err)
	}
	if want := []string{"GET /api/servers/m%2F..%2F..%2Fevil/shared_servers"}; !slices.Equal(s.requests(), want) || s.tokens[0] != testToken {
		t.Errorf("requests = %q with %q, want %q with the token", s.requests(), s.tokens, want)
	}
	tv, _ = tvFor(t, answer(200, ""))
	if got, err := tv.SharedServers(t.Context(), "m"); err != nil || len(got) != 0 {
		t.Errorf("an empty answer = %+v, %v; want nobody", got, err)
	}
	if _, err := tv.SharedServers(t.Context(), ""); !errors.Is(err, ErrArgument) {
		t.Errorf("no machine identifier = %v, want ErrArgument", err)
	}
}

func TestSharedServersRefusesAnotherAnswer(t *testing.T) {
	for name, body := range map[string]string{
		"cut":           `<MediaContainer><SharedServer accessToken="` + testToken,
		"another shape": `<` + testToken + `/>`,
		"an entity":     `<MediaContainer>&` + testToken + `;</MediaContainer>`,
		"JSON":          `{"` + testToken + `":1}`,
		"too many":      `<MediaContainer>` + strings.Repeat("<a/>", maxShared+1) + `</MediaContainer>`,
	} {
		t.Run(name, func(t *testing.T) {
			tv, _ := tvFor(t, answer(200, body))
			got, err := tv.SharedServers(t.Context(), "machine-4242")
			if got != nil {
				t.Errorf("%+v beside an error", got)
			}
			refusedAnswer(t, err, notShared)
			if text := fmt.Sprintf("%+v %#v", err, errors.Unwrap(err)); strings.Contains(text, "4242") {
				t.Errorf("shows a value: %s", text)
			}
		})
	}
	for _, code := range []int{401, 404} {
		tv, _ := tvFor(t, answer(code, notFoundPage))
		if _, err := tv.SharedServers(t.Context(), "machine-4242"); statusOf(err) != code || errors.Is(err, ErrRouteNotServed) || strings.Contains(err.Error(), "4242") {
			t.Errorf("%d: %v, want that status without the identifier", code, err)
		}
	}
}
