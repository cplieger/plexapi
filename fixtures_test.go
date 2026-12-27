package plexapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// credentialMarkers are the header, parameter and field names a Plex or arr
// credential travels under; a recorded answer holding one leaks it.
var credentialMarkers = []string{"x-plex-token", "x-api-key", "apikey=", "accesstoken", "authtoken"}

// placeholders are the values testdata/README.md's scrub writes in place of
// each server-identifying field.
var placeholders = map[string]func(string) bool{
	"machineIdentifier":  func(v string) bool { return v == "machine-id-0" },
	"clientIdentifier":   func(v string) bool { return v == "client-id-0" },
	"uuid":               isPlaceholderUUID,
	"librarySectionUUID": isPlaceholderUUID,
}

func isPlaceholderUUID(v string) bool { return strings.HasPrefix(v, "00000000-0000-4000-8000-") }

// recordedAnswer is one recorded Plex (or non-Plex) answer: its status, the
// allowlisted headers it carried and its body. testdata/README.md names the
// server each was recorded from.
type recordedAnswer struct {
	Headers map[string]string `json:"headers"`
	Request string            `json:"request"`
	PMS     string            `json:"pms"`
	Body    string            `json:"body"`
	Status  int               `json:"status"`
}

// answerHeaderAllowlist is every header a recorded answer may keep, in
// canonical form. A recording keeps the name in the case it arrived with, so
// the check canonicalises before comparing.
var answerHeaderAllowlist = []string{"Content-Type", "Via", "X-Plex-Protocol"}

// loadAnswer reads one fixture from testdata/answers.
func loadAnswer(t *testing.T, name string) recordedAnswer {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "answers", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var a recordedAnswer
	if err := json.Unmarshal(b, &a); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return a
}

// replay writes the recorded answer, headers and status included. Header names go in
// through the map, not Header.Set, so a fixture recorded over HTTP/2 keeps the
// lowercased name it arrived with.
func (a *recordedAnswer) replay(w http.ResponseWriter) {
	for name, value := range a.Headers {
		w.Header()[name] = []string{value}
	}
	w.WriteHeader(a.Status)
	_, _ = w.Write([]byte(a.Body))
}

// answerServer replays one recorded answer for every request.
func answerServer(t *testing.T, name string) *httptest.Server {
	t.Helper()
	a := loadAnswer(t, name)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { a.replay(w) }))
	t.Cleanup(srv.Close)
	return srv
}

func TestFixturesHoldNoSecret(t *testing.T) {
	t.Run("bodies", func(t *testing.T) {
		files, err := filepath.Glob(filepath.Join("testdata", "*.json"))
		if err != nil {
			t.Fatal(err)
		}
		if len(files) == 0 {
			t.Fatal("no recorded answers under testdata")
		}
		for _, f := range files {
			t.Run(filepath.Base(f), func(t *testing.T) {
				b, err := os.ReadFile(f)
				if err != nil {
					t.Fatal(err)
				}
				checkNoCredential(t, b)
				var doc any
				if err := json.Unmarshal(b, &doc); err != nil {
					t.Fatalf("not JSON: %v", err)
				}
				checkPlaceholders(t, doc)
			})
		}
	})
	t.Run("answers", func(t *testing.T) {
		files, err := filepath.Glob(filepath.Join("testdata", "answers", "*.json"))
		if err != nil {
			t.Fatal(err)
		}
		if len(files) == 0 {
			t.Fatal("no recorded answers under testdata/answers")
		}
		for _, f := range files {
			t.Run(filepath.Base(f), func(t *testing.T) {
				b, err := os.ReadFile(f)
				if err != nil {
					t.Fatal(err)
				}
				checkNoCredential(t, b)
				a := loadAnswer(t, strings.TrimSuffix(filepath.Base(f), ".json"))
				if a.PMS == "" {
					t.Error("no pms field: every recorded answer names the server it came from")
				}
				if a.Request == "" {
					t.Error("no request field: every recorded answer names what was asked")
				}
				for name := range a.Headers {
					if !slices.Contains(answerHeaderAllowlist, http.CanonicalHeaderKey(name)) {
						t.Errorf("header %q is not in the allowlist %v", name, answerHeaderAllowlist)
					}
				}
				if !json.Valid([]byte(a.Body)) {
					return // an HTML answer carries no scrubbed field
				}
				var doc any
				if err := json.Unmarshal([]byte(a.Body), &doc); err != nil {
					t.Fatalf("body is not JSON: %v", err)
				}
				checkPlaceholders(t, doc)
			})
		}
	})
}

func checkNoCredential(t *testing.T, b []byte) {
	t.Helper()
	lower := strings.ToLower(string(b))
	for _, m := range credentialMarkers {
		if strings.Contains(lower, m) {
			t.Errorf("holds %q", m)
		}
	}
}

func checkPlaceholders(t *testing.T, doc any) {
	t.Helper()
	walkFields(doc, func(key, value string) {
		if isPlaceholder, scrubbed := placeholders[key]; scrubbed && !isPlaceholder(value) {
			t.Errorf("%s %q is not a scrub placeholder", key, value)
		}
	})
}

func walkFields(doc any, fn func(key, value string)) {
	switch v := doc.(type) {
	case map[string]any:
		for k, e := range v {
			if s, ok := e.(string); ok {
				fn(k, s)
				continue
			}
			walkFields(e, fn)
		}
	case []any:
		for _, e := range v {
			walkFields(e, fn)
		}
	}
}
