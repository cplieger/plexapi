# How plexapi works

This page covers the contract of each plexapi call group, for developers who need the defaults, the read caps, the types and the error classes before they build on it. The generated reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/plexapi/v4).

## Building a client

`New(baseURL, token, ...Option)` checks that the base URL uses `http` or `https` and names a host, then builds the transport. The token is a `masked.Secret` from `github.com/cplieger/go/masked`, so passing the token and the URL in the wrong order is a compile error, and no printer shows it: `fmt`, `log/slog` and `encoding/json` render a `masked.Secret` as `[redacted]`, and a printed client shows no part of its token. `ForToken` and `NewTV` take a `masked.Secret` too. The client reveals the token only into the `X-Plex-Token` header.

| Option | Default | What it sets |
| --- | --- | --- |
| `WithCACertPEM(pem)` | the OS trust store | The CA certificates to trust, for a server behind a self-signed or private CA. Your code reads the PEM file |
| `WithMaxAttempts(n)` | 3 | Total attempts per GET, the first one included. 1 turns retries off |
| `WithBaseDelay(d)` | 200 ms | The first retry backoff |
| `WithTimeout(d)` | 2 minutes | The per-request limit, used only when the context has no deadline |
| `WithMaxBodyBytes(n)` | 10 MB | The read cap for metadata, sessions, history and server information. A value of 0 or less is ignored |
| `WithMaxListBodyBytes(n)` | 40 MB | The read cap for full section listings. A value of 0 or less is ignored |
| `WithMaxListRows(n)` | 200,000 (`DefaultMaxListRows`) | The rows one paged listing read may go on accumulating, counted from its own `page.Start`. A value of 0 or less is ignored |
| `WithLogger(l)` | `slog.Default()` | Where the client's own warnings go, the plain-HTTP warning and the over-cap warning |
| `WithOnRetry(fn)` | none | A hook called on each retry, for a retry counter |
| `WithHTTPClient(hc)` | the built-in transport | Your own `*http.Client`, which replaces the retries, the CA pin and the redirect policy entirely. Meant for tests |

`ForToken(token)` returns a client for the same server and connection pool with a different token. Use it for track changes, which Plex records against the user whose token sent the request.

`BaseURL()` returns a copy of the server URL, so changing it never retargets the client. `Token()` returns the token as a `masked.Secret`, for comparing tokens with `Equal`, building the plex.tv client or authenticating your own WebSocket dial with `Token().Reveal()` in its `X-Plex-Token` header. Never put the revealed text in a URL.

`BaseTransport()` returns an independent copy of the hardened transport, with the same CA trust and per-attempt header timeout and without the retry layer. `RedirectPolicy()` returns the redirect function. Together they let your own WebSocket dialer keep the CA pin and refuse redirects. `BaseTransport()` returns nil under `WithHTTPClient`, and `RedirectPolicy()` returns nil when that client sets none.

## Protecting the token

The token grants full access to the server. On every request the client applies four protections itself, whatever transport carries the request:

- It sends the token only in the `X-Plex-Token` header, never in a query string.
- It rejects an absolute or scheme-relative request path before it builds the request, because resolving one would point the request at another host.
- It checks that a rating key is a plain decimal number before it goes into a URL.
- It reduces a transport error to its cause, so error text never holds a full request URL.
- It names the rule a refused address or path broke and renders no part of it, and the path an error does name is the route alone, with the query string stripped. The query is all that is stripped: a path a caller builds is rendered as written, so a credential pasted into one of its route segments still reaches the error, while the one route the library builds from an argument, `TV.SharedServers`, names a placeholder for that segment. Plex accepts the token as a query parameter too, so a base URL, a hand-built path or a key you pass can carry the credential, and this text reaches your logs.

The built-in transport also refuses every redirect, because Go forwards custom headers on a cross-origin redirect.

