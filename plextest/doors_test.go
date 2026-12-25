package plextest_test

import (
	"context"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/core/masked"
	"github.com/cplieger/go/outbound/httpclient"
	"github.com/cplieger/plexapi/v4"
	"github.com/cplieger/plexapi/v4/plextest"
)

// The two constructions docs/testing.md shows, run as written.
func TestSocketDoor(t *testing.T) {
	s := plextest.New(t)
	s.SetSections(plexapi.Section{Key: "1", Type: plexapi.SectionTypeMovie, Title: "Movies"})
	s.SetItems("1", plexapi.Item{RatingKey: "10", Type: "movie", Title: "Alpha"})

	c, err := plexapi.New(s.URL(), masked.NewSecret(plextest.Token), http.DefaultClient, httpclient.WithMaxAttempts(1))
	if err != nil {
		t.Fatal(err)
	}
	items, err := c.SectionItems(t.Context(), "1")
	if err != nil || len(items) != 1 || items[0].Title != "Alpha" {
		t.Errorf("SectionItems() = %v, %v; want Alpha", items, err)
	}
}

func TestInProcessDoor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := plextest.New(t)
		s.Hang("GET /status/sessions") // held until cleanup

		c, err := plexapi.New("http://plex.test", masked.NewSecret(plextest.Token), &http.Client{Transport: s.Transport()})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		if _, err := c.Sessions(ctx); err == nil || ctx.Err() == nil {
			t.Errorf("held read = %v, want it to end at its deadline", err)
		}
	})
}
