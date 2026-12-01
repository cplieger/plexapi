# Upgrading

One section per release, newest first. Each entry names what to change before the upgrade compiles
and behaves.

## v3.0.0 to v3.1.0

Plex has no answer that means "this item is gone", so the library stopped claiming it had one. Match
the new errors, read none of them as absence, and rebuild every hand-made path value.

The error surface after this release:

| Answer from the server | What you get | What it means |
| --- | --- | --- |
| 404 with `X-Plex-Protocol`, on a call that validated a rating key | `*UnknownAnswerError`, `IsUnknownAnswer` true, transient | this server does not hold that key, which is not the same as the item being gone |
| 200 whose envelope does not hold the asked rating key | `*UnknownAnswerError` with `Code` 200, `IsUnknownAnswer` true, not transient | the same, and asking again changes nothing: Plex answered completely |
| 404 with `X-Plex-Protocol`, on any other call | `ErrRouteNotServed`, wrapped with the method and path | a route this server does not serve, or an object the path names that it does not hold |
| 401 | `*StatusError` with `Code` 401, `IsConfigError` true | a missing or wrong token |
| 404 with no `X-Plex-Protocol` | `*StatusError` with `Code` 404, `IsConfigError` true | something that is not your Plex server answered |

Steps:

- `ErrNotFound` is deleted. A 404 on a call addressing a rating key is `*UnknownAnswerError`, which
  `IsUnknownAnswer` reports and which never means the item is gone.
- `IsNotFound` is deleted. Match `IsUnknownAnswer`, `errors.Is(err, ErrRouteNotServed)` or
  `IsConfigError`, whichever the call site means.
- `ItemExists` is deleted. No Plex answer proves a key is gone, so decide absence from a complete
  listing walk with `WalkSectionItems`. The walk is evidence, not proof: it reports what the section
  listed, and no listing answer carries the server's identity, so another Plex server behind a wrong
  base URL walks its own section, and a section whose storage is unmounted lists zero rows with a 200
  and ends the walk with no error. Pin the server with `Identity`'s `machineIdentifier`, and read a
  section that walks empty, or far shorter than before, as a fault to investigate rather than as
  items that went away.
- A 404 with no `X-Plex-Protocol` header is a configuration fault: a `*StatusError` with code 404,
  which `IsConfigError` reports. Code that treated every 404 alike now has to split this case out.
- A route or feature 404 from Plex is `ErrRouteNotServed`, wrapped with the method and path. A Plex
  Pass-gated statistics endpoint on a server without Plex Pass, a server with no updater, a 404 on
  the identity route and a stream write against a part the server does not hold all match it. A
  missing or wrong token does not: that is a 401, so degrading on `ErrRouteNotServed` does not
  swallow a credential fault.
- `Path` and `ListPath` are no longer string types. Build one with a path builder, or with
  `RawPath("/x")` for an endpoint no builder models; `plexapi.Path("/x")` no longer compiles, and
  `string(path)` becomes `path.String()`.
- A 404 from `FetchMetadata`, `FetchMetadataList` or `FetchDirectory` now follows the path's
  builder. A path that validated a rating key, which is every `ListPath` and `MetadataPath`,
  `ChildrenPath` and `AllLeavesPath`, answers `*UnknownAnswerError`; match it with
  `IsUnknownAnswer`, not `errors.Is(err, ErrRouteNotServed)`.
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
- `Client.ShowForEpisodeGUID` refuses an answer it will not read. A match whose
  `grandparentRatingKey` is not a canonical rating key returns an error, where it previously
  answered `("", nil)` like "the GUID matched nothing". It still answers `("", nil)` for no match
  and for matches that disagree on their show.
