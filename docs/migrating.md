# Upgrading

Each section names what to change before the upgrade compiles and behaves, newest first. Older
sections are named by the two versions they span, newer ones by their change. To list the steps
between the version you pin and the one you are moving to, run
`git diff <old tag>..<new tag> -- docs/migrating.md`.

## The requests go through outbound

plexapi now needs `github.com/cplieger/go/core` and `github.com/cplieger/go/outbound` in place of `go/masked`, `go/httpclient/v2` and `go/xmlx`. Its own request code, options and transport errors are gone, and so is what no known app used.

Making a client:

- `New` takes the `http.Client` that carries the requests: `plexapi.New(address, token)` becomes `plexapi.New(address, token, httpclient.New(30*time.Second))`, and `masked.NewSecret` comes from `core/masked`. `NewTV(token)` becomes `NewTV(token, client)`.
- `WithProxy(fn)` and `WithCACertPEM(pem)` become settings of that client: `httpclient.New(30*time.Second, httpclient.WithProxy(fn))`, and `&http.Client{Transport: transport}` with `transport, err := httpclient.CATransport(pem)`. `WithHTTPClient(c)`, `WithTVHTTPClient(c)` and `WithTVProxy(fn)` are that argument too. `WithTVBaseURL` is gone. The proxy function now sees the request as it is sent, its token included, so do not log the request there.
- `WithMaxAttempts`, `WithBaseDelay`, `WithLogger` and `WithObserver` come from `httpclient` and are passed to `New` as before. The first wait is up to a second in place of 200 ms.
- `WithTimeout` is gone. Put the budget of a call on its context. The client's own `Timeout` bounds one try, the wait for the first byte included, which had a limit of 15 seconds of its own.
- `WithMaxListRows(n)` becomes `client.MaxListRows = n` before the first call. `WithMaxBodyBytes`, `WithMaxListBodyBytes` and the `DefaultMax` constants are gone; the limits stay 10 and 40 MiB.
- `New` logs nothing. Ask `client.Unencrypted()` once and say it in your own log.
- An empty token, and an address with a user, a password or a query, is refused.
- `ForToken` returns an error too, for a token that cannot be one.
- `BaseURL`, `BaseTransport` and `RedirectPolicy` are gone. For a connection of your own, use the address and the transport you gave `New`, and `httpclient.RefuseAllRedirects`.

Requests:

- A 429 is tried again only with `httpclient.WithRateLimitRetry`. `SharedServers` is tried again like any read.
- A read follows a redirect below the address, where every redirect was refused.
- A `Paced` wait no longer counts against the `Timeout` of your client, and a redirect does not wait again.
- Any status from 200 to 299 is accepted, where only 200 was.
- An answer with a name that stands twice in one object is refused. Text that is not UTF-8, such as an old file name, still comes with U+FFFD in its broken places.

Errors:

- `*StatusError` becomes `*httpclient.StatusError`, whose `Code` you read. `Method` and `Path` stand in the text of the error around it.
- `*UnknownAnswerError` with code 404 is that status error with code 404 and is no longer transient. With code 200 it becomes `*rest.AnswerError`. `IsUnknownAnswer` is gone.
- `ErrRouteNotServed` holds the status error too. Plex's own 404 is now known by its page and not by its `X-Plex-Protocol` header, so a proxy that drops the header no longer hides it.
- `*ResponseTooLargeError` becomes `*httpclient.ResponseTooLargeError`.
- `*InputError` and `IsInputError` become `ErrArgument`, `ErrKey` or `rest.ErrAddress`, matched with `errors.Is`.
- `ErrAmbiguousGUID` becomes a `*rest.AnswerError`. A JSON error of `encoding/json` is one too.
- `IsConfigError` is gone. It was a status from 400 to 499 other than 408 and 429.
- `IncompleteReadError` has no `Method`, `Path` and `Limit`, and `IsIncompleteRead` is gone: use `errors.AsType`. A count or a page that contradicts itself is a `*rest.AnswerError`, where it was an error without a type.

Calls:

- `FetchMetadataList` is `FetchMetadata`, and `ListPath` is `Path`. `FetchDirectory` with `SectionsPath` is `Sections`.
- `Children`, `AllLeaves`, `History` and `RecentlyAdded` become `FetchMetadata[plexapi.Item]` with `ChildrenPath`, `AllLeavesPath`, `HistoryPath` or `RecentlyAddedPath`.
- `SectionItemsPage` becomes `WalkSectionItems`, `Accounts` becomes `AdminAccount`, and `DisableSubtitles(part)` becomes `SetSubtitleStream` with `StreamID` 0.
- `Get`, `ItemsByGUID`, `RawPath`, `RawListPath`, `SectionItemsPath`, `SectionItemsPagePath` and `HistoryPagePath` are gone. `GetInto` stays and refuses a route with a query.
- `FlexInt64` is `FlexInt`, which now holds 64 bits.
- The `SubtitleCodec` constants and `Stream.IsVideo` are gone. Compare the word or the `StreamType`.
- These fields are gone: `AccountID`, `GrandparentKey`, `Key`, `Label`, `LibrarySectionTitle`, `ParentRatingKey`, `UpdatedAt` and `ViewedAt` of `Item`; `UUID`, `Title` and `Subtitle` of `Activity`; `MachineIdentifier` of `Player`; `ID` of `SessionUser`; `TranscodeHwFullPipeline` of `TranscodeSession`. Read them into a type of your own with `FetchMetadata` or `GetInto`. `plextest` does not send them either.
- `plextest`: a scripted 404 that shall be `ErrRouteNotServed` needs Plex's page as its body, which [Testing with plextest](testing.md#requests-that-fail-your-test) shows.

## A failed body read is reported before a field's refusal

- plexapi now judges a server's JSON answer it decodes in a fixed order. A body over the read cap comes first, then data after the first complete value, then a read error the client met anywhere in the body, then the decode.
- Data after the value means a byte other than JSON white space after the first complete value.
- Before, the client reported the decode error when a read error came after the bytes the decoder refused, such as a value one of your field types refused.
- Before, data after a value one of your field types refused also reported the refusal. It now reads as data after the value.
- A failed read is reported as `reading body`, reduced by `httpclient.LogSafeError`, so `errors.As` no longer finds the field's error there. A bare `io.ErrUnexpectedEOF` from the body stays under `decoding response`, and `httpclient.IsTransient` reads it as transient.
- A read after the body's `io.EOF` no longer counts: a body reader that returns an error after `io.EOF` keeps the verdict its bytes gave.
- Under `WithHTTPClient` with a client whose `Transport` is nil, plexapi reads `http.DefaultTransport` at each call, as net/http does. Where that is nil too, the call returns an error saying neither is set instead of panicking.

## A context paces each request attempt, and the walks take no wait

