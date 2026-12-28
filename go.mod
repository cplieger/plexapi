module github.com/cplieger/plexapi/v4

go 1.27.5

require (
	github.com/cplieger/go/apptest v1.0.0-dev.27
	github.com/cplieger/go/httpclient/v2 v2.0.0-dev.40
	github.com/cplieger/go/masked v1.1.0-dev.3
	github.com/cplieger/go/slogx v1.2.0-dev.7
	github.com/cplieger/go/xmlx v1.2.0-dev.1
)

require (
	github.com/cplieger/go/filesafe v1.3.0-dev.20 // indirect
	github.com/cplieger/go/proxyrule v1.0.0-dev.1 // indirect
	github.com/cplieger/go/urlform v1.3.0-dev.5 // indirect
	golang.org/x/net v0.65.0 // indirect
	golang.org/x/text v0.45.0 // indirect
)

// A rewrite that was taken back the same day, 25 December 2026. Use v4.0.0-dev.50 or later.
retract [v4.0.0-dev.47, v4.0.0-dev.49]
