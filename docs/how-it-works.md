# How plexapi works

This page covers each call, the errors and how the token is protected, for developers who build on plexapi. The generated reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/plexapi/v4).

The requests go through [outbound](https://pkg.go.dev/github.com/cplieger/go/outbound). `rest` and `httpclient` below are its packages.

## Library calls

- `Sections` lists the library sections with their folders, as the server sees them.
- `SectionItems(key)` reads all items of a section and holds them in memory. `WalkSectionItems(key, type, page)` yields them one by one. [Walking a large list](walks.md) says what they prove.
- `CountSectionItems(key, type)` reads how many there are. An answer without a count is an error, never 0.
- `Metadata(key)` reads one item, a movie, show, season or episode, with its files and streams.
- `ItemsByFile(key, type, path)` reads the items of a section that have a file. `path` is the file as the server sees it, so map your own path onto a folder of `Section.Locations` first. Two episodes in one file are two items. Plex finds any path that contains this one, in any letter case, so plexapi keeps only the items with exactly this file. No match is an empty list. An answer that may lack a match, such as one with more than 100, is an error.
- `ShowForEpisodeGUID(guid)` reads the key of the show an episode belongs to now, `""` if the server finds none.
- `RefreshMetadata(key)` asks Plex to read one item again.

`type` is `MetadataTypeMovie`, `MetadataTypeEpisode`, or 0 for what Plex lists by itself: the movies of a movie section and the shows of a show section.

## Sessions, history and server calls

- `Sessions` reads what plays now. Only the owner's token may.
- `WalkHistory(since, page)` yields what was played, oldest first. A row without a rating key is a play of an item that was deleted. A history key above 512 bytes is left out.
- `Activities` reads the tasks the server runs. A progress of -1 is one Plex cannot tell.
- `UpdateStatus` reads what the server knows of an update. The download links are left out, because Plex puts the server's token in them.
- `Identity` reads which server answers. `AdminAccount` reads the owner's account, which is always number 1.
- `Providers` reads the duration and the storage of each library.
- `StatisticsResources` and `StatisticsBandwidth` need Plex Pass. Without it they are `ErrRouteNotServed`.

## Types of your own

`FetchMetadata[T]` reads a list into your own type and `FetchMetadataByKey[T]` one item. The lists are what these name:

- `SessionsPath()`: what plays now.
- `HistoryPath(since)`: what was played, newest first, in one answer.
- `RecentlyAddedPath(key, type, since)`: what was added to a section, newest first, in one answer. Plex keeps the time when a file is replaced by a better one, so that is not in it.
- `ChildrenPath(key)`: the seasons of a show or the episodes of a season.
- `AllLeavesPath(key)`: every episode of a show.

One answer does not say whether it is the whole list. Where that matters, use a walk.

`GetInto` reads any other route without a query into the `MC` envelope. These are generic methods, which an interface cannot have: wrap them in methods of your own to replace the client in a test.

`FlexInt` reads a number that Plex sends as `12` or `"12"`, and `FlexBool` a flag that it sends in several ways. A flag that cannot be read is false with `Valid` false and costs no other field.

## Track changes

Plex keeps the chosen audio and subtitle track for each user. A change counts for the user whose token sent it, and `Metadata` shows the choice of the user whose token read it. So use a client from `ForToken` for another user. `NewTV(token).SharedServers(machineIdentifier)` gives the token of every user the server is shared with. A `StreamID` of 0 turns the subtitles off.

## Pacing

Under `Paced(ctx, wait)` every try of a request calls `wait` first, a second try and each page of a walk included. `wait` must return when its context ends, and the request then ends unsent. The wait does not count against the `Timeout` of your `http.Client`, but it does against a deadline of the context. A redirect and Go's own second try on a broken connection do not wait again.

## Errors

Each error of a call begins with the method and the route as it is written here, such as `GET /library/metadata/{key}`. `httpclient.IsTransient(err)` says whether trying again can help.

| What happened | Error |
| --- | --- |
| A status that is not 2xx | `*rest.RefusedError` with a `*httpclient.StatusError` in it. `Code` is the status: 401 for a wrong token, 404 for an unknown item, section or part |
| Plex's own 404 for a route that names none of these | `ErrRouteNotServed`, with the `*rest.RefusedError` in it |
| A redirect to somewhere that is not below the address, for a read | `*httpclient.RedirectRefusedError` |
| No connection, or one that broke off | what `httpclient` says of it; `httpclient.CauseOf(err)` names the cause, and `errors.Is(err, rest.ErrNotSent)` says that nothing was sent |
| An answer that no Plex server writes, such as a sign-in page, one without the `MediaContainer` envelope, without the item asked for or without a count | `*rest.AnswerError`, with the place in `Field` |
| An answer that is too long | `*httpclient.ResponseTooLargeError` |
| A list read page by page that may lack rows | `*IncompleteReadError`, after the rows that came. [Walking a large list](walks.md) lists its stops |
| An address `New` does not take | `rest.ErrAddress` |
| A token `New`, `ForToken` or `NewTV` does not take | `ErrKey` |
| A rating key, page, file or GUID a call does not take, so nothing was sent | `ErrArgument` |

Match a type with `errors.AsType` and a value with `errors.Is`.

No error says that an item is gone. Plex answers the same 404, byte for byte, for an item it does not hold and for a route it does not serve, and even without a token. Another Plex server behind a wrong address answers so too. To decide that an item is gone, read its section to the end with a walk, from the server whose `Identity` you know.

plexapi tells Plex's own 404 by its page, which is the same in every recorded answer. A 404 of a proxy or of another site is not `ErrRouteNotServed`: look at the address and the proxy.

An answer is read to at most 10 MiB, a list of a section and `RecentlyAddedPath` to 40 MiB. The history has the smaller limit on purpose: if Plex ignored its filter and sent everything, that is an error.

## What is tried again

A read is tried three times in all, after:

- a 408 and every 5xx other than 501, 505, 506, 508, 510 and 511
- a network error that can pass, an answer that broke off included
- the end of your `http.Client`'s own `Timeout`, which bounds one try

The first wait is up to a second and each later one doubles, unless `Retry-After` sets it. The options of `New` change this, such as `httpclient.WithMaxAttempts(1)`. A 429 is tried again only with `httpclient.WithRateLimitRetry`. The end of the call's context ends everything: put the budget of the whole call there.

`SetAudioStream`, `SetSubtitleStream` and `RefreshMetadata` are sent once.

## The token

- The token goes in the `X-Plex-Token` header only, never in a query string.
- `New` refuses an empty token and one holding a space or any byte outside printable ASCII.
- `New` accepts only an `http://` or `https://` address with a host. It refuses one with a user, a password, a query or a fragment.
- A read follows a redirect only below the address you gave, its path included, and a write follows none. So the token reaches no other server, and no write is sent twice.
- `Unencrypted` reports an `http://` address of another machine, where the token crosses the network in the clear. `localhost`, a loopback address and a name without a dot, such as the container name `plex`, count as this machine.
- The token is a [masked](https://pkg.go.dev/github.com/cplieger/go/core/masked) `Secret`, and so is each `SharedServer.AccessToken`. Printing, logging or JSON-encoding one, a `Client` or a struct holding it never shows it.
- The text of an error shows no token, address, argument or anything of an answer. An error taken out of it with `errors.As` or `errors.Unwrap`, such as a `*net.DNSError` or what the JSON reader said, can: log the error of the call itself.
- `GetInto` refuses a route with a query, because Plex takes the token there too and an error names the route.

The `http.Client` you pass decides about certificates and the proxy. `httpclient.New` from outbound checks certificates against the system's store, and `httpclient.CATransport` against a private CA. Over an `http://` address the token reaches a proxy in the clear, so keep a local server out of it, for example in `NO_PROXY`.

Go's own HTTP/2 transport may send a write again when the server refuses a stream before processing it.
