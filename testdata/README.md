# Recorded answers

Each JSON file here is one recorded HTTP answer. The `PMS` column owns its origin: the Plex Media Server version the answer came from, or the record that the origin was not Plex at all. Most captures are read-only `GET`s against a real Plex server, and the tables say where that does not hold: `answers/` holds seven `PUT` captures and two answers no Plex server wrote. Where a capture sent a token at all, it went in the `X-Plex-Token` header, so no URL and no answer carried one.

A test comment naming a version reads it from these tables only where it cites this file: `TestUpdatedSinceRecordedAnswer` in `endpoints_test.go` and `TestDecodeUpgradedFilePair` in `types_test.go`. The comments on `TestSessionsDecodesSessionGraph` and `TestIdentityAndAdminAccount` name Plex 1.43.3, a version no row here carries, because they record a live wire-shape check against a running server rather than a fixture.

The files in this directory are bodies only. The files in `answers/` are whole answers, with the status and the headers the rule reads.

## Bodies

Recorded with `curl` and a read-only `GET` on 2026-10-17, 2026-10-18 and 2026-10-19.

| File | PMS | Request | What it pins |
| --- | --- | --- | --- |
| `sections.json` | 1.43.4 | `GET /library/sections` | The section directory: keys, types, titles, `scannedAt` and locations |
| `movie-two-sidecars.json` | 1.43.4 | `GET /library/metadata/<key>` for a movie with two sidecar subtitle files | `Part.file`, and `Stream.key` on the two sidecar streams only, never on an embedded track |
| `two-episode-file.json` | 1.43.4 | `GET /library/sections/<key>/all?type=4&id=<a>,<b>` for two episodes stored in one file | One `Part.file` path under both episodes |
| `recently-added.json` | 1.43.4 | `GET /library/sections/<key>/all?type=1&sort=addedAt:desc&addedAt>=1791504000` | A recently-added read of a movie section, newest first. Recorded at one offset under that single sort key, which is why `Client.RecentlyAdded` sends exactly it, plus `includeGuids=1`, and reads the window in one answer: nothing here or elsewhere measures whether two offsets of this route's `addedAt` order compose, and this route answers 500 to a sort field it does not know, so no second key is sent and no page of it is asked for |
| `upgraded-file-before.json` | 1.43.4 | `GET /library/sections/<key>/all?type=4`, cut to the one episode's row with `size` set to 1, recorded before its file was upgraded | The episode as it stood: its `addedAt`, `updatedAt`, media, part and file |
| `upgraded-file-after.json` | 1.43.4 | `GET /library/sections/<key>/all?type=4&id=<key>` for the same episode, after Plex scanned the upgraded file | An upgrade keeps `ratingKey` and `addedAt`, moves `updatedAt`, and gives the media and part new ids and the new `Part.file` |
| `updated-since.json` | 1.43.4 | `GET /library/sections/<key>/all?type=4&sort=updatedAt:asc&updatedAt>=1792200404&X-Plex-Container-Start=0&X-Plex-Container-Size=50` | An updated-since read: every row at or after the bound and ascending by `updatedAt`, eight rows sharing one second, and the upgraded episode last with its moved `updatedAt` and kept `addedAt`. It was recorded under `sort=updatedAt:asc`, one key, which is what `Client.UpdatedSince` still sends, plus `includeGuids=1`. Its rows measure 2.6 KB each, and the `Guid` array a by-key row carries measures 66 bytes for two identifiers, so a listing row asked for with `includeGuids=1` is about 2.7 KB: that is the number `DefaultMaxListRows` and the whole-listing page window are derived against. Its `MediaContainer` also carries `"offset": 0` beside `size` and `totalSize`, which is the measurement a resumed read's window check rests on |

## File search bodies

Recorded on 2026-12-05 against Plex Media Server 1.43.6.11212, a fresh server with one movie section (key 1) holding `/data/plexmedia/movies/Probe Movie (2020)/Probe Movie (2020).mkv` as rating key 1. Each was asked with `Accept: application/json`, under the route `GET /library/sections/1/all?type=1&file=<that path, query-escaped with a space as %20>`, and its `librarySectionUUID` scrubbed.

