package plexapi

import "testing"

func TestServerAddress(t *testing.T) {
	for in, want := range map[string]string{
		"http://plex:32400/web/index.html#!/":                               "http://plex:32400",
		"https://home.example/plex/web/index.html#!/server/1/details?key=2": "https://home.example/plex",
		"http://plex:32400/":                      "http://plex:32400/",
		"https://home.example/web":                "https://home.example/web",
		"http://plex:32400/?X-Plex-Token=made-up": "http://plex:32400/?X-Plex-Token=made-up",
		"not an address":                          "not an address",
		"":                                        "",
	} {
		if got := ServerAddress(in); got != want {
			t.Errorf("ServerAddress(%q) = %q, want %q", in, got, want)
		}
	}
}
