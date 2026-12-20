package plextest_test

import (
	"context"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/masked"
	"github.com/cplieger/plexapi/v4"
	"github.com/cplieger/plexapi/v4/plextest"
)

// A test reaches the fake over a loopback socket. One attempt per call
// keeps a scripted fault from being retried.
func ExampleServer_URL() {
	t := &testing.T{} // your test's t
	s := plextest.New(t)
	s.SetSections(plexapi.Section{Key: "1", Type: plexapi.SectionTypeMovie, Title: "Movies"})
	s.SetItems("1", plexapi.Item{RatingKey: "10", Type: "movie", Title: "Alpha"})

	c, err := plexapi.New(s.URL(), masked.NewSecret(plextest.Token), plexapi.WithMaxAttempts(1))
	if err != nil {
		t.Fatal(err)
	}
	items, err := c.SectionItems(t.Context(), "1")
	if err != nil || len(items) != 1 {
		t.Errorf("SectionItems() = %v, %v", items, err)
	}
}

// A test in a testing/synctest bubble builds the fake inside the bubble
// and reaches it in process, with no socket, so a held request waits on
// the bubble's clock.
func ExampleServer_Transport() {
	t := &testing.T{} // your test's t
	synctest.Test(t, func(t *testing.T) {
		s := plextest.New(t)
		s.Hang("GET /status/sessions") // held until cleanup

		c, err := plexapi.New("http://plex.test", masked.NewSecret(plextest.Token),
			plexapi.WithHTTPClient(&http.Client{Transport: s.Transport()}))
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		if _, err := c.Sessions(ctx); err == nil {
			t.Error("a held read returned before its deadline")
		}
	})
}