With a pinned CA, TLS verification stays on, trusts only the CA you supply and requires TLS 1.2 or later. The built-in transport has no option that turns verification off.

Redirect refusal, the CA pin, the retries and the per-attempt timeout belong to the built-in transport. A client you pass with `WithHTTPClient` replaces all four, so that client must refuse redirects and verify TLS itself. The four protections in the list above and the plain-HTTP warning still apply, because the client applies them itself, outside any transport.

`New` logs one warning when the base URL is plain `http://` to a host that is not local, because the token would travel unencrypted. `localhost`, a loopback IP address and a hostname without a dot, such as a Docker container name, count as local. For a server reached from outside your network, put a TLS proxy in front of Plex and use `https://`.

## Retries and timeouts

GET requests go through a retry layer from httpclient. It retries 408, 429 and 5xx answers other than 501, 505, 506, 508, 510 and 511, whose answer repeats, and transient network errors with jittered exponential backoff, and it honors `Retry-After` on each of those answers. That is httpclient's one status rule, `IsRetryableStatus`, which `StatusError.IsTransient` also follows. A PUT is never retried, so a track change or a metadata refresh is sent at most once per call.

Each attempt times out after 15 seconds without response headers. That turns a stalled attempt into a retryable error instead of one that hangs the whole sequence. `WithTimeout` applies only when your context has no deadline, and your own deadline is always the budget for the whole call.

## Read caps

Every response body is capped before it is decoded. Section listings, from `SectionItems`, `SectionItemsPage`, `WalkSectionItems`, `RecentlyAdded` and `UpdatedSince`, use the list cap. Everything else uses the general cap, `CountSectionItems` included, because its one-row request is no listing. A call takes the cap from the type of the path it reads, a `Path` or a `ListPath`, so no call picks one of its own. A body over its cap returns `*ResponseTooLargeError` with the method, the route and the limit, and the client logs one warning, `plexapi: response exceeded read cap`, through its logger. A cut-off body is never decoded.