| File | Paging asked | What it pins |
| --- | --- | --- |
| `file-search-paged-past-end.json` | `X-Plex-Container-Start: 1` and `X-Plex-Container-Size: 1`, as headers | `size` 0 under `totalSize` 1: a count above the rows listed, which a file search refuses as more matches than one page |
| `file-search-unpaged-hit.json` | none | No page asked, no `totalSize` sent, so a file search refuses it even beside its row |
| `file-search-unpaged-miss.json` | none, for a path the section does not hold | `size` 0 and no `totalSize`: an uncounted miss, refused rather than read as no match |

The same run measured that a show section answers 500 to the search when no `type` is sent, which is why `ItemsByFile` refuses a type other than `MetadataTypeMovie` or `MetadataTypeEpisode`. A section key the server does not hold answers the 404 in `answers/answer-file-search-section-missing.json`.

## File search answers, in `answers/`

Recorded by subflux for this library and published in `cplieger/subflux` under `internal/mediaserver/plex/testdata/search/` and `metadata/`, whose README describes the server they came from: Plex Media Server 1.43.7.11114, unclaimed and reached from an allowed network, so no request carried a token, with a movie section (key 1) at `/data/plexmedia/movies` and a show section (key 2) at `/data/plexmedia/tv`. Each file is copied byte for byte, one JSON object with the fields `request`, `pms`, `status`, `headers` and `body`. subflux scrubbed them before publishing: none carries a token, a `machineIdentifier` or a host path, and each `librarySectionUUID` already has the placeholder form "Scrubbing" below names. Every search asks its page as query parameters, `X-Plex-Container-Start=0&X-Plex-Container-Size=100`, which is the request `Client.ItemsByFile` sends, and `TestItemsByFileRecorded` serves each answer only to its own request line. A search's `-item-<key>` companion is the by-key answer of an item the search returns. Every answer is a 200 carrying `X-Plex-Protocol`.

