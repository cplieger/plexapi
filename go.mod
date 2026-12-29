module github.com/cplieger/plexapi/v4

go 1.27.5

require (
	github.com/cplieger/go/apptest v1.0.0-dev.30.0.20261229214931-15c125ec7a63
	github.com/cplieger/go/core v1.0.0-dev.4
	github.com/cplieger/go/httpclient/v2 v2.0.0-dev.44.0.20261229214931-15c125ec7a63
)

require (
	github.com/cplieger/go/proxyrule v1.0.0-dev.3.0.20261229214931-15c125ec7a63 // indirect
	golang.org/x/net v0.65.0 // indirect
	golang.org/x/text v0.45.0 // indirect
)

// A rewrite that was taken back the same day, 25 December 2026. Use v4.0.0-dev.50 or later.
retract [v4.0.0-dev.47, v4.0.0-dev.49]
