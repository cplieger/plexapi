# Upgrading

One section per release, newest first. Each entry names what to change before the upgrade compiles
and behaves.

## v3.1.0-dev.3 to v3.1.0-dev.4

`*StatusError` no longer carries the server's status line. A server or a proxy writes the reason phrase in that line, so it could hold a credential and carry it into every log that printed the error.

- The `Status` field is deleted. Read `Code` for the status, and `http.StatusText(Code)` for its standard text.
- `Error()` renders the code and its standard text, such as `403 Forbidden`, where it rendered the answer's own status line. A code with no standard text renders as the bare number. Code that matched the old text should match `Code` instead.

A GUID search no longer quotes a server-written key back into its error.

- `ShowForEpisodeGUID` answers `*UnknownAnswerError` with code 200 for a match whose `grandparentRatingKey` is not a canonical rating key, where it returned an untyped error. `IsUnknownAnswer` now matches it, and `IsTransient` answers false. Its message names the rating key rule and no longer quotes the key.
- An updated-since walk that refuses a page no longer names the row's rating key when the server repeats a row or ignores the `updatedAt` filter or sort. The message names the rule and the `updatedAt` values it compared.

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
| 404 with `X-Plex-Protocol`, on a call whose path names an object (a validated rating key, or a stream write's media part) | `*UnknownAnswerError`, `IsUnknownAnswer` true, transient on a read and not on a write | this server does not hold the item, section or media part the request named, which is not the same as that object being gone |
| 200 whose envelope does not hold the asked rating key | `*UnknownAnswerError` with `Code` 200, `IsUnknownAnswer` true, not transient | the same, and asking again changes nothing: Plex answered completely |
| 200 whose body holds data after its JSON value | `*UnknownAnswerError` with `Code` 200, `IsUnknownAnswer` true, not transient | the body is not one Plex answer, so a wrong base URL, a proxy or an origin that is not Plex wrote it, and the same origin writes the same body again |
| 200 whose non-empty body starts no JSON value | `*UnknownAnswerError` with `Code` 200, `IsUnknownAnswer` true, not transient | the answer carries no payload at all, which is what whitespace alone is, so a wrong base URL, a proxy or an origin that is not Plex wrote it, and the same origin writes it again; a zero-byte body already answered this way |
| 404 with `X-Plex-Protocol`, on a call the library could not classify (`RawPath`) | `*UnknownAnswerError`, `IsUnknownAnswer` true, transient on a read | this server does not hold or does not serve what the request named, and no builder classified the call, so whether that is an object or a route is unknown too |
| 404 with `X-Plex-Protocol`, on a call the library classified as a route (`Get`, `GetInto`, and a builder whose endpoint names no object) | `ErrRouteNotServed`, wrapped with the method and path | this server does not serve that route, which is no evidence that anything is gone, because the answer names no server |
| 401 | `*StatusError` with `Code` 401, `IsConfigError` true | a missing or wrong token |
| 404 with no `X-Plex-Protocol` | `*StatusError` with `Code` 404, `IsConfigError` true | something that is not your Plex server answered, or an intermediary stripped the header off a Plex 404 (below) |

Steps:

- `ErrNotFound` is deleted. A 404 on a call addressing a rating key is `*UnknownAnswerError`, which
  `IsUnknownAnswer` reports and which never means the item is gone.
- `IsNotFound` is deleted. Match `IsUnknownAnswer`, `errors.Is(err, ErrRouteNotServed)` or
  `IsConfigError`, whichever the call site means.
- `ItemExists` is deleted. No Plex answer proves a key is gone, so decide absence from a complete
  listing walk with `WalkSectionItems`. The walk is evidence, not proof: it reports what the section
  listed, and no listing answer carries the server's identity, so another Plex server behind a wrong
  base URL walks its own section, and a section whose storage is unmounted lists zero rows with a 200
  and ends the walk with no error, whatever that answer's `totalSize` says. `Sections`, where such
  a walk starts, answers the same way for a real empty library: a 200 whose envelope lists no
  `Directory` row is zero sections with a nil error. An answer carrying no `MediaContainer`
  envelope at all, which an empty body, `null` and `{}` are, is different: it holds no section list,
  so `Sections` returns `*UnknownAnswerError` with code 200 rather than an empty slice, and every
  page of the walk below it answers that way too, closing the
  door a wrong base URL or a non-Plex JSON origin would otherwise use to empty an index rebuilt from
  it. Pin the server with `Identity`'s `machineIdentifier`, and read a section that walks empty, or far shorter than before,
  as a fault to investigate rather than as items that went away.
- A 404 with no `X-Plex-Protocol` header is a configuration fault: a `*StatusError` with code 404,
  which `IsConfigError` reports. Code that treated every 404 alike now has to split this case out.
  An intermediary that strips the header moves the class the other way: a genuine Plex route 404
  then reads as that configuration fault instead of `ErrRouteNotServed`, so a degradation arm stops
  matching and a Plex Pass-gated endpoint looks like an operator fault. Caddy forwards the header in
  the recording the library ships; if a degradation arm stops firing behind a proxy, check that the
  answer still carries it before reading the error as a misconfigured base URL.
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
  `SectionItemsPage`, `WalkSectionItems`, `RecentlyAdded`, `UpdatedSince`, `CountSectionItems`,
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
  the identical request decodes the identical rows. It is not absence either, because another Plex
  server behind a wrong base URL answers a by-key read the same way, so check which server answered
  with `Identity`'s `machineIdentifier` before re-asking, and decide absence from a complete walk.
  A 404 on the same call is transient, and your own attempt budget bounds how often you re-ask.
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

  - the metadata type and the updated-since bound an updated-since listing refuses
    (`UpdatedSincePath`)
  - the start and size of a page that is refused (`Page.validate`, `walkUpdated`)
  - the updated-since bound a paging check names when a server sends an empty page, sends no unread
    row, or sends a listing that keeps growing (`updatedWalk.check`, `updatedWalk.advance`)

  Answer-carried, so they come from the server rather than from you:

  - the `updatedAt` of the row a paging check refuses, when a server ignores the `updatedAt` filter
    or sort or sends a row with no rating key (`updatedWalk.check`)
  - the row counts, page offsets and listing totals the paging checks compare (`walkPage`,
    `pager.advance`, `updatedWalk.check`, `updatedWalk.advance`)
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

  A transport error keeps the text of the standard library beneath it, and some of that text is the
  server's or the network's. Until the HTTP client this library uses ships its reduction of that
  text, these can hold a credential: `net/http` quotes a malformed status code, version, header
  line, `Content-Length` or trailer key, and a certificate that fails verification can name the
  hosts it was issued for. A failed DNS lookup names the host it looked up, and that one is a
  decision rather than a gap: the HTTP client's owner holds `*net.DNSError` out of that reduction,
  and the host named is the one you configured. A proxy that echoes the token it was sent into one
  of the other places, or a token pasted as the base URL's host, puts it in the error.

  One rendered number is in neither list: the owner account id `AdminAccount` reports as missing is
  a constant this package owns.