| File | PMS | Request | What it pins |
| --- | --- | --- | --- |
| `answer-file-search-counted-zero.json` | 1.43.7.11114-4b588ea35 | `GET /library/sections/1/all?type=1&file=%2Fdata%2Fplexmedia%2Fmovies%2FNo%20Such%20Movie%20%281999%29%2FNo%20Such%20Movie%20%281999%29.mkv&X-Plex-Container-Start=0&X-Plex-Container-Size=100` | A file no item holds: `size` 0, `totalSize` 0 and `offset` 0 beside no `Metadata`, a counted zero `ItemsByFile` reads as no match |
| `answer-file-search-movie-hit.json` | 1.43.7.11114-4b588ea35 | `GET /library/sections/1/all?type=1&file=%2Fdata%2Fplexmedia%2Fmovies%2FProbe%20Movie%20%282020%29%2FProbe%20Movie%20%282020%29.mkv&X-Plex-Container-Start=0&X-Plex-Container-Size=100` | Item 3, whose one part's `file` is the asked path byte for byte, under `size` 1, `totalSize` 1 and `offset` 0 |
| `answer-file-search-show-hit.json` | 1.43.7.11114-4b588ea35 | `GET /library/sections/2/all?type=4&file=%2Fdata%2Fplexmedia%2Ftv%2FProbe%20Show%2FSeason%2001%2FProbe%20Show%20-%20S01E01.mkv&X-Plex-Container-Start=0&X-Plex-Container-Size=100` | Item 9, an episode found by its file in a show section under `type=4` |
| `answer-file-search-two-episode-file.json` | 1.43.7.11114-4b588ea35 | `GET /library/sections/2/all?type=4&file=%2Fdata%2Fplexmedia%2Ftv%2FProbe%20Show%2FSeason%2001%2FProbe%20Show%20-%20S01E03-E04.mkv&X-Plex-Container-Start=0&X-Plex-Container-Size=100` | Items 11 and 12, two episodes whose parts name one file, under `size` 2 and `totalSize` 2 |
| `answer-file-search-multipart.json` | 1.43.7.11114-4b588ea35 | `GET /library/sections/1/all?type=1&file=%2Fdata%2Fplexmedia%2Fmovies%2FPart%20Film%20%282020%29%2FPart%20Film%20%282020%29%20-%20pt2.mkv&X-Plex-Container-Start=0&X-Plex-Container-Size=100` | Item 2 listed once with both its parts, the asked file second |
| `answer-file-search-case-only.json` | 1.43.7.11114-4b588ea35 | `GET /library/sections/1/all?type=1&file=%2Fdata%2Fplexmedia%2Fmovies%2Fprobe%20movie%20%282020%29%2Fprobe%20movie%20%282020%29.mkv&X-Plex-Container-Start=0&X-Plex-Container-Size=100` | The movie's path lowercased: Plex lists item 3, whose part is the mixed-case file, so `ItemsByFile` drops it and answers no match |
| `answer-file-search-movie-hit-item-3.json` | 1.43.7.11114-4b588ea35 | `GET /library/metadata/3` | Item 3 by key: the one part its search row carries |
| `answer-file-search-show-hit-item-9.json` | 1.43.7.11114-4b588ea35 | `GET /library/metadata/9` | Item 9 by key: the one part its search row carries |
| `answer-file-search-two-episode-file-item-11.json` | 1.43.7.11114-4b588ea35 | `GET /library/metadata/11` | Item 11 by key, its part naming the shared file |
| `answer-file-search-two-episode-file-item-12.json` | 1.43.7.11114-4b588ea35 | `GET /library/metadata/12` | Item 12 by key, its part naming the same file |
| `answer-file-search-multipart-item-2.json` | 1.43.7.11114-4b588ea35 | `GET /library/metadata/2` | Item 2 by key: both parts, in the order its search row lists them |

## Subtitle codec answers, in `answers/`

Recorded on 2026-12-20 against Plex Media Server 1.43.6.11212-fa660d0cd, a fresh unclaimed server with no network, reached on its own loopback, so no request carried a token. Its one movie section (key 1, at `/data/movies`) held eight two-second movies made for the capture: seven with one subtitle track inside the file and one with six sidecar subtitle files. Each answer is `GET /library/metadata/<key>` with `Accept: application/json`, one JSON object with the fields `request`, `pms`, `status`, `headers` and `body`, scrubbed as below. They pin the `codec` word Plex sends for each subtitle format, which the `SubtitleCodec` constants and `Kind` are held to by `TestSubtitleCodecsMatchRecordedAnswers`.

| File | Subtitle source | `codec` | `Kind` |
| --- | --- | --- | --- |
| `answer-subtitle-codec-subrip.json` | SubRip inside an MKV | `srt` | text |
| `answer-subtitle-codec-ass.json` | ASS inside an MKV | `ass` | styled |
| `answer-subtitle-codec-ssa.json` | SSA inside an MKV | `ass` | styled |
| `answer-subtitle-codec-webvtt.json` | WebVTT inside an MKV | `webvtt` | text |
| `answer-subtitle-codec-movtext.json` | mov_text (tx3g) inside an MP4 | `mov_text` | text |
| `answer-subtitle-codec-vobsub.json` | a DVD subtitle inside an MKV | `vobsub` | image |
| `answer-subtitle-codec-dvbsub.json` | a DVB subtitle inside an MKV | `dvb_subtitle` | image |
| `answer-subtitle-codec-sidecars.json` | six sidecar streams from seven files beside one MKV: `.srt`, `.ass`, `.ssa`, `.vtt`, `.smi`, and an `.idx` and `.sub` pair read as one stream | `srt`, `ass`, `ssa`, `vtt`, `smi`, `idx` | text, styled, styled, text, text, image |

