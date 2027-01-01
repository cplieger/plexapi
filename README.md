# plexapi

[![Go Reference](https://pkg.go.dev/badge/go.escarcelle.dev/plexapi.svg)](https://pkg.go.dev/go.escarcelle.dev/plexapi) [![Go version](https://img.shields.io/github/go-mod/go-version/escarcelle/plexapi)](https://github.com/escarcelle/plexapi/blob/dev/go.mod)

This README may describe changes that are not released yet. For the newest stable release, follow the [README on the `main` branch](https://github.com/escarcelle/plexapi/blob/main/README.md).

plexapi lets your Go tool read a Plex Media Server and set each user's audio and subtitle tracks. Its built-in transport keeps the X-Plex-Token on that server.

It saves you writing your own Plex client, which needs the token header, the JSON envelope Plex wraps every answer in, retries and size limits. You supply the token, because it has no sign-in flow. It depends on [httpclient](https://github.com/cplieger/go/tree/main/httpclient), [masked](https://github.com/cplieger/go/tree/main/core/masked) and [xmlx](https://github.com/cplieger/go/tree/main/core/xmlx) by the same author and is licensed under Apache-2.0.

## Why use it

plexapi is built for Go tools that run beside a Plex Media Server, such as exporters and sync services.

- Typed calls read library items, live sessions, watch history, server statistics and a server's shared users.
- It sets a user's audio or subtitle track with that user's token, and its retry loop never resends a track change.
- The token travels only in the `X-Plex-Token` header, and request paths cannot name another host. No redirect is followed.
- It retries reads that failed for a moment, with backoff, and honors `Retry-After`.
- Response bodies are read under a size cap.
- A self-signed server works by pinning its CA, and TLS verification stays on.

Consider [go-plex-client](https://github.com/jrudio/go-plex-client) if your tool reacts to live WebSocket events, marks items watched or gets a token through the plex.tv/link PIN flow. Consider [plexgo](https://github.com/LukeHagar/plexgo) if you need the whole Plex Media Server and plex.tv API from an SDK generated from the Plex OpenAPI specification.

## Install

```sh
go get go.escarcelle.dev/plexapi@latest
```

## Usage

This program lists the libraries of your server. Plex explains [how to find your token](https://support.plex.tv/articles/204059436-finding-an-authentication-token-x-plex-token/).

```go
package main

import (
	"context"
	"fmt"
	"log"
	"os"

	"github.com/cplieger/go/core/masked"
	"go.escarcelle.dev/plexapi"
)

func main() {
	client, err := plexapi.New("http://plex:32400", masked.NewSecret(os.Getenv("PLEX_TOKEN")))
	if err != nil {
		log.Fatal(err)
	}
	sections, err := client.Sections(context.Background())
	if err != nil {
		log.Fatal(err)
	}
	for _, section := range sections {
		fmt.Println(section.Key, section.Type, section.Title)
	}
}
```

Put the address of your server in place of `http://plex:32400` and your token into `PLEX_TOKEN`. The address your browser shows when you open Plex on your own server, such as `http://plex:32400/web/index.html#!/`, works too. An address at `app.plex.tv` is not your server's. The number in front of each library is the key that other calls take.

The calls at a glance:

```go
// The token is a masked.Secret (github.com/cplieger/go/core/masked): no printer
// shows it, and a swapped token and URL is a compile error.
client, err := plexapi.New("http://plex:32400", masked.NewSecret(token))
if err != nil { ... }

// Library indexing: sections and their items (rating keys, GUIDs, years).
sections, err := client.Sections(ctx)
for _, section := range sections {
	items, err := client.SectionItems(ctx, plexapi.RatingKey(section.Key))
}

// One item; the endpoint is polymorphic (movie/show/season/episode).
item, err := client.Metadata(ctx, "49915")
episodes, err := client.AllLeaves(ctx, "1345") // every episode of a show

// Live sessions and server-side-filtered watch history.
sessions, err := client.Sessions(ctx)
history, err := client.History(ctx, time.Now().Add(-24*time.Hour).Unix())

// Episodes Plex changed since a time, an upgraded file included, oldest
// change first, 500 per request.
for ep, err := range client.UpdatedSince(ctx, "2", plexapi.MetadataTypeEpisode, since, 500) {
	if err != nil { ... }
	since = max(since, ep.UpdatedAt)
}

// Ask Plex to refresh one item's metadata; the retry loop never resends
// the PUT.
err = client.RefreshMetadata(ctx, "49915")

// Plex records a track change against the user whose token sent it,
// so change a user's tracks with a client holding that user's token.
userClient := client.ForToken(masked.NewSecret(userToken))
err = userClient.SetSubtitleStream(ctx, plexapi.StreamSelection{PartID: partID, StreamID: streamID})

// plex.tv: the shared users of a server, each with an access token
// (a masked.Secret) to hand to ForToken.
tv, err := plexapi.NewTV(client.Token())
shared, err := tv.SharedServers(ctx, machineID)
```

A rating key is the number Plex gives each library item, and a GUID is an item's external ID such as `imdb://tt0903747`. For a server behind a self-signed certificate, pin its CA with `WithCACertPEM`. Verification stays on, and your code reads the PEM file. httpclient's `ReadCAFile` reads it with errors that name your setting and never the path:

```go
// github.com/cplieger/go/httpclient/v2
pem, err := httpclient.ReadCAFile("PLEX_CA_FILE", caPath)
client, err := plexapi.New(serverURL, masked.NewSecret(token), plexapi.WithCACertPEM(pem))
```

The library reads no environment, so both clients dial direct unless you pass a proxy with `WithProxy` and `WithTVProxy`. [Building a client](docs/how-it-works.md#building-a-client) shows how to honor `HTTPS_PROXY` and its siblings.

To test your own code without a Plex server, build a fake one with `plextest` in this module. [Testing with plextest](docs/testing.md) shows how.

## API

- `New(baseURL, token, ...Option)` builds a server client, and `ForToken` gives the same server another user's token. The base URL can carry a path, such as `https://proxy.example/plex`.
- `Sections`, `SectionItems`, `SectionItemsPage`, `WalkSectionItems`, `RecentlyAdded`, `UpdatedSince`, `CountSectionItems`, `Metadata`, `Children`, `AllLeaves`, `ItemsByFile`, `ItemsByGUID` and `ShowForEpisodeGUID` read the library.
- `Sessions`, `History`, `WalkHistory`, `Activities`, `UpdateStatus`, `Identity`, `Accounts`, `AdminAccount`, `Providers`, `StatisticsResources` and `StatisticsBandwidth` read activity and the server.
- `SetAudioStream`, `SetSubtitleStream`, `DisableSubtitles` and `RefreshMetadata` write.
- `NewTV(token)` builds the plex.tv client, whose `SharedServers(machineID)` lists the users a server is shared with.
- `FetchMetadata`, `FetchMetadataList`, `FetchDirectory`, `FetchMetadataByKey` and `GetInto` decode an answer into your own types, and `Get` into anything.
- `plextest` is a fake Plex Media Server for tests.
- The errors to tell apart are `*UnknownAnswerError`, `ErrRouteNotServed`, `ErrAmbiguousGUID`, `*StatusError`, `*IncompleteReadError`, `*ResponseTooLargeError` and `*InputError`.

The full reference is on [pkg.go.dev](https://pkg.go.dev/go.escarcelle.dev/plexapi). [How plexapi works](docs/how-it-works.md) has every option with its default and the contract of each call.

## How it protects the token

The token grants full access to the server, so the client defends it on every request:

- The token goes in the `X-Plex-Token` header only, never in a query string.
- It is a `masked.Secret` everywhere the library holds one, so neither `fmt`, `log/slog` nor `encoding/json` shows it.
- A request path cannot name another host, and no redirect is followed, which could carry the header to one.
- TLS verification has no off switch. `WithCACertPEM` trusts one CA of yours instead.
- `New` logs a warning when the base URL is plain `http://` to a host that is not local.
- An error never holds a full request URL. A path you build yourself is named in it without its query, so keep the token out of paths.

TLS verification belongs to the built-in transport. A client you pass with `WithHTTPClient` must see to it itself. [Protecting the token](docs/how-it-works.md#protecting-the-token) has the details, the proxy and observer functions included.

## How it handles failures

- The built-in transport retries a GET on 408, 429, a 5xx that can pass, and transient network errors, 3 attempts in all. It never resends a write.
- Each attempt waits 15 seconds for the response headers and 30 seconds for the next piece of the body. Without a deadline of yours a request ends after 2 minutes.
- A body over its cap, 10 MB or 40 MB for a section listing, is an error.
- Plex never says that an item is gone. A missing item, a route it does not know and another Plex server behind a wrong address all answer the same 404, so none of plexapi's errors means "deleted". Decide that from a complete walk of the section, against the server whose `machineIdentifier` you know from `Identity`. A section that lists nothing can be a disk that is not mounted, so delete nothing then.
- A walk that ends without an error handed over every row its answers announced. Any error means that it is incomplete.
- On every typed read of your server, a web page, an empty body or JSON without Plex's envelope is an error, never an empty list, so a wrong address or a proxy cannot empty your index.
- After a failed track change, read the item before you change it again. Plex may have made the change.

[Errors](docs/how-it-works.md#errors) says what each error means and when another try helps. `plexapi.KindOf(err)` sorts them into one list with a word for your log, such as `not_api` or `no_answer`. [Walking a large listing](docs/walks.md) covers paging.

## Unsupported by design

These are deliberate non-goals:

| Feature | Rationale |
| --- | --- |
| Library management writes (edit metadata, delete items, trigger library scans) | plexapi serves tools that read a library and pick tracks, so it models only track changes and one-item metadata refreshes. |
| WebSocket notifications | A different transport whose reconnect policy belongs to each app. `BaseTransport()` and `RedirectPolicy()` let your own dialer reuse the hardened transport. |
| Full plex.tv account surface (devices, friends, PINs) | `SharedServers` is the one account call the client covers. |
| Insecure TLS (`InsecureSkipVerify`) | Pin the CA instead. The built-in transport always verifies TLS. |
| Response caching or request coalescing | Your code owns caching. The client holds no cache and takes no locks of its own. |

## Documentation

- [How plexapi works](docs/how-it-works.md) is for developers who need each call's contract, the defaults, the read caps, the types and the error classes.
- [Walking a large listing](docs/walks.md) is for developers who page through a section or read what changed in it since a time.
- [Testing with plextest](docs/testing.md) is for developers who test code that reads Plex.
- [Upgrading](docs/migrating.md) is for developers moving to a new release: one entry per changed or deleted symbol, with what to match instead.

## Contributing

Issues and pull requests are welcome. See [CONTRIBUTING.md](CONTRIBUTING.md).

## Disclaimer

This project is built with care and follows security best practices, but it is
intended for personal / self-hosted use. No guarantees of fitness for production
environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines
architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](LICENSE).
