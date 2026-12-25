# plexapi: Go client for Plex Media Server

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/plexapi/v4.svg)](https://pkg.go.dev/github.com/cplieger/plexapi/v4) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/plexapi)](https://github.com/cplieger/plexapi/blob/main/go.mod)

plexapi lets your Go tool read a Plex Media Server and set each user's audio and subtitle tracks.

It replaces the Plex client you would otherwise write, with its token header, JSON envelope, retries, size limits and paging. You supply the token, because it has no sign-in flow. It depends on [core](https://github.com/cplieger/go/tree/dev/core) and [outbound](https://github.com/cplieger/go/tree/dev/outbound) by the same author and is licensed under Apache-2.0.

## Why use it

plexapi is built for Go tools that run beside a Plex Media Server, such as exporters and sync services.

- It reads library items, live sessions, watch history, server statistics and a server's shared users.
- It sets a user's audio or subtitle track with that user's token. A change is sent once.
- A list read page by page says when it may lack rows, so a cut list never looks complete.
- The token travels only in the `X-Plex-Token` header, goes to no other server and appears in no error.
- `plextest` is a fake Plex server for your own tests.

Consider [go-plex-client](https://github.com/jrudio/go-plex-client) if your tool reacts to live WebSocket events, marks items watched or gets a token through the plex.tv/link PIN flow. Consider [plexgo](https://github.com/LukeHagar/plexgo) if you need the whole Plex Media Server and plex.tv API from a generated SDK.

## Install

```sh
go get github.com/cplieger/plexapi/v4@latest
```

## Usage

```go
client, err := plexapi.New("http://plex:32400", masked.NewSecret(token), httpclient.New(30*time.Second))
if err != nil {
	return err
}

// Every episode of a section, 500 per request.
for ep, err := range client.WalkSectionItems(ctx, "2", plexapi.MetadataTypeEpisode, plexapi.Page{Size: 500}) {
	if err != nil {
		return err // a *plexapi.IncompleteReadError: some episodes may be missing
	}
	index(ep)
}

// One item, whatever its kind, with its files and streams.
item, err := client.Metadata(ctx, "49915")

// Plex records a track choice for the user whose token sent it. plex.tv gives
// the token of each user the server is shared with.
tv, err := plexapi.NewTV(client.Token(), httpclient.New(30*time.Second))
users, err := tv.SharedServers(ctx, machineIdentifier)
user, err := client.ForToken(users[0].AccessToken)
err = user.SetSubtitleStream(ctx, plexapi.StreamSelection{PartID: partID, StreamID: streamID})
```

A server that a reverse proxy publishes under a path, such as `/plex`, takes that path in the address.

The `http.Client` is yours: it decides about the proxy, the certificates and how long one try may take. `httpclient.New` from [outbound](https://pkg.go.dev/github.com/cplieger/go/outbound/httpclient) makes one that reads no environment variable. This one goes through the proxy of `HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY`:

```go
proxy, err := httpclient.ProxyFromEnv(os.LookupEnv)
if err != nil {
	return err // names the malformed variable, never its value
}
client, err := plexapi.New(address, token, httpclient.New(30*time.Second, httpclient.WithProxy(proxy)))
```

For a Plex server with a certificate of its own, trust that one with `httpclient.CATransport`.

## API

- `New(address, token, client, opts...)` makes a client, and `NewTV(token, client, opts...)` one for plex.tv. The options are those of outbound's `httpclient`, such as `WithMaxAttempts`, `WithBaseDelay`, `WithLogger` and `WithObserver`, and change how a read is tried again.
- `Sections`, `SectionItems`, `WalkSectionItems`, `CountSectionItems`, `Metadata`, `ItemsByFile` and `ShowForEpisodeGUID` read the library.
- `Sessions`, `WalkHistory`, `Activities`, `UpdateStatus`, `Identity`, `AdminAccount`, `Providers`, `StatisticsResources` and `StatisticsBandwidth` read the server.
- `SetAudioStream`, `SetSubtitleStream` and `RefreshMetadata` write to it.
- `FetchMetadata` reads what `SessionsPath`, `HistoryPath`, `RecentlyAddedPath`, `ChildrenPath` or `AllLeavesPath` names into a type of your own, and `FetchMetadataByKey` one item. `GetInto` reads any other route.
- `Paced` makes every try under a context wait for its turn.
- A status that is not 2xx is a `*rest.RefusedError` with the `*httpclient.StatusError` in it, and `ErrRouteNotServed` too where Plex says that it lacks the route. An answer that is none of Plex is a `*rest.AnswerError`, and a list that may lack rows an `*IncompleteReadError`. A refused token or argument is `ErrKey` or `ErrArgument`.

[How plexapi works](docs/how-it-works.md) covers each call and error. The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/plexapi/v4).

## How it protects the token

- The token goes in the `X-Plex-Token` header only, never in a query string.
- A read follows a redirect only below the address you gave, and a write follows none.
- `Unencrypted` reports whether the token crosses a network in the clear, so your app can say so.
- The token is a `masked.Secret`, so printing or logging it renders `[redacted]`. No error shows the token, the address or an argument.

[How plexapi works](docs/how-it-works.md#the-token) lists every rule.

## What it leaves out

- Editing metadata, deleting items and starting library scans.
- WebSocket notifications. Dial with the address, the token and the transport you gave `New`.
- The rest of the plex.tv account, such as devices, friends and PINs.
- Caching.

## Documentation

- [How plexapi works](docs/how-it-works.md), for each call, the errors and the token.
- [Walking a large list](docs/walks.md), for what a paged read proves and when it stops.
- [Testing with plextest](docs/testing.md), for code that reads Plex.
- [Upgrading](docs/migrating.md), for what each release asks you to change.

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