`pgs` (image) comes from `answer-item-present.json` in the next table. Each sidecar stream also carries the file's path as `file`. No recording here carries a closed-caption track (`eia_608`), `xsub`, `ttml` or a plain `.txt` sidecar, so no constant names them and `Kind` reads them as `SubtitleUnknown`.

## Answers to a change, in `answers/`

Recorded on 2026-12-27 against Plex Media Server 1.43.6.11212, a fresh unclaimed server with no network, reached on its own loopback, so no request carried a token. Its movie section held two-second movies made for the capture, each with two audio and two subtitle tracks. After each of the first three, `GET /library/metadata/1` showed the track the request named as selected, or no subtitle track.

| File | Request | Status | What it pins |
| --- | --- | --- | --- |
| `answer-write-audio.json` | `PUT /library/parts/1?audioStreamID=3&allParts=1` | 200 | A change that worked: an empty body, `Content-Type: text/html` and `X-Plex-Protocol: 1.0` |
| `answer-write-subtitle.json` | `PUT /library/parts/1?subtitleStreamID=5&allParts=1` | 200 | The same for a subtitle track |
| `answer-write-subtitle-off.json` | `PUT /library/parts/1?subtitleStreamID=0&allParts=1` | 200 | The same for subtitles turned off |
| `answer-write-refresh.json` | `PUT /library/metadata/1/refresh` | 200 | The same for a metadata refresh |
| `answer-write-audio-unknown-stream.json` | `PUT /library/parts/1?audioStreamID=999999&allParts=1` | 400 | A stream the part does not hold is refused with an HTML page, and the selection stays |

## Whole answers, in `answers/`

Recorded on 2026-12-01, each as one JSON object with the fields `request`, `pms`, `status`, `headers` and `body`. Every direct 404 below is byte-identical: a missing key, an unserved route, a refresh of a missing key, a stream write against a part the server does not hold, and a by-key read with no token or a wrong one all produce one answer, which is why no answer in this library reports that an item is gone. A credential fault does not produce it: Plex answers the existence question first, so a key the server holds answers 401 without a usable token while a key it does not hold answers 404 whatever token is sent. The two rows that came through the reverse proxy in front of Plex arrived over HTTP/2, which lowercases header names and drops `Content-Length`. The last row came through a local Caddy over HTTP/1.1, configured to add `X-Plex-Protocol` to an origin that is not Plex.

| File | PMS | Request | Status | `X-Plex-Protocol` | What it pins |
| --- | --- | --- | --- | --- | --- |
| `answer-item-missing.json` | 1.43.7.11114 | `GET /library/metadata/99999999`, a key the server does not hold | 404 | yes | A by-key read of a missing key is an unknown answer, never absence |
| `answer-route-missing.json` | 1.43.7.11114 | `GET /this/route/does/not/exist` | 404 | yes | The same answer for an unserved route, which is what makes the header useless as an absence witness |
| `answer-refresh-missing.json` | 1.43.7.11114 | `PUT /library/metadata/99999999/refresh` | 404 | yes | A refresh PUT's 404 shows nothing about the item |
| `answer-stream-write-missing.json` | 1.43.7.11114 | `PUT /library/parts/99999999?audioStreamID=1&allParts=1`, a part the server does not hold | 404 | yes | A stream write's path names a media part, so its 404 is an unknown answer and a failed write, never a route a caller may degrade on |
| `answer-no-token.json` | 1.43.7.11114 | `GET /library/metadata/99999999` with no token at all | 404 | yes | A missing key answers 404 even with no token: the existence question is answered before the credential one |
| `answer-missing-key-bad-token.json` | 1.43.7.11114 | `GET /library/metadata/99999999` with a wrong token | 404 | yes | The same 404 for a wrong token, so a by-key 404 carries no credential meaning |
| `answer-held-key-no-token.json` | 1.43.7.11114 | `GET /library/metadata/677391`, a key the server holds, with no token | 401 | yes | A credential fault on a key the server holds is a 401, not a 404 |
| `answer-route-no-token.json` | 1.43.7.11114 | `GET /status/sessions` with no token | 401 | yes | A route call's credential fault is a 401 too, so `ErrRouteNotServed` carries no credential cause |
| `answer-identity.json` | 1.43.7.11114 | `GET /identity` | 200 | yes | A route call's real Plex 200 decodes, so only a 404 makes the server-identity check fatal. `Client.Identity` reads `/`, which no capture covers, so the test that reads this row drives the path the capture holds |
| `answer-item-present.json` | 1.43.7.11114 | `GET /library/metadata/677391`, a key the server holds | 200 | yes | A 200 whose envelope holds the asked key |
| `answer-file-search-section-missing.json` | 1.43.6.11212 | `GET /library/sections/99/all?type=1&file=…`, a section key the server does not hold | 404 | yes | A file search names its section, so a 404 there is an unknown answer, never a file no item holds |
| `answer-proxy-route-missing.json` | 1.43.7.11114, through Caddy | `GET /this/route/does/not/exist` through the reverse proxy | 404 | yes, name lowercased | A proxied Plex 404 keeps its classification |
| `answer-wrong-base.json` | not Plex: the site a reverse proxy served instead | `GET /library/metadata/99999999` against a base URL pointing at another site | 404 | no | A 404 no Plex server wrote is a configuration fault |
| `answer-proxy-added-marker.json` | not Plex: a local origin behind a proxy that adds the marker | any GET against a base URL pointing at a non-Plex origin behind a Caddy running `header_down X-Plex-Protocol 1.0` | 404 | yes, the proxy added it | The rule's one fail-open direction: an injected marker takes a configuration fault to the Plex branch, so the call decides the class, and neither class is absence |

