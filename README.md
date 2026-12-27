# plexapi

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/plexapi/v4.svg)](https://pkg.go.dev/github.com/cplieger/plexapi/v4) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/plexapi)](https://github.com/cplieger/plexapi/blob/main/go.mod)

plexapi lets your Go tool read a Plex Media Server and set each user's audio and subtitle tracks. Its built-in transport keeps the X-Plex-Token on that server.

It saves you writing your own Plex client, which needs the token header, the JSON envelope Plex wraps every answer in, retries and size limits. You supply the token, because it has no sign-in flow. It depends on [httpclient](https://github.com/cplieger/go/tree/main/httpclient), [masked](https://github.com/cplieger/go/tree/main/masked) and [xmlx](https://github.com/cplieger/go/tree/main/xmlx) by the same author and is licensed under Apache-2.0.

## Why use it

plexapi is built for Go tools that run beside a Plex Media Server, such as exporters and sync services.

- Typed calls read library items, live sessions, watch history, server statistics and a server's shared users.
- It sets a user's audio or subtitle track with that user's token, and its retry loop never resends a track change.
- The token travels only in the `X-Plex-Token` header, and request paths cannot name another host. The built-in transport refuses every redirect.
- On its built-in transport, it retries a GET on 408, 429 and 5xx answers other than 501, 505, 506, 508, 510 and 511, whose answer repeats, and on transient network errors with backoff, honoring `Retry-After`.
- Response bodies are read under a size cap.
- A self-signed server works by pinning its CA, and TLS verification stays on.

Consider [go-plex-client](https://github.com/jrudio/go-plex-client) if your tool reacts to live WebSocket events, marks items watched or gets a token through the plex.tv/link PIN flow. Consider [plexgo](https://github.com/LukeHagar/plexgo) if you need the whole Plex Media Server and plex.tv API from an SDK generated from the Plex OpenAPI specification.

## Install

```sh
go get github.com/cplieger/plexapi/v4@latest
```

## Usage

```go
// The token is a masked.Secret (github.com/cplieger/go/masked): no printer
// shows it, and a swapped token and URL is a compile error.
client, err := plexapi.New("http://plex:32400", masked.NewSecret(token))
if err != nil { ... }

// Library indexing: sections and their items (rating keys, GUIDs, years).
sections, err := client.Sections(ctx)
items, err := client.SectionItems(ctx, plexapi.RatingKey(sections[0].Key))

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

The library reads no environment, so both clients dial direct unless you pass a proxy. To honor `HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY`, read them once at start with [envx](https://pkg.go.dev/github.com/cplieger/go/envx/v3) and httpclient, and pass the result to each client. A client you pass with `WithHTTPClient` or `WithTVHTTPClient` brings its own transport, so a proxy option beside it is refused:

```go
// github.com/cplieger/go/envx/v3 and github.com/cplieger/go/httpclient/v2
proxy, err := envx.Proxy(httpclient.ProxyFunc)
if err != nil {
	return err // names the malformed variable, never its value
}
client, err := plexapi.New(serverURL, masked.NewSecret(token), plexapi.WithProxy(proxy))
tv, err := plexapi.NewTV(client.Token(), plexapi.WithTVProxy(proxy))
```

To test your own code without a Plex server, build a fake one with `plextest` in this module. It serves plexapi's own types, so a test sets data rather than raw JSON:

```go
// github.com/cplieger/plexapi/v4/plextest
s := plextest.New(t)
s.SetSections(plexapi.Section{Key: "1", Type: plexapi.SectionTypeMovie, Title: "Movies"})
s.SetItems("1", plexapi.Item{RatingKey: "10", Type: "movie", Title: "Alpha"})
client, err := plexapi.New(s.URL(), masked.NewSecret(plextest.Token), plexapi.WithMaxAttempts(1))
```

## API

- `New(baseURL, token, ...Option)` builds a server client. The base URL can carry a path prefix, such as `https://proxy.example/plex` for Plex behind a reverse proxy at a sub-path, and every request goes under it, with or without a trailing slash. `ForToken` gives the same server and connection pool another user's token.
- Options are `WithCACertPEM`, `WithProxy`, `WithMaxAttempts`, `WithBaseDelay`, `WithTimeout`, `WithMaxBodyBytes`, `WithMaxListBodyBytes`, `WithMaxListRows`, `WithLogger`, `WithObserver` and `WithHTTPClient`. `NewTV` takes `WithTVProxy`, `WithTVBaseURL` and `WithTVHTTPClient`.
- Library reads are `Sections`, `SectionItems`, `SectionItemsPage`, `WalkSectionItems`, `RecentlyAdded`, `UpdatedSince`, `Metadata`, `Children`, `AllLeaves`, `ItemsByFile`, `ItemsByGUID`, `ShowForEpisodeGUID` and `CountSectionItems`.
- Activity and server reads are `Sessions`, `History`, `WalkHistory`, `Activities`, `UpdateStatus`, `Identity`, `Accounts`, `AdminAccount`, `Providers`, `StatisticsResources` and `StatisticsBandwidth`.
- Writes are `SetAudioStream`, `SetSubtitleStream`, `DisableSubtitles` and `RefreshMetadata`. `NewTV(token)` builds the plex.tv client, whose `SharedServers(machineID)` lists a server's shared users from plex.tv.
- `WalkSectionItems` and `WalkHistory` read a large listing one `Page` at a time, `SectionItems` reads a whole section out through pages, and `UpdatedSince` reads only what changed. `RecentlyAdded` and `History` are the two listing reads that stay a single capped answer and report no completeness. No capture measures an order `RecentlyAdded`'s offsets would compose under, and `History` answers one window rather than a listing. Page history with `WalkHistory` where a short answer has to be told from a whole one.
- A section walk that ends with no error handed over every row its own answers advertised at or past its `page.Start`, each exactly once, while the listing held still. Any error ends it incomplete, so the `err` arm of the range loop is the whole signal. `WalkHistory` weighs no count. It ends with no error only where its first answer lists no row under a `totalSize` of its own, 0 or more, at offset 0 or an offset that answer named. [Walking a large listing](docs/walks.md) covers the ends and what a complete walk is and is not evidence of.
- `FlexInt64` and `FlexBool` read fields Plex sends in more than one form.
- `Player.State` is a `PlayerState`, and `Stream.SubtitleCodec` returns a `SubtitleCodec` whose `Kind` tells text, styled text and image subtitles apart.
- To decode into your own types, pass a path builder to `FetchMetadata` or `FetchDirectory`, a listing builder such as `SectionItemsPath` to `FetchMetadataList`, and read one item by key with `FetchMetadataByKey`. The builder decides what a 404 carrying a nonempty `X-Plex-Protocol` header means. A path that validated a rating key gives `*UnknownAnswerError`. So does `RawPath`, the hand-built escape hatch, which classifies nothing and so fails closed onto the same error. Only a builder whose path names no object gives `ErrRouteNotServed`.
- A builder also carries the read cap its answer decodes under, so no call site picks one. No builder addresses a single item, because a fetcher that decodes straight into your rows reads a keyless answer there as zero rows. `FetchMetadataByKey` builds that path itself, and a decoded answer that does not hold the key you asked for is `*UnknownAnswerError`. `RawListPath` is `RawPath`'s list-cap half, for a hand-built listing whose answer would outgrow the general cap.
- `GetInto` calls any endpoint no typed call covers and takes the same envelope check. `Get` is that read into a result of your own, with the check yours.
- `plextest` is a fake Plex Media Server for tests. It serves the identity, sections, listings, items by key, sessions and history from data a test sets, and lets the test script, queue or hold any other answer. [Testing with plextest](docs/testing.md) covers its rules.
- Errors are `*UnknownAnswerError` with `IsUnknownAnswer`, `ErrRouteNotServed`, `ErrAmbiguousGUID`, `*StatusError` with `IsTransient` (`errors.Is(err, target)` matches it to httpclient's status-class sentinels), `*ResponseTooLargeError`, `*IncompleteReadError` with `IsIncompleteRead`, `*InputError` with `IsInputError` and `IsConfigError`.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/plexapi/v4). [How plexapi works](docs/how-it-works.md) explains each group's behavior, and [Upgrading](docs/migrating.md) lists what to change per release.

## How it protects the token

The token grants full access to the server, so the client defends it on every request:

- The token goes in the `X-Plex-Token` header only, never in a query string, so a logged URL cannot leak it.
- The token is a `masked.Secret` everywhere the library holds one: the clients, `Token()` and each `SharedServer.AccessToken`. No `fmt`, `log/slog` or `encoding/json` output of any of them, or of a struct of yours that holds them, shows the token: a `masked.Secret` itself prints `[redacted]`, or nothing when it is empty, and a printed client shows an address where its token sits, or `{}` in JSON. The library reveals the text only into the `X-Plex-Token` header.
- The `WithProxy` and `WithTVProxy` functions get a copy of the request without the `X-Plex-Token` header, the URL's user and password, the `Authorization` header built from them and the query string. The path is kept as written. The request sent keeps every credential. A `WithObserver` observer gets records that hold no request or URL.
- The built-in transport refuses redirects. Go forwards custom headers on a cross-origin redirect, so a hostile 302 would hand the token to another host. The Plex API issues no redirects.
- A request path must be relative to the server. An absolute or scheme-relative path, which would point the request at another host, is rejected before any request is built.
- Rating keys are checked to be a decimal from 1 to the int64 maximum, with no sign and no leading zero, before they go into a URL.
- Pinning a CA keeps TLS verification on and trusts only that CA. The built-in transport has no option that turns verification off.
- `New` logs a warning when the base URL is plain `http://` to a host that is not local, because the token would travel unencrypted. It treats `localhost`, a loopback address and a hostname without a dot, such as the Docker container name `plex`, as local.
- Transport errors are reduced to their cause, so error text never holds a full request URL, and the standard library's text under them is reduced too. A malformed status code, version, header line, `Content-Length` or trailer key reads as its class rather than the bytes that were refused. A certificate that fails verification names the rule it broke, so a token a proxy echoes into one stays out of the error. A server `Client` request whose name does not resolve reads `a name did not resolve`, or `the proxy name did not resolve` for the proxy's own name, so log the server host you configured beside it (`Client.BaseURL().Hostname()`). [Upgrading](docs/migrating.md) spells this out.
- An error names the rule your address or path broke and renders no part of it, and the path an error does name is the route alone, with the query string stripped. The query is all that is stripped: a path you build is rendered as you wrote it, so a credential pasted into one of its route segments still reaches the error, while the one route the library builds from an argument, `TV.SharedServers`, names a placeholder for that segment. Plex accepts the token as a query parameter too, so a base URL or a path you build can carry it, and error text reaches your logs.

Redirect refusal and TLS verification belong to the built-in transport. A client you pass with `WithHTTPClient` keeps its own redirect policy, which runs unchanged, and its own transport, which plexapi wraps only to pace requests, so that client must refuse redirects and verify TLS itself.

## How it handles failures

- On the built-in transport, GET requests are retried on 408, 429 and 5xx answers other than 501, 505, 506, 508, 510 and 511, and on transient network errors. The wait between attempts is a jittered exponential backoff, or the delay a `Retry-After` names, capped at 60 seconds. `StatusError.IsTransient` reports the statuses httpclient's `Do` retries by default, which are these less 429: httpclient retries a 429 only through its rate-limit option. `WithMaxAttempts(1)` turns retries off.
- A track change or a metadata refresh is a PUT, which the built-in retry loop never resends and the built-in transport never redirects. Under `WithHTTPClient`, your client's redirect policy decides whether a 307 or 308 sends it again.
- On the built-in transport, each attempt times out after 15 seconds without response headers, counted from when the request has been written, which makes a stalled attempt a retryable error. `WithTimeout` sets a per-request limit, 2 minutes by default, and a deadline on your context replaces it. Both count the time a `Paced` wait takes. Under `WithHTTPClient`, your client's own `Timeout` applies as well and can end a request first.
- A server's JSON answer is decoded under a cap, 10 MB by default and 40 MB for full section listings, both configurable. A body over its cap returns `*ResponseTooLargeError`, even where the decoder had already filled part of your result, so use a decoded value only when the call returns no error. An answer the client does not decode is drained up to a fixed bound and never judged by size.
- On a read that names a rating key, plexapi reports the item absent only when Plex said so, and Plex never says so. A missing item, an unserved route and a refresh of a missing key come back as the same 404, with the same body, byte for byte. That answer names no server, so another Plex server behind a wrong base URL writes it too.
- A 404 without a nonempty `X-Plex-Protocol` header is a `*StatusError`: something that is not your Plex server answered, or an intermediary stripped or blanked the header on a genuine Plex 404, which reads identically. So where code that handles `ErrRouteNotServed` stops firing behind a proxy, check the header before the base URL, as `docs/migrating.md` spells out.
- A 404 carrying a nonempty `X-Plex-Protocol` header on a call addressing a rating key is `*UnknownAnswerError`, which means the answer said only that this server does not hold the key. Decide a key is gone from a complete listing walk against the server you pinned with `Identity`'s `machineIdentifier`, never from one answer.
- A missing or wrong token is a 401, also a `*StatusError`, because Plex answers the existence question before the credential one.
- A GUID search (`ItemsByGUID`, `ShowForEpisodeGUID`) returns the matches Plex listed, and no match is a search result, never a verdict that an item is gone. Matches that disagree on their show are `ErrAmbiguousGUID`. A match whose `grandparentRatingKey` is set but is not a canonical rating key is `*UnknownAnswerError` with code 200, which renders no part of that key. A match that is not an episode names no show. None of the three is read as no match.
- A file search (`ItemsByFile`) returns only the items with a part whose file is exactly the path you asked for, because Plex matches the path as a case-insensitive substring. No match is an empty slice. An answer that does not show it holds every match, such as one with no `totalSize`, is `*UnknownAnswerError` with code 200, never a shorter or empty slice.
- An empty GUID is refused with an error before any request, because a search naming nothing to match would answer no rows and read exactly like a GUID the library holds no item for.
- A walk is the strongest absence evidence the API offers, and it is still not proof. `WalkSectionItems` reports what the section listed, and no listing answer carries the server's identity, so another Plex server behind a wrong base URL walks its own section. A section whose storage is unmounted lists zero rows with a 200. From offset 0, an envelope listing no row while counting zero ends the walk with no error, and one carrying no `totalSize` at all ends it on `StopEndUnconfirmed`. So a walk cannot tell you which server answered or whether the section was mounted.
- What a walk can tell you is whether it read the window it asked for out. An end with no error handed over every row at or past its `page.Start` that its answers advertised, each exactly once, as far as the listing's rows did not change under the read. `WalkHistory` weighs no count and claims less: from offset 0 it ends with no error only where its first answer listed no row under a `totalSize` of its own counting zero rows or more. [Walking a large listing](docs/walks.md) states both clauses and what a resumed walk needs besides.
- Any other end is an error: `*IncompleteReadError`, whose `Stop` field names which of seven stops happened, or a plain error for an answer or request that broke a rule `docs/walks.md` lists.
- The seven stops are:
  - `StopNoTotal`, rows under no `totalSize`;
  - `StopBelowTotal`, no row below a count the read had weighed;
  - `StopRowLimit`, more rows than `WithMaxListRows` lets a read accumulate;
  - `StopNoProgress`, every offset answered with the same rows, on a route whose rows name themselves;
  - `StopUnidentified`, a row handed over twice on a route whose rows name themselves;
  - `StopWindowUnconfirmed`, a read resumed at a nonzero `page.Start` whose first answer named another `offset`, or none;
  - `StopEndUnconfirmed`, no row where no count of the read places what it handed over, a first answer carrying no `totalSize` included, from offset 0 or an offset its first answer named.
- `StopRowLimit` and `StopNoProgress` end a counted listing or an uncounted one. `StopNoTotal` and `StopBelowTotal` are built against a count the read weighed, so a listing no answer of which carried one cannot reach them. `StopUnidentified` ends either on the section listing route, whose rows name themselves. `StopWindowUnconfirmed` ends only a read resumed at a nonzero offset, and `docs/walks.md` holds the table.
- The history route's rows do not name themselves, and its count is unmeasured under a filter. So that walk ends on `StopEndUnconfirmed`, the row cap, or `StopWindowUnconfirmed` where it was resumed at a nonzero offset its first answer did not name. It ends with no error only where a first answer listing no row under a `totalSize` of its own counting zero rows or more came back from offset 0, or named the offset asked for.
- A server that advertises no count at all is paged out row by row. It ends on `StopEndUnconfirmed` where it answers no row, the read's first answer included, from offset 0 or an offset that answer named. The `totalSize` field is what would have measured that emptiness. A resumed read whose first answer names no offset reports `StopWindowUnconfirmed` in place of that end, first answer or later; a read the row cap or a repeated page stops reports that reason instead. `WalkSectionItems`, `SectionItems` and `WalkHistory` hand such a server's rows over and report that no count placed them.
- `UpdatedSince` needs a count to bound an endless listing. Only its first answer listing no row under none reports `StopEndUnconfirmed`; every other answer under no count, rows or no rows, ends it with a plain error and hands no row over. Two reads refuse such an answer outright rather than reading on to that stop. `SectionItemsPage` reports `StopNoTotal` for an envelope carrying none, the count being half of what it hands back.
- `CountSectionItems` is the second, a count being the whole of what it reads. An envelope carrying none is `*IncompleteReadError` with `StopNoTotal` where a row came with it, and `*UnknownAnswerError` with code 200 where none did, never the number 0.
- Every read with a typed decode target refuses an answer carrying no `MediaContainer` envelope (an empty body, `null`, `{}`) with `*UnknownAnswerError`: every typed read, the walk's own pages, the `Sections` call it starts from, `Identity` itself, and `GetInto`. So a wrong base URL or a non-Plex JSON origin cannot empty your index through any of them, nor let `Identity` hand back an empty `machineIdentifier` as the server you pinned. An envelope that lists no row decodes as zero rows rather than a refusal; whether a read reports that as a listing holding nothing is the count question above.
- Two reads sit outside that rule. `Get` decodes into a result of your own and judges no answer's shape, so verifying a payload arrived is yours; read through `GetInto` to have the library do it. The plex.tv `SharedServers` call answers an empty list with an empty body in place of an empty `<MediaContainer/>`, so an empty body there is zero shared users with a nil error.
- Pin the server with `Identity`'s `machineIdentifier`, and read a section that walks empty, or far shorter than before, as a fault to investigate rather than as items that went away.
- `*UnknownAnswerError` is transient for a read's 404 and not for a write's or for a 200. A read's 404 can change: a remounted section, a finished scan or a corrected base URL makes the same request answer differently, and the client never retries a 404 itself, so your own attempt budget bounds how often you re-ask.
- A write's 404 (`SetAudioStream`, `SetSubtitleStream`, `DisableSubtitles`, `RefreshMetadata`) is not transient, because the write's outcome is unknown and a retry wrapper reading that flag must not re-send a mutation whose effect may already have landed. Re-read what the part or key holds instead. The same goes for a write's 200 with content and without Plex's `X-Plex-Protocol` header, which is `*UnknownAnswerError` too.
- A 200 that did not hold the key cannot change: Plex answered completely, so the identical request decodes the identical rows. Neither answer is absence, and the 200's `IsTransient` being false is not absence either: another Plex server behind a wrong base URL answers a by-key read the same way. So check which server answered, with `Identity`'s `machineIdentifier`, before you re-ask, and conclude a key is gone only from a complete listing walk against that pinned server.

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
