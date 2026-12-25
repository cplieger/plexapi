module github.com/cplieger/plexapi/v4

go 1.27.5

require (
	github.com/cplieger/go/core v1.0.0-dev.1
	github.com/cplieger/go/outbound v1.0.0-dev.1
)

require (
	golang.org/x/net v0.65.0 // indirect
	golang.org/x/text v0.45.0 // indirect
)

replace github.com/cplieger/go/outbound => /data/tmp/owners/subflux/libs/go-layers/outbound
