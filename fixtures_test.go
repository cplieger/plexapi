package plexapi

import (
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"testing/fstest"

	"github.com/cplieger/go/apptest/fixtures"
)

// recorded holds whole answers of a real Plex, and of what stood in front of one;
// testdata/README.md names the server each came from.
var recorded fs.FS = os.DirFS("testdata/answers")

func loadAnswer(t *testing.T, name string) fixtures.Answer {
	t.Helper()
	return fixtures.Load(t, recorded, name+".json")
}

// writeAnswer keeps a header's name in the case it arrived with.
func writeAnswer(w http.ResponseWriter, a fixtures.Answer) {
	maps.Copy(w.Header(), a.Header)
	w.WriteHeader(a.Status)
	_, _ = w.Write(a.Body)
}

// answerServer replays one recorded answer for every request.
func answerServer(t *testing.T, name string) *httptest.Server {
	t.Helper()
	return fixtures.ReplayAll(t, loadAnswer(t, name)).Server(t)
}

func TestFixturesHoldNoSecret(t *testing.T) {
	uuid := regexp.MustCompile(`^00000000-0000-4000-8000-`)
	policy := fixtures.Policy{
		// The names a Plex or arr credential travels under.
		Markers: []string{"x-plex-token", "x-api-key", "apikey=", "accesstoken", "authtoken"},
		Fields: map[string]*regexp.Regexp{
			"machineIdentifier": regexp.MustCompile(`^machine-id-0$`), "clientIdentifier": regexp.MustCompile(`^client-id-0$`),
			"uuid": uuid, "librarySectionUUID": uuid,
		},
		Headers: []string{"Content-Type", "Via", "X-Plex-Protocol"},
	}
	fixtures.Check(t, recorded, policy)

	// The bodies alone, which README.md lists with their requests.
	files, err := filepath.Glob("testdata/*.json")
	if err != nil {
		t.Fatal(err)
	}
	bodies := fstest.MapFS{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		answer, err := fixtures.Encode(fixtures.Answer{
			Source: "README.md", Read: "2026-12-28", Request: "README.md", Status: http.StatusOK,
			Header: http.Header{"Content-Type": {"application/json"}}, Body: b,
		})
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		bodies[filepath.Base(f)] = &fstest.MapFile{Data: answer}
	}
	fixtures.Check(t, bodies, policy)
}
