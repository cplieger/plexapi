module github.com/cplieger/plexapi/v4

go 1.27.5

require (
	github.com/cplieger/go/httpclient/v2 v2.0.0-dev.32
	github.com/cplieger/go/masked v1.1.0-dev.3
	github.com/cplieger/go/slogx v1.2.0-dev.6
	github.com/cplieger/go/xmlx v1.2.0-dev.1
	golang.org/x/net v0.65.0
)

require (
	github.com/cplieger/go/filesafe v1.3.0-dev.19 // indirect
	github.com/cplieger/go/proxyrule v1.0.0-dev.1 // indirect
	golang.org/x/text v0.45.0 // indirect
)

// A rewrite that was taken back the same day, 25 December 2026. Use v4.0.0-dev.50 or later.
retract [v4.0.0-dev.47, v4.0.0-dev.49]