Two routes carry no recording and need none. `GET /`, the route `Client.Identity` reads, is covered by the `answer-identity.json` row above, which pins `/identity` as the same kind of route call. A 404 whose `X-Plex-Protocol` value is not `1.0` has no recording because this server writes `1.0` on every answer, and the test that pins how the value is read says so.

Ten captures are owed, each with what it settles. Two of them, the immutable sort key and the default order of a section listing, block any sort returning to an offset-paged section read. They are the directory's highest priority: a measured immutable key would give those reads a fixed order at no cost to any caller.

- Whether the query form of a nonzero start is echoed, as plexapi sends it: `GET /library/sections/<key>/all?type=1&X-Plex-Container-Start=10&X-Plex-Container-Size=10` read for the `offset` its `MediaContainer` carries. The echo is measured for the header form at a nonzero start and for the query form only at start 0 ("A nonzero start's offset echo" below). Every paged read this library builds sends the query form. Until it lands, a read resumed at a nonzero start claims no completeness unless its first answer names that offset, which `docs/walks.md` states. The stop stays whatever it shows, as the guard for a server answering another window.

- The recently-added route's sort: `GET /library/sections/<key>/all?type=1&sort=addedAt:desc` read at two overlapping offsets, start 0 size 20 against start 10 size 10, repeated. It settles whether that route's offsets compose, which `Client.RecentlyAdded` needs before it can page. Until it lands, that call reads one capped answer and reports no completeness.
- plex.tv's empty answer: a `GET /api/servers/<id>/shared_servers` answer with a payload-less body. It settles whether such a body is plex.tv's empty-list shape or an answer that carried no payload at all. Until it lands, `TV.SharedServers` keeps reading an empty body as zero shared servers with a nil error, the one stated exception to the envelope rule the media-server client applies. When it lands, that arm moves onto the envelope rule.
- An immutable sort key, on every section kind read: `GET /library/sections/<key>/all?sort=id:asc` against the same read with no sort, on a movie, show, artist, photo and home-video section. It settles whether these reads can be given a fixed order on a key Plex never moves. The measurement below was taken on a video section under `updatedAt:asc,id:asc`. An unknown sort field answers 500 on that route rather than being ignored, and the paged section reads cover every section kind, so no sort goes out until this lands.
- The default order of a section listing: the same `GET /library/sections/<key>/all` read at two overlapping offsets with no sort at all, on each of those section kinds. It settles what order these reads actually get today and whether its windows compose, which is what the paged section reads rest on in the meantime.
- A row that moves mid-read: one section read in two windows, with a `RefreshMetadata` on a row of the first window between the two requests. It settles what the walk hands back when a row's place in the server's default order moves mid-read: the walk discloses that such a row can be skipped or read twice, and nothing measures which.
- The listing route's `includeGuids=1`: `GET /library/sections/<key>/all?type=1&includeGuids=1` read as a one-row window against the same read without the parameter. It settles whether a listing row carries its `Guid` array when it is asked for, which every section listing read now asks. The recordings predate the parameter, and the by-key answers are what measure the array itself. Until it lands, a blank `Guid` array on a listing row is unmeasured rather than an item with no external identifier, which `docs/walks.md` and `docs/migrating.md` both say.
- The history route's count: `GET /status/sessions/history/all?viewedAt>=<a bound inside the history>` read against the same route with no filter. It settles whether that envelope counts the filtered window or the whole history, which only the section listing route measures (`updated-since.json`, `totalSize` 9 with 9 rows under `updatedAt>=N`). An unfiltered count would end a filtered walk on a stop that never happened, so until it lands `Client.WalkHistory` weighs no count and refuses no answer on one. Its ends are a rowless first answer counting 0 or more, which is complete, `StopEndUnconfirmed`, `StopWindowUnconfirmed` and the row cap (`docs/walks.md`).
- A paged answer matching no row: `GET /library/sections/<key>/all?type=1&X-Plex-Container-Start=0&X-Plex-Container-Size=10` on an empty section, and the same window of an `updatedAt>=<a bound past every row>` query. It settles whether an answer listing no row still carries a `totalSize`, the field that measures the emptiness. Every capture here that carries the field carries rows beside it, so four reads rest on it unmeasured. Until it lands, `Client.WalkSectionItems`, `Client.SectionItems`, `Client.WalkHistory` and `Client.UpdatedSince` report `StopEndUnconfirmed` for an answer carrying no count beside no row (`docs/walks.md`).
- The history route's row identity: the same filtered `GET /status/sessions/history/all` answer, read for whether its rows carry a `historyKey`, the field `Client.WalkHistory` would recognise a repeated page by. No capture of that route exists here, so the walk reads no identity on it at all. `historyKey` is uncaptured, and the measurement above records no `ratingKey` on the captured server's rows. The view a row names (`ratingKey`, `viewedAt` and `accountID`) is shared by two plays of one item inside one second. So no stop is read from an identity there, and no repeated page is reported until it lands.