Beside those two body caps a paged listing read carries a row cap, `WithMaxListRows`, defaulting to `DefaultMaxListRows`. It bounds the rows one read may go on accumulating rather than the size of any one body. A read asked to pass it ends on `*IncompleteReadError` with `StopRowLimit` ([When a read is asked to hold too many rows](walks.md#when-a-read-is-asked-to-hold-too-many-rows)).

Watch history uses the general cap on purpose, in `WalkHistory` too. If Plex ignored the history filter and sent the full history, the cap turns that into an error instead of a large decode.

## Library calls

- `Sections` lists every library section. Filter by `Section.Type`, comparing with `SectionTypeMovie` or `SectionTypeShow`. A 200 carrying no `MediaContainer` envelope at all, which an empty body, `null` and `{}` all are, holds no section list and is `*UnknownAnswerError` with code 200, as it is on every read with a typed decode target: a wrong base URL or a JSON origin that is not Plex answers that way, and a listing walk starts here, so an index rebuilt from it would be emptied by it. An envelope carrying no `Directory` rows is a complete answer and stays zero sections with a nil error, because a server genuinely holding no section writes exactly that; it names no server either, so pin it with `Identity`'s `machineIdentifier` before reading an empty section list, or one far shorter than before, as a library that lost its content.
- `SectionItems(key)` lists every item in a section, with rating keys, titles, years and GUIDs. It pages the section out internally, so a section larger than one capped answer comes back whole. It reports the same ends as `WalkSectionItems`: an answer that stopped the read short of what the server counted is `*IncompleteReadError`, not a short slice. The memory it needs is the section's rows; read a large section through `WalkSectionItems` to stream it instead.
- `RecentlyAdded(key, type, sinceUnix)` lists a section's items of one metadata type added since a time, newest first. Plex keeps `addedAt` when a file is upgraded, so an upgraded item does not show here. `UpdatedSince` finds it. It reads its window in one capped answer and reports no completeness, because no capture measures whether this route's `addedAt` offsets compose. Read the section out with `WalkSectionItems` where a short answer has to be told from a whole one.
- `Metadata(key)` returns one item. The same call returns a movie, show, season or episode, depending on the key. It returns the item only when the answer's envelope holds the key you asked for. An empty body, `null`, `{}`, an envelope with no rows and a row carrying another key are all `*UnknownAnswerError`, and so is a 404: Plex's answer never says the item is gone. `FetchMetadataByKey[T](key)` is the same read into your own row type.
- `RefreshMetadata(key)` sends `PUT /library/metadata/<key>/refresh` once, asking Plex to refresh one item's metadata. A malformed key returns the rating-key error and sends nothing. A 404 is `*UnknownAnswerError`, because Plex answers a refresh of a key it does not hold exactly as it answers a route it does not serve.
- `Children(key)` returns a show's seasons or a season's episodes. `AllLeaves(key)` returns every episode of a show.
- `ItemsByGUID(guid)` returns every item matching an external ID such as `imdb://tt0903747` or `plex://episode/<hash>`. An unknown GUID returns an empty slice, which is a search result and not a verdict that an item is gone. An empty GUID is refused with an error before any request: it names nothing to match, and zero rows read at a caller exactly like a GUID the library holds no item for.
- `ShowForEpisodeGUID(guid)` returns the rating key of the show that holds an episode. It returns `""` when no match named a show: either nothing matched, or what matched is not an episode, because a movie or show row carries no `grandparentRatingKey`. Matches belonging to different shows return `ErrAmbiguousGUID`, and a match whose show key is set but is not a rating key is `*UnknownAnswerError` with code 200, because the library will not guess which show such an answer named. Both errors name the search's route rather than the GUID you searched, because the GUID is your own argument and a value a caller passes can carry a credential into your logs. The refused show key is not named either, because a server or a proxy wrote that text. An empty GUID is refused as `ItemsByGUID` refuses it.
- `SectionItemsPage(key, type, page)` returns one page of a section, with each row's external `Guid` array, and the section's `totalSize`. An answer carrying no `totalSize` is `*IncompleteReadError` rather than a total of 0, whether it listed a row or not. A `totalSize` below the rows the answer listed, a negative one included, is the wire fault the walks report. A `Page` names the offset of the first row (`Start`) and the number of rows (`Size`). `type` 0 is unfiltered, as in `CountSectionItems`, and `MetadataTypeMovie` (1) and `MetadataTypeEpisode` (4) select a movie section's movies and a show section's episodes.
- `WalkSectionItems(key, type, page, wait)` reads a whole section and `UpdatedSince(key, type, sinceUnix, size, wait)` reads the items changed since a time, a few items per request. [Walking a large listing](walks.md) covers both.
- `CountSectionItems(key, type)` returns the number of items in a section, filtered to one metadata type, or unfiltered when `type` is 0. It reads the `totalSize` field of a one-item page, because Plex leaves the total-size header empty on type-filtered queries. An answer that lists a row under no `totalSize` counts nothing, `*IncompleteReadError`, rather than 0, and a `totalSize` below the rows it listed, a negative one included, is the wire fault the walks report.

## Sessions, history and server calls

- `Sessions()` returns what is playing now. Session items carry `User`, `Player`, `Session`, `TranscodeSession` and the media graph. A direct-play session has no `TranscodeSession`.
- `History(sinceUnix)` returns watch history since a time, newest first, filtered by the server. It reads one capped answer and reports no completeness, so a short answer cannot be told from a whole one; page history with `WalkHistory` where that matters.
- `WalkHistory(sinceUnix, page, wait)` returns an iterator over watch history since a time, oldest first, one page at a time. Plays recorded during the walk come after the read position, so earlier pages do not shift. It fails and calls `wait` as [`WalkSectionItems`](walks.md#paging-by-offset) does. It weighs no count, so from offset 0 it ends with no error only where its first answer listed no row under a `totalSize` of its own, 0 or more. At offset 0 or an offset its first answer named, it reports `StopEndUnconfirmed` where a later answer lists none or none carried that field, `StopWindowUnconfirmed` otherwise.
- Each `HistoryEntry` holds the rating key, account ID, view time and history key as Plex sent them. A rating key can be empty and a missing view time reads as 0, so your code decides which rows to use. A history key longer than 512 bytes is left empty.
- `Activities()` returns the server's running background tasks, such as a library scan or credits detection. `Progress` is a percentage, -1 when Plex cannot tell and nil when absent. `LibrarySectionID` is the section the task works on, empty for a server-wide task.
- `UpdateStatus()` returns the server's last update check and the releases it found, with their state. It returns `ErrRouteNotServed` when the server has no updater. Download links are left out, because Plex puts the server token in them.
- `Identity()` returns the server name, machine ID, version, platform, Plex Pass status and active transcode count.
- `Accounts()` returns the server's local accounts, the IDs history entries refer to. `AdminAccount()` returns the owner, which is always account ID 1.
- `Providers()` returns duration and storage totals per library.
- `StatisticsResources(timespan)` and `StatisticsBandwidth(timespan)` return CPU, memory and bandwidth samples. They need Plex Pass and return `ErrRouteNotServed` without it, so a caller can skip them cleanly.

History, recently-added and updated-since filters write Plex's comparison with one literal, unencoded `>`, as in `viewedAt>=1700000000`. Plex ignores a doubled or URL-encoded operator and returns the full unfiltered set, so the tests pin the literal form.

## Track changes

`SetAudioStream` and `SetSubtitleStream` take a `StreamSelection{PartID, StreamID}`. The two IDs are a struct so they cannot be swapped by mistake. Both are required. Part 0 is not a Plex part, so a zero `StreamSelection` reaches the server and is refused there. `DisableSubtitles(partID)` turns subtitles off.

Plex stores track selection per user. A track change is recorded against the user whose token sent it, and a change by one user does not alter another user's existing selection. `Metadata` returns the token's own user's selection in `Stream.Selected`, so read or change another user's tracks with a client from `ForToken` holding that user's token. Each `Sessions` item shows the selection of the user playing it, and only the server owner's token can read `Sessions`. Plex sends `selected` and `default` only when they are true, and one part can mark more than one subtitle stream as default.

## The plex.tv client

`NewTV(token)` returns a client for plex.tv, and `SharedServers(machineID)` lists the users a server is shared with, each with a user-scoped access token held as a `masked.Secret`, which `ForToken` takes as it is. Its built-in HTTP client has a 30-second timeout, refuses redirects, verifies TLS against the OS trust store and does not retry.

The answer is XML, read under the 10 MB cap and checked by xmlx against fixed size and depth limits before it is parsed. An empty body returns zero servers rather than an error, because plex.tv answers one in place of an empty `<MediaContainer/>`. The envelope check the Errors section below describes does not reach it: that check follows the `MC` envelope the JSON reads decode through, and this answer is XML, so nothing in it says an envelope was asked for. `WithTVHTTPClient` and `WithTVBaseURL` replace the client and the address, for tests. A client passed with `WithTVHTTPClient` must set its own timeout and refuse redirects itself.

## Path builders and your own types

The path builders own every endpoint path the typed calls use, the rating-key check and the literal filter operator:

- `SessionsPath()`, `SectionsPath()` and `HistoryPath(sinceUnix)` return a `Path`.
- `RawPath(path)` returns an unclassified `Path` for an endpoint no builder models.
- `ChildrenPath(key)` and `AllLeavesPath(key)` check the key, then return a `Path`. There is no builder for one item's own metadata path: an answer to a single-item read is an answer only when it holds the asked key, and a fetcher decoding straight into your row type would read an empty body or another key as zero rows. `FetchMetadataByKey(ctx, key)` builds that path itself and does the key check, `Metadata` is the same read into `Item`, and `RawPath` is the knowing way round both, with the key check yours and its 404 still the unknown answer.
- `HistoryPagePath(sinceUnix, page)` checks the page, then returns a `Path` for one page of history, oldest first.
- `SectionItemsPath(key)`, `SectionItemsPagePath(key, type, page)` and `RecentlyAddedPath(key, type, sinceUnix)` check their arguments, then return a `ListPath`.
- `UpdatedSincePath(key, type, sinceUnix)` returns the `ListPath` of a section's items updated at or after a time, oldest change first, asking for each row's external `Guid` array as every section listing read does. It refuses a malformed key, a type other than `MetadataTypeMovie` or `MetadataTypeEpisode`, and a negative time.

A `Path` decodes under the general cap and a `ListPath` under the list cap. `FetchMetadata[T]` and `FetchDirectory[T]` accept a `Path`, and `FetchMetadataList[T]` accepts only a `ListPath`, so using the wrong cap is a compile error. They decode the response into your own type `T` over the same transport. `FetchMetadataByKey[T](ctx, key)` takes a rating key instead of a path, because reading one item means building the single-item path and checking the answer holds that key. Every one of them requires the `MediaContainer` envelope its rows live in: an answer carrying none holds no row list, which is not a row list holding nothing, so it is `*UnknownAnswerError` with code 200 rather than an empty slice. `RawListPath("/x")` is `RawPath`'s list-cap half, for a hand-built listing whose answer would outgrow the general cap; it classifies nothing either, so its 404 is the unknown answer too. Use them when your tool has its own data model, instead of building paths by hand.

Each value also carries what its path names, so a 404 for it reads the same way whichever call sent it. A path from a builder that validated a rating key, which is every `ListPath` and both `ChildrenPath` and `AllLeavesPath`, answers `*UnknownAnswerError`. So does a path from `RawPath`: nothing classified it, and that is the one class a caller can neither read as absence nor degrade away, so a single-item path you build by hand cannot land on a degradation arm. Only a path from a builder whose endpoint names no object, and a path you hand to `Get` or `GetInto`, answer `ErrRouteNotServed`. On a listing or a route, checking what a decoded row holds stays yours, because `T` is your type; on a by-key read, `FetchMetadataByKey` does the key check, and classifying the 404 is never yours.

A zero `Path` or `ListPath` is refused with an error before anything is sent, and so is an empty path handed to `Get` or `GetInto`. An empty path resolves to the server root, the route `Identity` reads, which answers 200 with an envelope holding no rows: decoding that answer would hand you zero rows with a nil error, which is the absence-shaped silence this library refuses to produce. The row-returning fetchers (`FetchMetadata`, `FetchMetadataList`, `FetchDirectory`, and `Metadata` and `FetchMetadataByKey` behind them) therefore refuse every path that resolves to the root, not only the empty one: `RawPath("/")`, `RawPath(".")`, `RawPath("./")` and the relative forms that climb back to it are all refused by their resolved target rather than their spelling. `Get` and `GetInto` are not guarded that way, because `Identity` reads the root through `GetInto` and a route call returns no rows of the library's own. An unset descriptor field, a missed map lookup or a configured path reduced to nothing is a programming error, not a server answer, so it is reported as one rather than classified.

The four are generic methods, which Go 1.27 added, and Go does not allow a generic method in an interface. If you mock the client, wrap them in non-generic methods of your own.

`GetInto[T](ctx, path, &mc)` reaches an endpoint no typed call covers, with the same path check, read cap and transport as the typed calls. Its target is `*MC[T]`, so it takes the same envelope check they take: an answer carrying no `MediaContainer` at all is `*UnknownAnswerError` with code 200.

`Get(ctx, path, &result)` is the same read into a result of your own. It decodes what the server sent and judges no answer's shape, so verifying a payload arrived at all is yours: Plex answers 200 with no payload on real endpoints, and an empty body decodes nothing and returns a nil error, leaving your result at the zero value it already held. Use `GetInto` when the answer is enveloped, which is every Plex JSON answer that carries one.

## Types

- `MC[T]` is the `MediaContainer` envelope Plex wraps every JSON answer in, for decoding with `GetInto`, which refuses an answer carrying no envelope at all whatever `T` is.
- `Item` is Plex's one shape for library entries, sessions and history rows, with different fields filled in by each endpoint.
- `FlexInt` reads a field Plex sends as either a number or a quoted string. Null, a missing field and an empty string read as 0. `FlexInt64` does the same for sizes and timestamps.
- `FlexBool` reads a flag Plex sends as `true`/`false`, `0`/`1` or the same values quoted. Any other value reads as false with `Valid()` false, and never fails the decode, because one malformed session field would otherwise lose the whole answer. It only decodes, so encoding one writes `{}`.
- `Item.AddedAt` and `Item.UpdatedAt` are Unix seconds, 0 when Plex leaves them out. An upgraded file keeps its `AddedAt` and moves its `UpdatedAt`.
- Fields that can be missing are pointers that stay nil when Plex leaves them out: `Item.LastViewedAt` and `Item.ViewCount`, `Part.Size`, `Section.ScannedAt`, and the `TranscodeHwRequested` and `TranscodeHwFullPipeline` flags on `TranscodeSession`. A part with no size is never read as a zero-byte file. `LastViewedAt` and `ViewCount` are the watch state of the account whose token made the request.
- `RatingKey` is an item or section key, checked to be a decimal from 1 to the int64 maximum, with no sign and no leading zero.
- `Page` selects one page of a paged listing. `Start` is the offset of the first row and `Size` the number of rows, more than 0.
- `Media`, `Part` and `Stream` are an item's media files, their parts and their audio, video and subtitle tracks. `Part.File` is the file's path as the server sees it, and two episodes stored in one file share it. `Stream.Key` is `/library/streams/<id>` for a subtitle Plex read from a sidecar file and empty for a track inside the media file. Plex gives no sidecar's path.
- `Section`, `ServerIdentity`, `Account`, `SharedServer` and the statistics types match their calls above.

Every `id` on `Media`, `Part` and `Stream` is a `FlexInt`, because `/status/sessions` sends those IDs quoted while the library endpoints send them bare. Convert with `int(part.ID)` to build a `StreamSelection`. `testdata/README.md` names the server version each recorded answer came from.

## Errors

On a read that names a rating key, plexapi reports the item absent only when Plex said so, and Plex never says so. A missing item, an unserved route and a refresh of a missing key come back from the server as the same 404, with the same `X-Plex-Protocol: 1.0` header and the same 85-byte body, byte for byte, and that answer names no server, so another Plex server behind a wrong base URL writes it too. `testdata/answers/` holds the recordings.

So no error below means "this item is gone", and a caller that decides a key is stale reads that from a complete listing walk, `WalkSectionItems`, against the server `Identity` pinned, never from one answer.

A GUID search (`ItemsByGUID`, `ShowForEpisodeGUID`) is not a by-key read: it returns the matches Plex listed, and no match is a search result, never a verdict that an item is gone. Matches that disagree on their show are `ErrAmbiguousGUID`, which the caller must not read as no match.

A credential fault is not one of those answers. Plex answers the existence question first: a key the server holds answers 401 without a usable token, and a key it does not hold answers 404 whatever token you send, including none. The recordings pin both.

A walk is the strongest absence evidence the API offers, and it is still not proof. `WalkSectionItems` reports what the section listed, and cannot tell you which server answered or whether the section was mounted. No listing answer carries the server's identity. So another Plex server behind a wrong base URL walks its own section, and a section whose storage is unmounted lists zero rows with a 200. Read from offset 0, an envelope listing no row while counting zero ends the walk with no error, and one carrying no `totalSize` at all ends it on `StopEndUnconfirmed`.

What a walk does tell you is whether it read the window it asked for out. An end with no error handed over every row its answers advertised at or past its `page.Start`, each exactly once. That holds as far as the listing's rows did not change under the read. Any error, `*IncompleteReadError` included, ends it incomplete. `WalkHistory` weighs no count and so claims less: from offset 0 it ends with no error only where its first answer listed no row under a `totalSize` of its own counting zero rows or more.

A section read that reached the advertised count while one row came twice ends on `StopUnidentified`. One resumed at a nonzero offset whose first answer did not name that offset ends on `StopWindowUnconfirmed` wherever it would otherwise end complete or on `StopEndUnconfirmed`. The history route has neither a measured row identity nor a measured count under its filter. So that walk reports its ends on `StopEndUnconfirmed`, the row cap and `StopWindowUnconfirmed`, the last where it was resumed at a nonzero offset its first answer did not name. Its `Total` is 0 whatever its answers advertised ([Walking a large listing](walks.md#did-the-walk-read-everything)).

A section read reports that same `StopEndUnconfirmed` where no answer of it carried a `totalSize`, from offset 0 or an offset its first answer named. The stop is about what the read weighed, not about which route it went to.

Pin the server with `Identity`'s `machineIdentifier`, and read a section that walks empty, or far shorter than before, as a fault to investigate rather than as items that went away.

- `*UnknownAnswerError` is returned when a call whose path names an object gets an answer that says nothing about it: a 404 from Plex, or a 200 whose envelope does not hold the rating key you asked for.
  - Every read with a typed decode target adds three more 200s:
    - an answer carrying no `MediaContainer` envelope at all, which carries no payload and so is not an envelope carrying nothing;
    - a body carrying data after its JSON value, which is two concatenated answers, a stream of JSON values or an envelope with an error page appended;
    - a non-empty body that starts no JSON value at all, which is whitespace alone and which a zero-byte body already answered this way;
    - on a GUID search (`ShowForEpisodeGUID`), a match naming its show by a key that is not a canonical rating key.
  - A wrong base URL or a proxy writes each of them where a Plex server writes exactly one JSON value. A read that answers rows would otherwise decode it as a row list holding no rows, and `Identity`, `Providers` and `UpdateStatus` as their value's zero.
  - The named object is an item, a section or, on a stream write (`SetAudioStream`, `SetSubtitleStream`, `DisableSubtitles`), a media part, so a failed write arrives here rather than on a degradation arm. A call the library could not classify, a `RawPath`, lands here too: that is how the call kind's zero value fails closed.
  - It carries `Method`, `Path` and `Code`, 404 or 200; `Path` is the route the request took, with no query string. `IsUnknownAnswer(err)` matches both.
  - `IsTransient()` follows the cause and whether the method is a write, so every method RFC 9110 calls safe is a read and anything else, an unset method included, is a write. It is true for a read's 404, because a remounted section, a finished scan or a corrected base URL can make the same request answer differently. The transport never retries a 404, so your own attempt budget bounds those retries.
  - It is false for a write's 404, because the write's outcome is unknown and this flag is what a generic retry wrapper acts on. Nothing may re-send a mutation whose effect may already have landed, and re-reading what the part or key holds is what the budget is for.
  - It is false for the 200, because Plex answered completely and the identical request decodes the identical rows. It is false for the envelope-less, trailing-data, no-JSON-value and invalid-show-key 200s too, because the same origin answers each of them the same way.
  - A false there is not absence either: another Plex server behind a wrong base URL answers a by-key read the same way. So re-ask only after checking which server answered, with `Identity`'s `machineIdentifier`, and read absence only from a complete listing walk against that pinned server.
  - The message for the 404 says what that answer does mean: on a call whose path named an object, that this server does not hold the item, section or media part the request named; on a call no builder classified, that this server does not hold or does not serve what the request named and that whether that is an object or a route is unknown too.
  - Both name a base URL pointing at another Plex server, or a path a proxy rewrote, as answering the same way; the message for the 200 says the key was missing from the envelope and names the same base-URL cause.
- `ErrRouteNotServed` is returned when Plex answers 404 for a call the library classified as a route, whose path names no object: this server does not serve that route, such as a Plex Pass statistics endpoint on a server without Plex Pass. It is no evidence that anything is gone: the answer names no server, so another Plex server behind a wrong base URL, or a path a proxy rewrote, answers exactly this way. A missing or wrong token is a 401, so code that degrades on this error does not swallow a credential fault. Nor does it swallow a hand-built by-key read, which is unclassified and arrives as `*UnknownAnswerError`. The one read it still swallows is a by-key path handed to `Get` or `GetInto`, which send a route call from whatever string you give them: read one object by key through `Metadata` or `FetchMetadataByKey` instead. It comes back wrapped with the method and path, so `errors.Is(err, plexapi.ErrRouteNotServed)` matches it. `Get`, `GetInto` and every builder whose endpoint names no object send route calls; `FetchMetadata`, `FetchMetadataList` and `FetchDirectory` send one only when the path you pass them came from such a builder.
- `*StatusError` carries `Method`, `Path` and `Code` for every other non-200 answer, after retries run out, for the 401 a missing or wrong token gets, and for a 404 that carries no `X-Plex-Protocol` header: something that is not your Plex server answered that one, or an intermediary stripped the header off a genuine Plex 404, which reads identically, so a degradation arm that stops firing behind a proxy is a header check before it is a wrong base URL (`docs/migrating.md` spells that case out). `IsTransient()` reports the statuses httpclient's `Do` retries by default, which are the GET retry rule's above less 429, since httpclient retries a 429 only through its rate-limit option. `httpclient.IsTransient` gives the same verdict for an error that wraps it. The plex.tv client returns a `*StatusError` for a 404 too.
- `*ResponseTooLargeError` carries `Method`, `Path` and `Limit` for a body over its cap. `IsTransient()` is false, because a retry reads the same body under the same cap. Raise the cap with `WithMaxBodyBytes` or `WithMaxListBodyBytes` before you ask again. `TV.SharedServers` reads under the fixed `DefaultMaxBodyBytes`, so its over-cap answer has no cap to raise.
- `ErrAmbiguousGUID` is returned by `ShowForEpisodeGUID` when one episode GUID matches items under more than one show, so no single show key answers the lookup. Every match Plex listed exists, so it says nothing about a show being gone. It comes back wrapped with the method and path, so `errors.Is(err, plexapi.ErrAmbiguousGUID)` matches it.
- `*InputError` is returned when a call refuses your own argument before sending anything: a base URL or CA pin `New` cannot use, a request path that is empty, absolute or resolves to the server root, a malformed rating key, an empty GUID, or a metadata type, time or page a builder refuses. `IsInputError(err)` matches it, so you can tell an argument you passed from an answer the server gave. Its message names the rule that failed. It renders no address, key, GUID or token you passed: a refused path names the route with its query stripped, and a refused type, time or page names its numbers. `IsTransient()` is false, because a retry sends the same argument. A refused CA pin wraps `httpclient.ErrNoCertsInPEM`. A show key that a GUID search answered with is the server's value, so its refusal is not an `*InputError`.
- `IsConfigError(err)` reports a 4xx answer other than 408 and 429, the 401 of a missing or wrong token and a 404 without the header included. That is a configuration or authorization problem that will not fix itself. A false result does not mean the error is transient. `ErrRouteNotServed`, `*ResponseTooLargeError` and `*InputError` also fail again on a retry.