- `WalkSectionItems` and `WalkHistory` no longer take a `wait` argument. To pace a walk, read it under `plexapi.Paced(ctx, wait)` and drop the argument. Where you passed `nil`, drop it.
- The wait has the type `func(context.Context)` and returns nothing. Where your wait returned an error to stop a walk, cancel the walk's context and return instead. A wait must also return once its context ends. The request then ends with the context's error.
- The wait now runs before each request attempt whose context carries it, a retry included, where it ran once before each page. A request the built-in retry loop tries three times waits three times. Any server call under a `Paced` context waits this way, not only a walk, and [Pacing requests](how-it-works.md#pacing) says which attempts carry the wait.
- Under `WithHTTPClient`, `New` copies your client's fields, keeps sharing its jar and transport, and wraps that transport for pacing. It never changes your client, and a change you make to your client's fields after `New` no longer reaches the plexapi client.
- A `WithObserver` attempt's duration includes its wait, and an attempt that ended in its wait is reported with the context's error. `WithTimeout`'s limit counts the waits.

## A field type's own io.ErrUnexpectedEOF is its refusal

- A field type of yours whose `UnmarshalJSON` returns `io.ErrUnexpectedEOF` itself is now reported as that field's refusal: `decoding response: a field's type refused the answer's value`, not transient, and `errors.Is` still finds `io.ErrUnexpectedEOF`. Before, it read as a transfer cut short, which `IsTransient` called retryable. A field type that wraps it with text of its own was already reported this way.

## A body ends only on io.EOF itself

- A read that fails is now reported as `reading body`, with the error reduced by `httpclient.LogSafeError` and its retry verdict as httpclient reads it. That includes an error that wraps or joins `io.EOF`, and an error that comes with the body's last bytes when the next read returns `io.EOF`. Before, the value decoded and the call returned no error. Only a body from your own `WithHTTPClient` transport reads this way.
- When a read fails with the last bytes of a value that one of your field types also refuses, the call reports the failed read, not the refusal. `errors.As` no longer finds the field's error, and `IsTransient` follows the read error. This can happen with the built-in transport too, for example when a compressed body's last bytes are cut off.
- An error that wraps `io.ErrUnexpectedEOF` with text of its own is reported the same way, so its text no longer reaches the message. `io.ErrUnexpectedEOF` itself, a transfer cut short of its promised length, still arrives under `decoding response` and unwraps to it.
- plexapi now requires at least `github.com/cplieger/go/httpclient/v2` v2.0.0-dev.26.

## ItemsByFile refuses a path that is not UTF-8

- `ItemsByFile` returns `*InputError` for a path that is not valid UTF-8, before any request, as it does for a path that is not absolute. Before, it sent the path and returned an empty slice with no error, because JSON decodes such a byte as U+FFFD, so no answer could name the file. Handle it where you handle the other `*InputError` refusals, since `ItemsByFile` cannot search for such a path.
- plexapi now requires at least `github.com/cplieger/go/httpclient/v2` v2.0.0-dev.24, so your module builds with it too. Code that only calls plexapi and matches its errors with `errors.Is` and `errors.As` changes nothing.
- An observer you pass to `WithObserver` receives the built-in transport's httpclient records, and an error your `WithProxy` or `WithTVProxy` function returns is read by httpclient's rules. Treat both as code that calls httpclient itself.
- For code that calls httpclient itself, follow the section "Each failed attempt is read once, and every answer comes from that read" of httpclient's [migrating notes](https://github.com/cplieger/go/blob/dev/httpclient/docs/migrating.md#each-failed-attempt-is-read-once-and-every-answer-comes-from-that-read). It asks for `errors.As` in place of a type assertion on a `LogSafeError` result or a `GetBytes` status error, and for `errors.Is` in place of `==` on a reduced error. Under `WithAttemptTimeout`, return the deadline itself.

## plextest refuses file paths that are not UTF-8

- A listing's `file` value that is not UTF-8 once decoded, such as `file=%A9.mkv`, sent with plextest's token and answered by no script, now fails your test with a marked 500, named by its position. Before, plextest matched its bytes, so `%A9` matched a path holding `é`. To test the fake's handling of such a value, send the raw listing request.
- `SetItems` and `SetSessions` fail your test on a `Part.File` that is not UTF-8, and store it empty. JSON writes such a byte as U+FFFD, so a typed `ItemsByFile` with that path found nothing and returned no error. Give the fixture a UTF-8 path.
- An item's `AddedAt` or `UpdatedAt` at 0 or less is stored as 0, the value your code reads when the answer leaves the field out. Before, a filter or a sort told `-1` from `0`, which your code cannot see.

## plextest refuses query values it does not model

- Each of these requests, sent with plextest's token, now fails your test with a marked 500 and no longer gets an answer from data. A request with another token, or none, still gets Plex's refusal. Typed plexapi calls send none of them, so only a test that builds its own path or headers is affected. Fix the request, or script the answer.
  - A blank or malformed window value, in the query or in a header the query does not override, which read as no window. A header the query does not override that is sent twice fails the same way, whatever its values.
  - A listing's empty `file`, which matched every item with a part, and an `includeGuids` other than `1`, which read as absent.
  - Any query term on the identity, sections, sessions, item-by-key and refresh routes, such as `includePreferences=1` on an item, which these routes ignored.
  - An unmodelled query term on a listing of a key no section has, which got the 404.
- The error names the first term plextest does not read, by its position, and a window header by its name. A `type` the section does not list is now named by its position too.
- A term whose comparator is encoded or doubled, such as `addedAt%3E=200`, is ignored whatever its operand, as Plex ignores it, when its field is one the route filters and its operand decodes. Before, only an operand of decimal digits, with an optional leading minus, was ignored, on any field.
- In a scripted `Answer`, the header names are sorted before they are canonicalised, so names that differ only in case merge in that order, each keeping its own order of values. Blank `X-Plex-Protocol` values are dropped, so a blank one no longer hides another.

## A fake Plex server for tests

- The new package `github.com/cplieger/plexapi/v4/plextest` is a fake Plex Media Server for your tests. Nothing changes for code that does not import it. To replace a fake of your own, see [Testing with plextest](testing.md).

## A proxy's failed lookup reads as the proxy's beside a direct connection

- plexapi now requires `github.com/cplieger/go/httpclient/v2` v2.0.0-dev.23. `httpclient.MarkTransient` no longer makes a `*httpclient.StatusError` retryable when `httpclient.IsRetryableStatus` rejects its code, such as a 404. If your own code retries such a status on purpose, retry it in a bounded loop of your own and return the last attempt's error when the loop gives up. httpclient's [upgrade guide](https://github.com/cplieger/go/blob/dev/httpclient/docs/migrating.md#every-status-the-client-would-not-retry-alone-refuses-the-retry-in-any-branch) has the details.
- A transport you pass with `WithHTTPClient` may join a failed direct connection and the proxy's own failed lookup when it falls back. A server `Client` request with that error reads `the proxy name did not resolve` in either order. Before, a join of the raw network errors read as the proxy's only when the proxy's error came first.

## Player states and subtitle codec words are typed

- `Player.State` is a `PlayerState`, a named string type with the constants `PlayerPlaying`, `PlayerPaused`, `PlayerBuffering` and `PlayerStopped`. A comparison with a string constant still compiles. Where your code needs a `string`, convert with `string(p.State)`. A word outside the four decodes as sent, and `Known` reports whether it is one of them.
- `Stream.SubtitleCodec` returns a subtitle stream's codec word with its ASCII letters lowercased, as a `SubtitleCodec`, and `""` for any other stream. Its constants cover the eleven words recorded from Plex Media Server, which `testdata/README.md` lists, and `Kind` reads each as `SubtitleText`, `SubtitleStyled` (ASS and SSA) or `SubtitleImage`. Any other word reads `SubtitleUnknown`. The recordings show `srt`, `vobsub` and `pgs` where ffmpeg names `subrip`, `dvd_subtitle` and `hdmv_pgs_subtitle`. `Stream.Codec` keeps the word as sent.

## A transport failure renders its class alone, and a failed lookup names no host

- plexapi now requires `github.com/cplieger/go/httpclient/v2` v2.0.0-dev.21. A failed round trip renders the class its error type names, its reduced causes, a standard sentinel's own text such as `context canceled`, `transport failure`, or `request failed` where nothing more is known, and none of the operand text the standard library wrote.
- Over HTTP/1, a status line, protocol version, `Content-Length` value or `Trailer` declaration that net/http refuses reads `transport failure`. The label `malformed HTTP response` is gone, so an alert or a test that matched it matches `transport failure`. A header line that `net/textproto` refuses still reads `malformed response header`.
- `errors.As` on a returned transport error no longer reaches a `*url.Error` or an `*fs.PathError`. It reaches copies of a `*net.OpError`, a `*net.DNSError` and an `*os.SyscallError` that hold no address or name. Some other errors, such as an `x509.HostnameError`, keep their value.
- A server `Client` request whose lookup fails reads `a name did not resolve`, and one whose proxy's own lookup failed, which httpclient reports as `ProxyLookupFailed`, reads `the proxy name did not resolve`. Neither names a host: httpclient/v2 v2.0.0-dev.20 reduces the lookup error to one that holds no name, and the wording is plexapi's. Log the server host you configured yourself, with `Client.BaseURL().Hostname()`. `TV.SharedServers` renders httpclient's reduction alone after `plex.tv shared_servers:`, so a failed lookup there reads `transport failure`, and a proxy's own failed lookup `httpclient: proxy connect failed: proxy_lookup_failed`.

## v4.0.0-dev.17 to v4.0.0-dev.18

- `WithOnRetry` is gone. Pass an `httpclient.Observer` with `WithObserver`, which the built-in transport reports each try and each request's outcome to. A retry counter becomes `plexapi.WithObserver(httpclient.Observer{Attempt: func(a httpclient.Attempt) { if a.Number > 1 { n.Add(1) } }})`. An `Attempt` carries the try's `Number`, `Status` and `Err` in place of the hook's request, response and error, and holds no request.
- `New` and `NewTV` no longer read `http.DefaultTransport`, so a field you set on that global, or a
  transport a test put there, no longer reaches either client. Pass your own client with
  `WithHTTPClient` or `WithTVHTTPClient` instead.
- plexapi now requires `github.com/cplieger/go/httpclient/v2` v2.0.0-dev.12. If your own code calls
  httpclient's `CloneDefaultTransport`, rename it to `Transport`, which returns only the transport,
  and delete its error branch.

## v4.0.0-dev.6 to v4.0.0-dev.7

- `NewTV` returns `(*TV, error)`. Handle the error: it is an `*InputError` for `WithTVProxy`
  beside `WithTVHTTPClient`, and a transport error when `http.DefaultTransport` is not an
  `*http.Transport`.
- The plex.tv client `NewTV` builds no longer reads `HTTP_PROXY`, `HTTPS_PROXY` or `NO_PROXY` and
  dials direct, as the server client `New` builds has since v4.0.0-dev.4. If you relied on a proxy
  from the environment, read it once at start and pass it:
  `proxy, err := envx.Proxy(httpclient.ProxyFunc)` with `github.com/cplieger/go/envx/v3` and
  `github.com/cplieger/go/httpclient/v2`, then `plexapi.WithProxy(proxy)` to `New` and
  `plexapi.WithTVProxy(proxy)` to `NewTV`.
- `New` refuses `WithCACertPEM`, and a non-nil `WithProxy`, beside `WithHTTPClient`, and `NewTV`
  refuses a non-nil `WithTVProxy` beside `WithTVHTTPClient`, each with an `*InputError`. Before,
  the CA pin was dropped without a word. Configure the CA and the proxy on the client you pass
  instead.

## v3 to v4

v4 moves the module path and holds every Plex credential as a `masked.Secret` from
`github.com/cplieger/go/masked`, so no `fmt`, `log/slog` or `encoding/json` output shows a token,
including a struct of yours that holds a client. A printed `masked.Secret` reads `[redacted]`; a
printed client shows an address where its token sits. v3.1.0 never shipped as a stable release,
so coming from v3.0.0, apply every v3.1.0 section below as well.

- Import `github.com/cplieger/plexapi/v4` in place of `github.com/cplieger/plexapi/v3`, and run
  `go get github.com/cplieger/plexapi/v4@latest`.
- `plexapi.Token` is gone. Wrap the token where it enters your program:
  `plexapi.New(serverURL, plexapi.Token(token))` becomes
  `plexapi.New(serverURL, masked.NewSecret(token))`, and the same goes for `ForToken` and `NewTV`.
  A token you already hold as a `masked.Secret` passes as it is.
- `UpdatedSince` and `UpdatedSincePath` are gone, and `plextest` no longer answers the `updatedAt`
  filter and sort they sent. Read the section with `WalkSectionItems` and keep the items whose
  `UpdatedAt` is at or after your time.
  - The items come in the server's order, not oldest change first.
  - An item with no `updatedAt`, which the old filter left out, arrives with 0.
  - A section that changes during the walk can hide an item from it ([walks](walks.md)). So do not
    resume from the largest `UpdatedAt` you have read: compare the whole section with what you
    stored, on every read.
- `Client.Token()` returns a `masked.Secret`. Compare two tokens with `a.Equal(b)` in place of `==`,
  key an in-memory map on `Key()`, and call `Reveal()` only where you set the `X-Plex-Token` header
  of your own WebSocket dial.
- `SharedServer.AccessToken` is a `masked.Secret`. Pass it to `ForToken` as it is, test for a
  missing token with `IsZero()` in place of `== ""`, and compare with `Equal`. `SharedServer` no
  longer carries XML struct tags, so code that decoded plex.tv XML into it decodes into a type of
  its own.
- `==` no longer compiles on a `SharedServer`, `Client` or `TV` value, since a `masked.Secret`
  field makes them not comparable. Compare a `SharedServer`'s fields, its token with `Equal`.
- `==` no longer compiles on a `Section` value, and a `Section` can no longer key a map, since its
  `Locations` field is a slice. Compare or key on its `Key`.
- The server client `New` builds reads no `HTTP_PROXY`, `HTTPS_PROXY` or `NO_PROXY` and dials
  direct, and from v4.0.0-dev.7 so does the plex.tv client. The v4.0.0-dev.6 to v4.0.0-dev.7
  section above gives the step to pass a proxy.

## Errors come from httpclient/v2 and name only their class

The library moved to the v2 module of the HTTP client it uses, `github.com/cplieger/go/httpclient/v2`.

- Where you match plexapi's errors with httpclient, such as `httpclient.IsTransient` or `errors.Is(err, httpclient.ErrNoCertsInPEM)` on a refused CA pin, import `github.com/cplieger/go/httpclient/v2`. The v1 package's sentinels are other values and its helpers do not read the marks v2 sets, so they can give another answer.

A transport error no longer renders the standard library's text beneath it, which a server, a proxy or a certificate could fill with a credential. Code that matched that text should match the class instead.

- Over HTTP/1, a status line, protocol version, `Content-Length` value or `Trailer` declaration that net/http refuses reads `transport failure`, and a header line that `net/textproto` refuses (a `textproto.ProtocolError`) reads `malformed response header`. Before httpclient/v2 v2.0.0-dev.20 a refused status line read `malformed HTTP response`.
- A certificate that fails verification names the rule it broke rather than the hosts it was issued for.
- A failed lookup names no host and no text the resolver wrote; the section "A transport failure renders its class alone" above gives the wording. Before httpclient/v2 v2.0.0-dev.20, a failed lookup of the host you handed `New` read `<host> did not resolve`.
- `errors.As` no longer reaches a `*url.Error` or an `*fs.PathError`. It reaches copies of a `*net.OpError`, a `*net.DNSError` and an `*os.SyscallError` with no address or name, and some other errors, such as an `x509.HostnameError`, keep their value. Before httpclient/v2 v2.0.0-dev.20 it reached the originals.

## v3.1.0-dev.4 to v3.1.0-dev.5

A walk used to be able to end early and silently: a page of zero rows ended it with a nil error even
when that same answer's `totalSize` said the listing held more. This release makes a walk report
whether it read everything.

The rule is one sentence: **a walk that ends with no error read every row its own answers
advertised at or past `page.Start`**. That holds as far as the listing's rows did not change under
the read, and any error ends the walk incomplete. Match the new error, and keep reading none of
them as absence. `WalkHistory` weighs no count, nothing measuring what its route's `totalSize`
counts under a filter. From offset 0 it ends with no error only where its first answer listed no
row under a `totalSize` of its own counting zero rows or more.

A walk resumed at a nonzero `page.Start` needs one thing more, and `docs/walks.md` states it. Its
first answer has to name that offset in its envelope, or the walk hands its rows over and ends on
`StopWindowUnconfirmed`. The measured gap in the clause above is a row deleted while another is
added mid-read, which leaves a walk that hands over as many distinct rows as its answers counted.

What changed in the answers you get:

| Answer from the server | What you get | What it means |
| --- | --- | --- |
| a page listing no row while a `totalSize` the walk has weighed, that page's own or an earlier one's, advertises more rows than the walk has yielded | `*IncompleteReadError` with `Stop` `StopBelowTotal`, `Total` that number and `Read` the rows yielded, `IsIncompleteRead` true | rows the server itself counted never arrived, so the walk stopped short of the listing instead of ending as if it were out |
| an answer carrying rows under no `totalSize` while the offsets have not reached a count the read weighed | `*IncompleteReadError` with `Stop` `StopNoTotal`, `Total` the highest count an earlier answer gave and `Read` the rows yielded | nothing places those rows in a listing, so they are not a page of one |
| an answer carrying rows under no `totalSize` whose rows reach a count an earlier answer of the read weighed | no error: the rows, on a read from offset 0 or one whose first answer named the offset it resumed at | every row the read was told to expect came over, so the missing count leaves nothing outstanding |
| the first answer of a walk resumed at a nonzero `page.Start`, naming another `offset` or naming none | `*IncompleteReadError` with `Stop` `StopWindowUnconfirmed`, every row the walk was given yielded first, wherever that walk would otherwise end complete or on `StopEndUnconfirmed` | nothing places those rows in the window the walk resumed at, and the echo of a nonzero start is measured for the header form of the request and not for the query form this library sends, so the walk reports the window unconfirmed rather than refusing the answer or claiming the read |
| a section page whose rows run from a nonzero `Page.Start` past its own `totalSize`, read through `SectionItemsPage` | a plain error naming the offset and the count, and none of its rows | the server ignored `X-Plex-Container-Start`, so its rows are not the window asked for; the walks refuse it on the same route |
| a listing no answer of which carries a `totalSize` | `*IncompleteReadError` with `Stop` `StopEndUnconfirmed`, `Total` 0, every row it gave handed over first, or `StopWindowUnconfirmed` where the read resumed at an offset its first answer did not name | it is paged out row by row, an answer shorter than the window being a capped page rather than the end; the answer listing no row is the end, and no count of that read ever placed a row, so nothing says whether the listing ran out or the server stopped |
| any section listing answering every offset with the same rows, counted or not, where the read can tell those rows apart (every row of the page named, no identity on two of them) | `*IncompleteReadError` with `Stop` `StopNoProgress` | the server is ignoring `X-Plex-Container-Start`, so paging cannot reach the rest of it; the read says so instead of asking for ever. A page the read cannot tell apart is evidence of no repeat, so the read goes on instead, and the history route, whose rows can share an identity, reports this stop on no answer |
| any section listing, counted or not, handing one row over twice | `*IncompleteReadError` with `Stop` `StopUnidentified`, every row yielded first | a `ratingKey` names one item, so the same row in two windows is a listing that changed under the read and one row it holds was never handed over. The history route's rows carry no identity the walk reads, so no such stop is read from them |
| any listing whose answers advertise, or keep delivering, more rows than `WithMaxListRows` allows, with a further request still to go out | `*IncompleteReadError` with `Stop` `StopRowLimit` and `Limit` the cap | the read stops at the cap instead of reading an origin's count out, so an origin advertising millions of rows does not decide how much one read holds; the bound it holds is the cap plus one answer's rows, because a read still under the cap asks for the next window |
| a listing one answer delivers whole, counting more rows than `WithMaxListRows` allows | no error: every row it advertised | the cap bounds what a read may go on accumulating, and an answer that reached its listing's count has nothing left to add, so what bounds it is the read cap its path carries |
| an answer whose `totalSize` is below the rows it delivered, a negative one included, on a section listing read | a plain error naming the wrong `totalSize`, and none of its rows | the server contradicted itself: a wire fault, not an incomplete read, and every section listing read now gives that answer the same verdict, `SectionItemsPage` and `CountSectionItems` included. `WalkHistory` weighs no count on its route, so it refuses nothing there: those rows are handed over and the walk reads on |
| a section listing page holding a row with no `ratingKey` | a plain error naming the offset of that row, and none of that page's rows | such a row names no library item, so the answer is a wire fault rather than a window of the listing |
| any history answer, whatever its rows carry | the page's rows, and the walk reads on | that route's rows carry no identity the walk reads, so no page of it is evidence of a repeat; it reports its ends on `StopEndUnconfirmed`, which no count of the read places, the row cap and `StopWindowUnconfirmed` instead |
| an answer carrying rows under no `totalSize`, read through `SectionItemsPage` or `CountSectionItems` | the same `StopNoTotal` error with `Read` 0 | a page that cannot be placed in a listing is not a page of it, and it is not a count of 0 |
| an envelope carrying no `totalSize` at all, read through `SectionItemsPage` | the same `StopNoTotal` error with `Read` 0, where a page and a total of 0 came back before | the count is half of what that call hands back, so an answer carrying none places no row and counts none |
| an answer listing no row where no count the read weighed had placed the rows before it, on a read from offset 0 or one whose first answer named the offset it resumed at: on the history route, or on a section listing no answer of which carried a count | `*IncompleteReadError` with `Stop` `StopEndUnconfirmed`, `Total` 0 and `Read` the rows yielded | the walk asked for more rows and the server handed over none, which a finished listing and a server that stopped do alike where no count of the read places those rows; a first answer listing no row reaches this stop too where its envelope carried no `totalSize` at all and the read came from offset 0 or an offset it named |
| an envelope carrying no `totalSize` at all, read through `CountSectionItems` | `*UnknownAnswerError` with code 200, where a 0 came back before | a count is the whole of what that call reads, so an answer carrying none counts nothing: a 0 would say the section holds no item, which is what an intermediary stripping the field answers for a section holding thousands |
| a section page holding more rows than `page.Size` asked for, read through `SectionItemsPage` | a plain error naming both counts, and none of its rows | stepping by the asked size would re-read the rows past that window, so the answer places none of them; the walks refuse it on the same route |
| an envelope listing no row under a `totalSize` of 0 as a walk's first answer | no error, no row, on a read from offset 0 or one whose first answer named the offset it resumed at | unchanged: the count field is what says the server measured the window it answered, and a count of 0 beside no row is a server counting its own emptiness |
| a page answered from a `page.Start` at or past the `totalSize` it advertises | no error, no row, where that answer named the offset asked for | the walk asked for a window the listing has no row in, so it read that window out; a caller resuming at the offset it stopped at gets this answer, and `StopWindowUnconfirmed` where the answer named no offset or another one |
| an envelope listing no row under no `totalSize` later in the same walk | `*IncompleteReadError` with `Stop` `StopBelowTotal` where an earlier answer of the read counted rows, `StopEndUnconfirmed` where none did | an answer counting nothing contradicts an earlier answer of the walk that counted rows it never delivered. On the history walk, whose count is not weighed, that same answer ends it on `StopEndUnconfirmed` with `Total` 0, or on `StopWindowUnconfirmed` where the read resumed at an offset its first answer did not name |

Steps:

- A read resumed at a nonzero `page.Start` ends on `StopWindowUnconfirmed` wherever it would
  otherwise end complete or on `StopEndUnconfirmed`, unless its first answer names that offset in
  its envelope. A read the row cap, a repeated page, a duplicate row or a weighed count stops
  reports that reason instead. Read from offset 0, or treat the stop as the weaker signal it is:
  the rows arrived, the window they came from is unagreed.
- Plex is measured to carry the `offset` field and to echo a nonzero start sent as a header, while
  the query form this library sends is measured only at start 0. So a resumed read against a server
  that reports a base offset gets that stop, with every row handed over where nothing else ended
  the read.
- Match `*IncompleteReadError`, or `IsIncompleteRead`, wherever a walk's error is handled, and read
  the `Stop` field rather than the numbers to say which stop happened. `Total`, `Read` and `Limit`
  are plain `int64`s, so a log line or a metric label needs no nil check.
- A caller that treated the end of a walk as "the section listed nothing more" has to split the
  cases. A nil end still means that, and an error now means the walk did not finish. Code that
  counted rows itself to catch the early end can drop that check.
- **A paged read against a server that advertises no `totalSize` at all now ends on
  `StopEndUnconfirmed`**, where it used to end with a nil error. `WalkSectionItems`, `SectionItems`
  and `WalkHistory` hand over every row such a server gave and report that no count of the read
  placed them. That stop is the end of this dialect rather than a failure: keep the rows and record
  what you built from them as unconfirmed.
- **An answer listing no row counts as that end too, the read's first answer included, from offset
  0 or an offset its first answer named**. An envelope carrying no `totalSize` beside no rows leaves
  the emptiness unmeasured. So `{"MediaContainer":{"size":0}}` now reports `StopEndUnconfirmed` on
  all three reads from those offsets, instead of a complete walk of nothing. A consumer that
  published "empty" off a nil end would have published it for a library holding thousands; a rowless
  answer counting 0 still ends such a read complete. A resumed read whose first answer does not name
  its offset reports `StopWindowUnconfirmed` instead.
- **A read resumed at a nonzero `page.Start` whose first answer does not name that offset now
  reports `StopWindowUnconfirmed` in place of every complete or `StopEndUnconfirmed` end**, where a
  rowless answer reported that stop before. The doubt belongs to the read rather than to one
  answer: rows may have been skipped before the first arrived. A read the row cap, a repeated page,
  a duplicate row or a weighed count stops reports that reason. Match the stop wherever a resumed
  read's end is handled, and read from offset 0, or from an echoed offset, to get the count's
  absence reported.
- A `totalSize` below 0 places no row, so it measures no emptiness either. A history walk's first
  answer listing no row under one reports `StopEndUnconfirmed` rather than ending complete, and a
  section listing read refuses that answer as the wire fault the table above lists.
- Plex counts a paged read: every capture that sent `X-Plex-Container-Start` carries a `totalSize`
  beside its rows (`testdata/README.md`), and every listing read here pages. So the stop above
  guards an intermediary that strips the field, not an answer this Plex writes. No capture matches
  no row, and what such an answer carries is owed in that directory too.
- `SectionItemsPage` keeps its `([]Item, int64, error)` signature and `CountSectionItems` its
  `(int64, error)`, so nothing recompiles, but both can now return an error where they used to
  return 0 for an answer carrying no `totalSize`. `SectionItemsPage` returns one for a rowless
  answer carrying none too, which used to come back as no rows and a total of 0.
- **`CountSectionItems` answers an error instead of 0 for an envelope carrying no `totalSize`**. A
  count is the whole of what that call reads, so an answer carrying none counts nothing: the error
  is `*UnknownAnswerError` with code 200, and `IsUnknownAnswer` reports it. Code that published or
  alerted on the number has a case to add, and reads that 0 as an empty library today. An
  intermediary that strips the field answers exactly the same way for a section holding thousands.
- **`SectionItems` now reports an incomplete read too, where it used to hand back a short slice and
  a nil error**. Its signature is unchanged. It reads the section out by pages instead of in one
  answer, so one sentence covers every paged listing read in the library rather than several call
  sites a caller has to remember.
- Three consequences of that paging to check:
  - a section bigger than `WithMaxListBodyBytes` now comes back whole instead of as
    `*ResponseTooLargeError`;
  - the call holds every row its answers advertise, so a caller that wants a bounded footprint
    reads the section through `WalkSectionItems` instead;
  - the request string changed, which matters to a recorded fixture or a proxy rule that matches
    one exactly.
- What that footprint is, each number naming what it measures. A listing row is 2.7 KB on the wire
  and about 1.1 KB of heap once decoded, the heap figure measured over 2000 decodes of
  `testdata/updated-since.json`. So a listing at the 200,000-row `DefaultMaxListRows` cap arrives as
  about 540 MB of listing JSON and is held as about 210 MB of decoded rows.
- `SectionItems`, `SectionItemsPage` and `WalkSectionItems` now send `X-Plex-Container-Start`,
  `X-Plex-Container-Size` and `includeGuids=1`. **They send no sort**, as every released version has
  not, so a section still comes back in the server's default order.
- Offset paging wants a fixed order, and no sort goes out until one is measured for it. The only
  order measured on this route was measured on a video section, and these reads cover every section
  kind. An unknown sort field answers 500 there rather than being ignored, so a sort would risk
  a new failure on an artist, photo or home-video section. Both captures that would settle it are
  recorded as owed in `testdata/README.md`.
- Until then, an item added, removed **or updated** mid-read can be skipped or read twice in an
  unmeasured order. A row handed over twice is caught, under a `totalSize` and under none alike: the
  read weighs what it delivered by row identity, so it ends on the new `StopUnidentified` rather
  than reporting complete. A row deleted while another arrives is not, and such a read can still
  end complete having missed one. Reconcile by reading the section out again and comparing.
- **Those mid-read ends are a read to repeat, not a failed collection**. An item added or removed
  between two requests of one `WalkSectionItems` walk ends it on `StopUnidentified` or
  `StopBelowTotal`, and a live section does that on its own. Code that records a failed collection,
  or increments an error metric, on any error from `WalkSectionItems` does so on every pass during
  which the section changed.
- **`RecentlyAdded` and `History` are the two listing reads that report no completeness, and
  neither pages**. Each reads its window in one capped answer, as it did before this release, so a
  short answer cannot be told from a whole one; read history with `WalkHistory` where that matters.
  Both godocs say so.
- Offset paging needs an order whose windows compose, and the only order measured on that route is
  the `addedAt:desc` sort the capture was taken with, at a single offset. A sort field that route
  does not know answers 500, so sending an unmeasured one risks breaking the call. A short answer
  there cannot be told from a whole one, so read the section out with `WalkSectionItems` and filter
  app-side where that matters. The measurement is owed and recorded in `testdata/README.md`; when it
  exists, this call becomes a walk like the others.
- `WithMaxListRows` is new, defaulting to `DefaultMaxListRows`: the rows one paged listing read may
  hold, counted from its own `page.Start` so a resumed window is judged by its own rows.
  Every paged read ends on `StopRowLimit` rather than reading out a count above it, unless one
  answer already delivered the listing whole.
  Raise it for a library genuinely larger than the default; its derivation is in its own
  documentation.
- Every section listing read now sends `includeGuids=1`, so the rows from `SectionItems`,
  `SectionItemsPage`, `WalkSectionItems` and `RecentlyAdded` ask for their external
  `Guid` array, with no read left out. A test or proxy rule that pins those request strings has to
  be updated; nothing in the decoded rows was removed. It is the same request count as before, and
  a listing row measures 2.6 KB plain against 66 bytes for two identifiers, under a 40 MB cap
  (`testdata/README.md`).
- What a listing row does with that parameter is not measured: the capture set predates it and the
  measurement is owed in `testdata/README.md`. So read a blank `Guid` array on a listing row as
  unmeasured rather than as an item with no external identifier. Confirm it by key, where an
  empty array is measured to mean exactly that. A caller passing `SectionItemsPath` to
  `FetchMetadataList` itself, the escape hatch `README.md` documents, is asking the plain listing
  and gets rows without that array.
- The two walks send different queries, and the route is why: `/status/sessions/history/all` answers
  400 to any comma-bearing sort, measured, so `WalkHistory` sends `sort=viewedAt:asc` alone, while a
  section page sends no sort at all. Neither read can order a tied second. On a section page a row
  that comes over twice ends the read on `StopUnidentified`. The history route's rows cannot
  be told apart well enough to say so, which `docs/walks.md` states for both.
- **`WalkHistory` reports no counted end**. What the `totalSize` of a `viewedAt>=N` answer counts,
  the filtered window or the whole history, is unmeasured, and an unfiltered count would end every
  filtered history walk on a `StopBelowTotal` that never happened. So that walk ends on
  `StopEndUnconfirmed`, where an answer lists no row after earlier ones delivered rows or where its
  own envelope carried no `totalSize` at all, or one below zero. Its other end is the row cap,
  `StopRowLimit`.
- A history walk resumed at a nonzero `page.Start`, which a caller polling on from the offset it
  stopped at sends, has a third end. That is `StopWindowUnconfirmed`, where its first answer does
  not name that offset, reported wherever the read would otherwise end complete or on
  `StopEndUnconfirmed`, first answer or later; the row cap still reports `StopRowLimit`. A server
  stuck at one window ends the walk at the row cap rather than on a repeated page, that route
  carrying no identity a repeat could be recognised by.
- **Keep the rows a history read handed over**. A `WalkHistory` read the server stops delivering to
  ends on `*IncompleteReadError` with `Stop` `StopEndUnconfirmed`. That stop is the read's normal
  end rather than a failure: take the rows and record what you built from them as unconfirmed.
  `StopRowLimit` is your own cap stopping the read, so the rows it handed over are yours to keep
  too; a plain error is a read that failed. Code that discards what a history walk built on any
  error from it discards every read against a server holding plays.
- A caller matching `StopBelowTotal` or `StopNoTotal` on history reads a stop that route no longer
  reports, and a history walk now costs one request more than the rows need, the one answering none.
- No answer of the history route is refused on its count either, so a server counting the window it
  answered rather than the whole history is read rather than reported as a wire fault.
- What that leaves a caller: a history walk ends with no error only where its first answer listed no
  row under a `totalSize` of its own counting zero rows or more. That is a history window counted
  and holding nothing, from offset 0 or at an offset that answer named. `StopEndUnconfirmed` says
  the rows came over but the end could not be confirmed.
- Where a stronger end is needed, narrow `sinceUnix` until one answer covers the window, and
  reconcile the rows by `HistoryKey`. Both captures that would close it, the route's count under a
  filter and whether its rows carry a `historyKey`, are recorded as owed in `testdata/README.md`.
- `WalkHistory` reads no row identity at all, no capture having settled which field names a row
  there. Whether its rows carry a `historyKey` is unmeasured, and the captured server's history rows
  carry no `ratingKey` at all. The view a row names (`ratingKey`, `viewedAt` and `accountID`
  together) is shared by two plays of one item by one account inside one second.
- So no page of that route is evidence of a repeat, and the walk reads on rather than being cut
  short by one that never happened. A `historyKey` past the 512 bytes `HistoryEntry.HistoryKey`
  carries is dropped rather than cut, that bound being on what the field hands you.
- Nothing about identity pinning moves into the library. `plex-language-sync`, `plex-exporter` and
  `tautulli-remap` keep checking `Identity`'s `machineIdentifier` themselves, because no listing or
  by-key answer names the server that answered it, so plexapi cannot do it for them. What this
  release moves is the completeness signal and nothing else. A complete walk is evidence about what
  that listing answer held, never proof that an item is absent. Absence stays your conclusion
  from a complete walk plus a pinned server.
- Still changing in a later dev tag, four items resting on five owed captures that
  `testdata/README.md` records:
  - whether a section page sends a sort, which waits on two of them, the immutable sort key and
    the default section order;
  - whether `WalkHistory` reports a counted end at all, which waits on what that route's
    `totalSize` counts under a filter;
  - how a history row is identified, which waits on whether its rows carry a `historyKey`;
  - whether an answer naming no `offset` can be told from one that honoured the start it was asked
    for. That waits on the `offset` the query form of a nonzero start answers with, the form this
    library sends.

## v3.1.0-dev.3 to v3.1.0-dev.4

`*StatusError` no longer carries the server's status line. A server or a proxy writes the reason phrase in that line, so it could hold a credential and carry it into every log that printed the error.

- The `Status` field is deleted. Read `Code` for the status, and `http.StatusText(Code)` for its standard text.
- `Error()` renders the code and its standard text, such as `403 Forbidden`, where it rendered the answer's own status line. A code with no standard text renders as the bare number. Code that matched the old text should match `Code` instead.

A GUID search no longer quotes a server-written key back into its error.

- `ShowForEpisodeGUID` answers `*UnknownAnswerError` with code 200 for a match whose `grandparentRatingKey` is not a canonical rating key, where it returned an untyped error. `IsUnknownAnswer` now matches it, and `IsTransient` answers false. Its message names the rating key rule and no longer quotes the key.

Decode errors no longer quote what the answer wrote. A server or a proxy chooses those bytes, so any of them could hold a credential.

- A `FlexInt` or `FlexInt64` field that holds no integer returns a `*json.UnmarshalTypeError` whose `Type` is `FlexInt` or `FlexInt64` and whose `Value` is the JSON kind alone, such as `string`. It used to return `flexint: parse "<value>"` wrapping a `*strconv.NumError`, which rendered the value twice. `errors.Is` still matches `strconv.ErrSyntax` or `strconv.ErrRange`. The error now arrives under `decoding response` where it arrived under `reading body`, and `IsTransient` still answers false.
- Every `*json.UnmarshalTypeError` a `Get`, `GetInto` or `FetchMetadataByKey` decode returns is one `errors.As` still reaches, and its `Offset` reads 0 where it held the decoder's position in the body. A decoder's byte position and an integer a field type took from the answer are both `int64`, so nothing tells them apart; read the body's own length if you need a size. Its `Type` is the one the error named where that type is identical to a type the target you decoded into reaches, and the type you decoded into otherwise, because `reflect.Type` is an interface a field type can satisfy with a name the answer wrote. Its `Value` holds the JSON kind alone, such as `number`, where it could hold the number's or the quoted value's text, and it is empty where the value named no kind. Its `Struct` holds the name of the type you decoded into and is empty otherwise, since a field type that builds this error itself writes that name too. A map key in its `Field` reads `{key}` and a slice or array index reads `{index}`, because the answer chooses a key, and digits are as readily a field type's doing as the decoder's. A struct field in that path reads the JSON name this library declares rather than the bytes that matched it, since `encoding/json` matches a name case-insensitively and a fold variant of a name is the answer's text. Code that read the value from the error should read the field from the answer instead.
- Every other decode failure those three reads answer renders the route and `a field's type refused the answer's value`, and no part of the error beneath it. That error comes from the field type's own unmarshaler, `time.Time`, `netip.Addr` and a type of your own among them, and it quotes whatever the answer sent, which a server or a proxy chose. It used to arrive under `reading body` with that text rendered in full. `errors.As` and `errors.Is` still reach the cause, so a caller who owns the type reads its detail deliberately; `IsTransient` answers false, because the error is marked permanent, so neither a cause's shape nor a retry mark a field type's own error carries reads a refused answer as worth another attempt. A target that is nil or not a pointer is your mistake rather than an answer's, so it still renders `encoding/json`'s own `*json.InvalidUnmarshalError`, and only there: the same error from a field type, naming a type of its own, renders as the category above.
- A `*json.SyntaxError` those three reads return carries `Offset` 0 too, where it held the position the decoder stopped at, and its message, which names the one character it stopped at, is unchanged. The error you reach is a copy, so a field type that returned a syntax error of its own still holds the `Offset` it set.
- A `SharedServers` answer that `encoding/xml` refuses renders the route and either `malformed document at line <n>` or `the document is not a shared_servers answer`. It used to render the parser's text, which quotes element names, entities and attribute values. `errors.Is` still reaches the parser's error, and `errors.Unwrap` no longer returns it.

## v3.0.0 to v3.1.0

Plex has no answer that means "this item is gone", so the library stopped claiming it had one. Match
the new errors, read none of them as absence, and rebuild every hand-made path value.

The error surface after this release:

| Answer from the server | What you get | What it means |
| --- | --- | --- |
| 404 with a nonempty `X-Plex-Protocol`, on a call whose path names an object (a validated rating key, or a stream write's media part) | `*UnknownAnswerError`, `IsUnknownAnswer` true, transient on a read and not on a write | this server does not hold the item, section or media part the request named, which is not the same as that object being gone |
| 200 whose envelope does not hold the asked rating key | `*UnknownAnswerError` with `Code` 200, `IsUnknownAnswer` true, not transient | the same, and asking again changes nothing: Plex answered completely |
| 200 whose body holds data after its JSON value | `*UnknownAnswerError` with `Code` 200, `IsUnknownAnswer` true, not transient | the body is not one Plex answer, so a wrong base URL, a proxy or an origin that is not Plex wrote it, and the same origin writes the same body again |
| 200 whose non-empty body starts no JSON value | `*UnknownAnswerError` with `Code` 200, `IsUnknownAnswer` true, not transient | the answer carries no payload at all, which is what whitespace alone is, so a wrong base URL, a proxy or an origin that is not Plex wrote it, and the same origin writes it again; a zero-byte body already answered this way |
| 404 with a nonempty `X-Plex-Protocol`, on a call the library could not classify (`RawPath`) | `*UnknownAnswerError`, `IsUnknownAnswer` true, transient on a read | this server does not hold or does not serve what the request named, and no builder classified the call, so whether that is an object or a route is unknown too |
| 404 with a nonempty `X-Plex-Protocol`, on a call the library classified as a route (`Get`, `GetInto`, and a builder whose endpoint names no object) | `ErrRouteNotServed`, wrapped with the method and path | this server does not serve that route, which is no evidence that anything is gone, because the answer names no server |
| 401 | `*StatusError` with `Code` 401, `IsConfigError` true | a missing or wrong token |
| 404 with no `X-Plex-Protocol`, or an empty one | `*StatusError` with `Code` 404, `IsConfigError` true | something that is not your Plex server answered, or an intermediary stripped or blanked the header on a Plex 404 (below) |

A 404 in the steps below is one with a nonempty `X-Plex-Protocol` header, as in the first rows, and
a marker a proxy added reads the same way (`testdata/README.md`). Any other 404 is the last row's
`*StatusError`.

Steps:

- `ErrNotFound` is deleted. A 404 on a call addressing a rating key is `*UnknownAnswerError`, which
  `IsUnknownAnswer` reports and which never means the item is gone.
- `IsNotFound` is deleted. Match `IsUnknownAnswer`, `errors.Is(err, ErrRouteNotServed)` or
  `IsConfigError`, whichever the call site means.
- `ItemExists` is deleted. No Plex answer proves a key is gone, so decide absence from a complete
  listing walk with `WalkSectionItems` against the server `Identity` pinned. The walk is evidence,
  not proof: it reports what the section listed, and no listing answer carries the server's
  identity. So another Plex server behind a wrong base URL walks its own section. A section
  whose storage is unmounted lists zero rows with a 200, which ends a walk from offset 0 with no
  error where its envelope counts zero, and on `StopEndUnconfirmed` where it carries none.
- `Sections`, where such a walk starts, answers the same way for a real empty library: a 200 whose
  envelope lists no `Directory` row is zero sections with a nil error.
- An answer carrying no `MediaContainer` envelope at all, which an empty body, `null` and `{}` are,
  is different. It holds no section list, so `Sections` returns `*UnknownAnswerError` with code 200
  rather than an empty slice, and every page of the walk below it answers that way too. That closes
  the door a wrong base URL or a non-Plex JSON origin would otherwise use to empty an index rebuilt
  from it.
- Pin the server with `Identity`'s `machineIdentifier`, and read a section that walks empty, or far
  shorter than before, as a fault to investigate rather than as items that went away.
- A 404 with no `X-Plex-Protocol` header, or an empty one, is a configuration fault. It is a
  `*StatusError` with code 404, which `IsConfigError` reports. Code that treated every 404 alike now
  has to split this case out.
- An intermediary that strips or blanks the header moves the class the other way. A genuine Plex
  route 404 then reads as that configuration fault instead of `ErrRouteNotServed`, so a degradation
  arm stops matching and a Plex Pass-gated endpoint looks like an operator fault. Caddy forwards the
  header in the recording the library ships. If a degradation arm stops firing behind a proxy, check
  that the answer still carries a nonempty value before reading the error as a misconfigured base
  URL.
- A route or feature 404 from Plex is `ErrRouteNotServed`, wrapped with the method and path. A Plex
  Pass-gated statistics endpoint on a server without Plex Pass, a server with no updater and a 404
  on the server-identity call (`Identity`, which reads `/`) match it. A
  missing or wrong token does not: that is a 401, so degrading on `ErrRouteNotServed` does not
  swallow a credential fault. Nor does a modelled call whose path names an object: that answers
  `*UnknownAnswerError`, so a degradation arm cannot swallow a modelled read or write whose path
  names an item, a section or a media part. Nor does a call the library could not classify: a
  `RawPath` answers `*UnknownAnswerError` too, so a hand-built by-key read can
  no longer reach a degradation arm. A route call is one the library stamped as a route, and a
  degradation arm does swallow its 404: `Identity`, `Accounts`, `Providers`,
  `UpdateStatus` and anything else through `Get` or `GetInto`, `Sections`, `Sessions`, `History`, `WalkHistory`,
  and the GUID search (`ItemsByGUID`, `ShowForEpisodeGUID`), whose path filters a listing and names
  no object. A by-key path handed to `Get` or `GetInto` is swallowed for the same reason, which is why
  a by-key read belongs on `Metadata` or `FetchMetadataByKey`. The GUID search has no keyed form to
  move to, so a consumer that degrades on `ErrRouteNotServed` cannot keep a failed search apart from
  "no match", which is where `ShowForEpisodeGUID`'s old `("", nil)` put the data-loss risk. Report
  that error instead of degrading on it, and pin the server with `Identity`'s `machineIdentifier`
  before acting on an empty match set.
- A stream write's 404 (`SetAudioStream`, `SetSubtitleStream`, `DisableSubtitles`) is
  `*UnknownAnswerError` with code 404, not `ErrRouteNotServed`. The path names a media part, so the
  answer means this server does not hold that part, which leaves the write's outcome unknown; it is
  not evidence that the part is gone, and code that degraded quietly on these writes now has to
  report the failure. Its `IsTransient` is false, so a generic retry wrapper does not re-send a write
  whose outcome is unknown; re-read which streams the part has instead. `RefreshMetadata`'s 404
  reports the same way, for the same reason.
- `Path` and `ListPath` are no longer string types. Build one with a path builder, or with
  `RawPath("/x")` for an endpoint no builder models; `plexapi.Path("/x")` no longer compiles, and
  `string(path)` becomes `path.String()`.
- `Client.Sections` and `Client.FetchDirectory` now require the `MediaContainer` envelope the
  directory rows live in, and so does every other read: `SectionItems`,
  `SectionItemsPage`, `WalkSectionItems`, `RecentlyAdded`, `CountSectionItems`,
  `Children`, `AllLeaves`, `ItemsByGUID`, `ShowForEpisodeGUID`, `Sessions`, `History`,
  `WalkHistory`, `Metadata`, `FetchMetadata`, `FetchMetadataList`, `FetchMetadataByKey`,
  `Accounts`, `AdminAccount`, `Activities`, `StatisticsResources`, `StatisticsBandwidth`,
  `Identity`, `Providers` and `UpdateStatus`. A 200
  carrying no envelope at all, an empty body, `null` or `{}`, is
  `*UnknownAnswerError` with code 200, where it previously decoded as zero rows with a nil
  error, and as a count of 0 for `CountSectionItems`. A row list holding no rows is unchanged: an
  envelope present with an empty or absent `Directory` or `Metadata` is a server that holds nothing
  and stays an empty slice. The split matters because a listing walk is the only absence evidence
  this release leaves, so neither the walk nor the `Sections` call it starts from may let a wrong
  base URL or a non-Plex JSON origin answering `{}` read as a library that lost its content. That
  `*UnknownAnswerError` is not transient: the same origin answers the same way.
- The seven reads that are not a listing take the same rule, so the envelope check covers every
  read with a typed decode target, which is every typed read and `GetInto`. `Accounts`, `Activities`, `StatisticsResources` and `StatisticsBandwidth` returned an
  empty slice with a nil error on an envelope-less 200 and now return `*UnknownAnswerError` with
  code 200, so "no system accounts", "no running activities" and "no resource or bandwidth samples"
  can no longer be read off a wrong base URL; `AdminAccount` reports it wrapped, as it wraps every
  `Accounts` error. `Identity`, `Providers` and `UpdateStatus` return one value out of the
  envelope and returned that value's zero with a nil error; they now return `*UnknownAnswerError`
  with code 200 and a nil value. `Identity` matters most: the step above tells you to pin the
  server with its `machineIdentifier`, and an envelope-less answer used to hand back `""`, which
  compares equal to the next such answer and unequal to the real server. An envelope that did
  arrive is still a complete answer, so a bare `{"MediaContainer":{}}` keeps answering the value
  with its fields zero. Two reads sit outside the check: `Client.Get`, whose entry is below, and
  the plex.tv `TV.SharedServers` call, whose XML answer plex.tv sends as an empty body in place
  of an empty `<MediaContainer/>`, so an empty body there still yields zero shared servers with a
  nil error, unchanged by this release.
- `Client.GetInto[T]` is new, and it is where an enveloped read of an endpoint the typed surface
  does not model belongs: `GetInto(ctx, path, &mc)` with `var mc plexapi.MC[T]` decodes
  `{"MediaContainer":...}` into `T` and returns `*UnknownAnswerError` with code 200 on an answer
  carrying no envelope at all, whatever `T` is. Its target is typed, so the check is the
  compiler's and no answer shape can walk past it.
- `Client.Get` takes no envelope check, and its documentation now says what it does: it decodes
  what the server sent into the result you hand it and judges no answer's shape, so verifying a
  payload arrived at all is yours. Plex answers 200 with no payload on real endpoints, and such
  an answer decodes nothing and returns a nil error, leaving your result at the value it already
  held. Move an enveloped read to `GetInto`; keep `Get` for an answer you decode into a shape of
  your own. A result holding a `plexapi.MC[T]`, directly or embedded, is not special to `Get`
  either, so a `Get` that used to be refused on an envelope-less answer is no longer refused:
  change the call, not the result type.
- `plex-exporter` reads `/:/prefs` through `Get` into a `plexapi.MC[...]`. That call moves to
  `GetInto(ctx, "/:/prefs", &mc)` to keep the envelope check; left on `Get` it reads an
  envelope-less answer as zero settings with a nil error.
- `Client.CountSectionItems` answers the section-listing builder's errors now. Its 404 was
  `ErrNotFound` and is `*UnknownAnswerError`, because the path names the section it counts, so
  match it with `IsUnknownAnswer` rather than reading a count of 0 from it; a 200 carrying no
  envelope is that error too, where it previously counted 0.
- `RawListPath("/x")` is new: the list-cap half of `RawPath`. A hand-built listing read through
  `RawPath` decodes under the general cap and a genuinely large listing then fails with
  `*ResponseTooLargeError`, which no caller can fix from outside the library. `RawListPath` returns
  a `ListPath`, so `FetchMetadataList` accepts it and the answer decodes under
  `WithMaxListBodyBytes`. It classifies nothing, as `RawPath` does not, so its 404 is
  `*UnknownAnswerError` and an empty path or one resolving to the server root is refused before
  anything is sent.
- A 404 from `FetchMetadata`, `FetchMetadataList` or `FetchDirectory` now follows the path's
  builder. A path that validated a rating key, which is every `ListPath` and both `ChildrenPath`
  and `AllLeavesPath`, answers `*UnknownAnswerError`; match it with
  `IsUnknownAnswer`, not `errors.Is(err, ErrRouteNotServed)`.
- `MetadataPath` is gone from the public surface, so
  `FetchMetadata[T](ctx, plexapi.MetadataPath(key))` no longer compiles. An answer to a
  single-item read is an answer only when it holds the asked rating key, and a fetcher that
  decodes straight into your row type cannot check that, so handing it a single-item path let an
  empty body, `{}` or a row carrying another key decode as zero rows, which is the absence a
  caller must never infer. Read one item with `Client.Metadata`, or with
  `Client.FetchMetadataByKey[T](ctx, key)` when you own the row type: both take the rating key,
  build the single-item path themselves, validate the key, decode only the row that carries it,
  and answer `*UnknownAnswerError` when no row does. `FetchMetadataByKey` replaces the deleted
  path builder one for one, so `FetchMetadata[T](ctx, plexapi.MetadataPath(key))` becomes
  `FetchMetadataByKey[T](ctx, key)` and returns `*T` instead of a row slice; its 404 is the by-key
  `*UnknownAnswerError`, which `IsTransient` reports true on a read. A hand-built
  `RawPath("/library/metadata/" + key)` still works and still owns its own key check, and its 404
  is now that same `*UnknownAnswerError`: `RawPath` tells the library nothing about what the path
  names, so the descriptor stays unclassified and fails closed onto the one class a caller can
  neither read as absence nor degrade away. A keyless 200 from `FetchMetadataByKey` is not transient, because Plex
  answered completely and the identical request decodes the identical rows. Neither error is absence: both name no server, so another Plex server
  behind a wrong base URL, or a path a proxy rewrote, answers such a read the same way, and a
  caller that reads either as "the item is gone" has rebuilt the eviction this release removes.
- `Client.Metadata` returns the item only when the answer holds the asked rating key, so an empty
  body, `null`, `{}`, an empty envelope, no rows or another key all answer `*UnknownAnswerError`
  with code 200 instead of a nil error. That answer is not transient: Plex answered completely, so
  the identical request decodes the identical rows.
- That 200 is not absence either, because another Plex server behind a wrong base URL answers a
  by-key read the same way. Check which server answered with `Identity`'s `machineIdentifier`
  before re-asking, and decide absence from a complete walk against that pinned server. A 404 on the
  same call is transient, and your own attempt budget bounds how often you re-ask.
- A rating key must be the canonical decimal form, 1 to the int64 maximum: `0`, `007`, `+7` and
  `-7` are refused before any request, where they previously reached a URL.
- `Client.Children` and `Client.AllLeaves` are unchanged in behaviour, and their doc comments now
  say what the empty answer they can return does not mean: an item with no children or no leaves
  answers with an empty slice and a nil error, which is no evidence that the item is absent. A
  caller that turned an empty row set into its own absence sentinel is making the inference this
  release removed from the library.
- `Client.ItemsByGUID` and `Client.ShowForEpisodeGUID` refuse an empty GUID with an error before any
  request, where `ItemsByGUID("")` previously returned `(nil, nil)` and `ShowForEpisodeGUID("")`
  `("", nil)`. A search that names nothing to match has no honest row set: zero rows read at a
  caller exactly like a GUID the library holds no item for, so an unset GUID field bought an answer
  that looks like absence. Check the field before searching, and report the error.
- `Client.ShowForEpisodeGUID` refuses every answer it will not read. A match whose
  `grandparentRatingKey` is set but is not a canonical rating key returns `*UnknownAnswerError`
  with code 200, and matches that disagree on their show return `ErrAmbiguousGUID`; both errors
  name the method and the route the search used. Neither names the GUID you searched, because it
  is your own argument and a value a caller passes can carry a credential into your logs. Nor
  does the first name the refused key, because a server or a proxy wrote that text. Both previously
  answered `("", nil)`, which reads at a caller exactly like "the GUID matched nothing", so a
  caller acting on no match was acting on an answer it must not act on. `("", nil)` now means only
  that no match named a show, either because nothing matched or because what matched is not an
  episode, and neither error says a show is gone: every match Plex listed exists.
- A `RawPath` answers `*UnknownAnswerError` on a 404, not `ErrRouteNotServed`. The call kind a
  descriptor carries has no route default: a descriptor nothing classified fails closed onto the
  unknown answer, the only class that can neither lose data nor claim a feature is unserved. Its
  message names no subject, because no builder said what the path addressed. On a read that error
  reports `IsTransient` true, so a generic retry wrapper re-asks a permanently unserved route until
  your attempt budget is spent. If you used `RawPath` to reach a route you degrade on quietly, or
  must not re-ask, call it through `Get` or `GetInto`, which send a route call.
- A zero `Path` or `ListPath`, and an empty path handed to `Get` or `GetInto`, are refused with an error before
  anything is sent. An empty path resolves to the server root, the route `Identity` reads, which
  answers 200 with an envelope holding no rows, so such a call used to decode as zero rows with a
  nil error: absence-shaped silence from an unset field or a missed map lookup. The row-returning
  fetchers refuse any `RawPath` that resolves to the root the same way, `"/"`, `"."` and `"./"`
  included, judged by the resolved target rather than the spelling. Build the path with a path
  builder or with `RawPath`, and read the root through `Identity`.
- A write's 404 reports `IsTransient` false. `RefreshMetadata`, `SetAudioStream`,
  `SetSubtitleStream` and `DisableSubtitles` still answer `*UnknownAnswerError` with code 404, but
  the flag a generic retry wrapper reads now says the request is not worth re-sending: the write's
  outcome is unknown, and the library sends a PUT once per call. The verdict
  keys on whether the method is a write, so every method RFC 9110 calls safe is a read and anything
  else, an unset method included, is a write. Re-read what
  the key or part holds, with `Metadata` or a stream read, and decide from that. A read's 404 is
  still transient.
- `*ResponseTooLargeError` carries a `Method` beside `Path` and `Limit`, so an over-cap read names
  the call that blew the cap. A composite literal without field names
  (`&plexapi.ResponseTooLargeError{"/x", 5}`) no longer compiles; name the fields.
- A 200 whose body is not one Plex answer is `*UnknownAnswerError` with code 200, where it was an
  unmatchable error built with `fmt.Errorf`. Two shapes reach this case. A body holding data after
  its JSON value is two concatenated answers, a stream of JSON values or an envelope with an error
  page appended. A non-empty body that starts no JSON value at all is whitespace alone, which a
  zero-byte body already answered this way. A wrong base URL or a proxy in front of Plex is what
  writes either. If you classified such an error by its text, or fell
  through to a transient default, match `IsUnknownAnswer` instead: the answer is not transient, so a
  refresh loop that re-asked it every few seconds now has a verdict to report to its operator.
  Every other decode failure is unchanged: a malformed body still unwraps to the
  `*json.SyntaxError` or `*json.UnmarshalTypeError` that `errors.As` reaches, and a body cut short
  of the length its transfer promised still unwraps to the `io.ErrUnexpectedEOF` that `errors.Is`
  reaches, whether the cut fell inside the JSON value or after it. That cut body is
  the one shape left outside the rule, and the sentinel carries the whole distinction: the transfer
  did not finish, so the answer is incomplete rather than complete and unusable, and the same
  request can answer completely next time, which is the opposite of what a wrong base URL does. A
  complete body holding no JSON value, which decoding reports as `io.EOF`, is the unknown answer
  above instead, because the same origin writes it again.
- `Path` on `*UnknownAnswerError`, `*StatusError` and `*ResponseTooLargeError` holds the route, the
  request path with no query string, where it held whatever the request target held. Plex accepts
  `X-Plex-Token` as a query parameter, so a target you build can carry the credential, and these
  fields reach your log store. A listing read's `Path` therefore no longer shows its `?type=` and
  paging parameters, and a message that quoted a filtered path now names the endpoint. Read the
  filter from the call you made, not from the error. The query is all that is stripped: a path you
  build yourself is rendered as you wrote it, so a credential pasted into one of its route segments
  still reaches the field. The one route this library builds from an argument templates that
  segment, so a `SharedServers` error names
  `/api/servers/{machineIdentifier}/shared_servers` rather than the identifier you passed.
- `New` refuses a base URL that carries a port with no host name, such as `http://:32400`. It names
  the "it must include a host" rule it already uses for `http://`. `url.Parse` fills `Host` with
  `":32400"` there, so the old check on `Host` alone accepted it. The client then dialed the local
  machine and sent the token to whatever listened on that port. The plain-HTTP warning stayed
  silent too, because it read the empty host name as a dotless container name. The usual source is
  a deployment template such as `http://${PLEX_HOST}:32400` with the variable unset. A consumer
  with that gap now fails at construction, where it used to start and read the wrong server. Check
  a base URL you build from a template before you upgrade.
- Every error that refuses an address names the rule it broke and renders no part of the address:
  `New` answers "invalid Plex server URL" with "it does not parse as a URL", "it must use the http
  or https scheme" or "it must include a host", and no longer quotes the URL or wraps the
  `*url.Error` that quotes it. A rejected request path, a refused rating key and a searched GUID are
  not rendered either. An operator who pastes a URL carrying `?X-Plex-Token=`, or the token itself,
  into the server-URL setting used to get that value in the startup error a consumer logs. Nothing
  actionable is lost: the rule says what to fix, and the value is the one you passed in. The
  plain-HTTP warning drops its `host` attribute for the same reason, and the over-cap warning
  renames its `path` attribute to `route`, carrying the same query-stripped value the error's
  `Path` field does. A log query that matches on either attribute name needs updating.
- `invalid rating key` no longer quotes the key. It names the rule instead: a rating key must be a
  canonical decimal integer. Beyond the route of a path you build yourself, which the `Path` bullet
  above covers, the two lists below are every value any error or log line in this package still
  renders with its own text. Caller-supplied, and all of them numbers:

  - the start and size of a page that is refused (`Page.validate`)

  Answer-carried, so they come from the server rather than from you:

  - the row counts, page offsets and listing totals the paging checks compare (`walkPage`,
    `pager.advance`)
  - the status code and the byte limit the typed errors name (`*StatusError`,
    `*ResponseTooLargeError`)
  - the line a malformed `SharedServers` document broke on

  A decode error names the JSON kind and a Go type the target you decoded into reaches, and the
  field path where the decoder itself produced the error, while a `FlexInt` or `FlexInt64` refusal
  names the type and the route:
  `encoding/json` decorates no error a field type returned.
  A `*json.SyntaxError` quotes the one character it stopped at, which cannot hold a credential.
  Any other decode failure, a field type's own unmarshaler among them, renders that category alone
  and no part of the error beneath it, which `errors.As` still reaches.

  A transport error renders no text of the standard library beneath it, because the HTTP client this library uses classifies what a round trip hands back. A malformed status code, version or `Content-Length` reads `malformed HTTP response`, and a malformed header line or trailer key reads `malformed response header`. A certificate that fails verification names the rule it broke rather than the hosts it was issued for. A proxy that echoes the token it was sent comes back as a refused tunnel or the opaque `transport failure`. `errors.As` still reaches the error underneath.

  A name that does not resolve is the one transport failure the client `New` builds renders an operand into. The opaque class tells an operator nothing to act on, so when the name that failed is the host you handed `New`, the message names that host and says it did not resolve. The host is read back from the base URL rather than from the resolver's answer, which is compared and never rendered. No other part of the lookup reaches the text. Configure a credential as the host and that is where it appears.

  Three failed lookups name no host at all. A proxy whose own name fails says that the proxy name did not resolve, because that name came from the environment rather than from you. Any other name that fails, such as one a dialer you pass with `WithHTTPClient` looks up, says that a name did not resolve. `TV.SharedServers` goes to plex.tv over a client of its own, which renders the class alone, so a lookup that fails there reads `transport failure`.

  Since httpclient/v2 v2.0.0-dev.20 no failed lookup names a host; the section "A transport failure renders its class alone" at the top of this guide gives the current wording.

  One rendered number is in neither list: the owner account id `AdminAccount` reports as missing is
  a constant this package owns.