Each answer keeps only the headers an allowlist admits: `Content-Type`, `Via` and `X-Plex-Protocol`, in the case the capture delivered them. `Date`, `Connection`, `Keep-Alive`, `Cache-Control`, `Content-Length`, `Server`, `Alt-Svc`, `Etag`, `Vary`, `X-Powered-By` and the `X-Plex-Content-*-Length` pair are dropped: no rule reads them, `Date` and `Etag` change on every capture, and a stale `Content-Length` would contradict the body a test server writes. `TestFixturesHoldNoSecret` enforces the allowlist and requires a `pms` version on every file.

## Scrubbing

Before a file was copied in, a script rewrote these values:

- `machineIdentifier` and `clientIdentifier` became `machine-id-0` and `client-id-0`.
- Every `uuid` and `librarySectionUUID` became `00000000-0000-4000-8000-<n>`, numbered in order of first appearance, so equal values stay equal.
- Every `tagKey` became `tagkey-<n>` the same way.
- Any `X-Plex-Token` query parameter was removed.
- Account, family and host names in titles, collections and paths became a neutral word.
- `answer-wrong-base.json`'s body was cut to a short neutral HTML 404 page. The capture was a 2.6 KB page naming its host and its framework, and the only fact the rule reads from it is that the answer is HTML with no `X-Plex-Protocol` header.

The script refused to write a file that still held `X-Plex-Token`, `X-Api-Key`, `apikey=`, `accessToken`, `authToken` or the server's host name. `TestFixturesHoldNoSecret` checks the five credential markers and the placeholder forms on every file, and gitleaks scans the directory in CI.

## Measurements with no recorded answer here

These were measured against Plex Media Server 1.43.7.11114, on a movie section of 4461 items, and the raw answers are not in this repository. Code and tests that rest on them cite this section. Each test pins the behaviour with a server that imitates it rather than with a body, which is the reason the mechanism is spelled out here.

| Measured | What was asked | What came back |
| --- | --- | --- |
| The section listing route honours a second sort key | `sort=updatedAt:asc,id:asc` against `sort=updatedAt:asc`, start 0, size 20, and the same pair with a 300-row sample | 200 both ways, and a tied second came back in a different order under each: the second key is applied, and under it every tie group ascends by rating key. One server, one version, one video section, so it measures nothing about the artist, photo and home-video sections these reads also cover, which is why no sort goes out at all |
| An unknown sort field is refused, not ignored | `sort=notafield:asc`, and `sort=updatedAt:asc,notafield:asc` | 500 both times, so a sort string is part of the wire contract and cannot be a silently ignored no-op |
| Offset paging under the compound sort is stable | start 10, size 10 against start 0, size 20 | the slice is rows 11 to 20 of the wider page, in the same order. It measures the compound sort's windows, not the no-sort order these reads send today |
| The history route refuses a second sort key | `GET /status/sessions/history/all?sort=viewedAt:asc,id:asc&viewedAt>=0` | 400, as does a bogus second field, while the single-key form answers 200: the history walk can neither order nor page inside a tied `viewedAt` second |
| The `updatedAt` filter drops rows that carry no `updatedAt` | the section unfiltered, then `updatedAt>=0` | 4461 rows unfiltered and 4455 under the filter: the six rows missing are exactly the six that carry no `updatedAt`, so no bound, 0 included, reaches them |
| The history route's rows carry no `ratingKey` | the 24,545 rows of `GET /status/sessions/history/all`, read for that field | not one of them carries it, so the view a row names cannot identify one on this server, which is half of why `Client.WalkHistory` reads no identity at all and no stop of that route is read from one |

## A nonzero start's offset echo

These four answers were recorded against Plex Media Server 1.43.6.11212 and are held outside this repository, bodies included, except the first, which is `file-search-paged-past-end.json` above. Plex echoes the start it was asked for in `MediaContainer.offset`, not a base offset and not zero:

| Recording | Route | Start sent as | What came back |
| --- | --- | --- | --- |
| `file-search-section-paged-1-1` | `GET /library/sections/1/all?type=1&file=…` | `X-Plex-Container-Start: 1`, a header | `offset` 1, `size` 0, `totalSize` 1 |
| `file-search-substring-paged-1-1` | `GET /library/all?file=…` | `X-Plex-Container-Start: 1`, a header | `offset` 1, `size` 1, `totalSize` 2 |
| `section-all-paged-0-1` | `GET /library/sections/1/all` | `X-Plex-Container-Start: 0`, a header | `offset` 0, `size` 1, `totalSize` 1 |
| `file-search-substring-paged-query` | `GET /library/all?file=…` | `X-Plex-Container-Start=0`, a query parameter | `offset` 0, `size` 1, `totalSize` 2 |

The form the start is sent in is what limits this. Both nonzero-start recordings send `X-Plex-Container-Start` as an HTTP header, while every paged read plexapi builds sends it as a query parameter, and every query-form recording is at start 0, the six subflux file searches in `answers/` included, each naming `offset` 0. So the echo is measured for the header form at a nonzero start and for the query form only at zero, which is why the narrower capture above stays owed.

The first row is also a start past the end: `offset` 1 against `totalSize` 1 with no row. That is the resumed read `StopBelowTotal`'s own documentation excludes rather than an instance of that stop. The answer named the offset the read asked for, so the read ends complete with no row, and this recording is that clean end's fixture.
