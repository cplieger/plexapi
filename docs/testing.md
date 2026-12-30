# Testing with plextest

This page is for developers who test code that reads Plex through plexapi. It covers `plextest`, the fake Plex Media Server in this module. It shows how to reach the fake, what it serves from the data you set, how to script an answer, and which requests fail your test.

plexapi's own tests run on plextest, so the fake answers the way the client expects Plex to. Where a recorded Plex answer measures a behaviour, the fake follows the recording. The [fixture conventions](#fixture-conventions) list what no recording measures.

## Reach the fake

`plextest.New(t)` builds the fake and registers its cleanup with `t`. It opens no socket until you ask for one. There are two ways in:

- `URL()` starts a loopback listener on its first call and returns its base URL. Build the client with `plexapi.New(s.URL(), masked.NewSecret(plextest.Token), plexapi.WithMaxAttempts(1))` when a scripted fault must not be retried.
- `Transport()` serves the same fake in process, with no socket. Build the client with `plexapi.WithHTTPClient(&http.Client{Transport: s.Transport()})`, which also replaces plexapi's retry transport.

A test in a `testing/synctest` bubble calls `New` inside the bubble, with the bubble's `t`, and uses `Transport()`. A held request then waits on the bubble's clock.

```go
func TestSections(t *testing.T) {
	s := plextest.New(t)
	s.SetSections(plexapi.Section{Key: "1", Type: plexapi.SectionTypeMovie, Title: "Movies"})
	c, err := plexapi.New(s.URL(), masked.NewSecret(plextest.Token), plexapi.WithMaxAttempts(1))
	if err != nil {
		t.Fatal(err)
	}
	if sections, err := c.Sections(t.Context()); err != nil || len(sections) != 1 {
		t.Errorf("Sections() = %v, %v", sections, err)
	}
}

func TestHeldRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := plextest.New(t)
		s.Hang("GET /status/sessions") // held until cleanup
		c, err := plexapi.New("http://plex.test", masked.NewSecret(plextest.Token),
			plexapi.WithHTTPClient(&http.Client{Transport: s.Transport()}))
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		if _, err := c.Sessions(ctx); err == nil || ctx.Err() == nil {
			t.Errorf("held read = %v, want it to end at its deadline", err)
		}
	})
}
```

A `Server` comes only from `New`.

Cleanup releases every held request, then closes the listener if one was started. A request still held at cleanup ends with a broken connection, never an empty answer. A request through the transport after cleanup fails at once with `plextest: server closed`.

## Serve data

The setters take plexapi's own types and store deep copies, so a test can change its values after the call. Each setter replaces what it names.

| Request | Answered from |
| --- | --- |
| `GET /` | `SetIdentity`. Before it, `ServerIdentity{MachineIdentifier: "plextest"}` with its other fields at zero |
| `GET /library/sections` | `SetSections` |
| `GET /library/sections/<key>/all` | `SetItems` for that key, under the listing rules below. A key no section has gets Plex's marked 404 once its request passes them |
| `GET /library/metadata/<key>` | The item `SetItems` holds under that rating key, or Plex's marked 404 |
| `PUT /library/metadata/<key>/refresh` | An empty 200 for a key `SetItems` holds, or Plex's marked 404 |
| `GET /library/metadata/<key>/children` | The items of `SetItems` whose `ParentRatingKey` is that key: the seasons of a show, the episodes of a season |
| `GET /library/metadata/<key>/allLeaves` | The items of `SetItems` whose `GrandparentRatingKey` is that key: every episode of a show |
| `GET /accounts` | `SetAccounts`. Before it, the owner alone, `Account{ID: 1, Name: "Administrator"}`, as on a new server |
| `GET /status/sessions` | `SetSessions` |
| `GET /status/sessions/history/all` | `SetHistory`, under the history rules below |

Sessions are not catalog data. An item you set only with `SetSessions` has no by-key answer.

### The token

Every request needs the header `X-Plex-Token: plextest.Token`. A request with another token, or none, gets Plex's own answer, which the recordings measure:

- A marked 404 for a by-key path whose key `SetItems` does not hold, and for a route plexapi never reads.
- A marked 401 otherwise.

The by-key paths are `/library/metadata/<key>` with its `/refresh`, `/children` and `/allLeaves`, and `/library/parts/<id>`. A key in a session or a script does not count as held. A request the token check refuses takes no hang, uses no script and fails no test.

### Listings

- `type=<n>` lists the section's items whose `Type` is that word: 1 `movie`, 2 `show`, 3 `season`, 4 `episode`. With no `type`, a movie section lists its movies and a show section its shows. A home-video section lists as a movie section.
- A filter is `addedAt>=N` or `updatedAt>=N`, with the `>` plain or as `%3E` and N in decimal digits, an optional `-` first, within an `int64`. Any other comparison is unmodelled, such as Plex's `>>=`, which means later than N. Under `updatedAt>=`, an item whose `UpdatedAt` is 0 or less is left out, whatever the bound.
- `sort` takes one key, `addedAt` or `updatedAt`, with `:asc` or `:desc`. Items that tie keep the order you set them in. An item's `AddedAt` or `UpdatedAt` at 0 or less is stored as 0, the value your code reads when the answer leaves the field out, so a filter and a sort see 0 too.
- `file=<path>` lists the items whose parts hold the path as a substring, compared case-insensitively, each item once. A show section answers 500 to a file search with no `type`, as Plex does.
- A parameter's value is percent-decoded, so `+` and `%20` both read as a space and `%2B` as a plus. A filter's bound is read raw. plexapi sends a space as `%20`, because how Plex reads a bare `+` is not measured.
- The window is `X-Plex-Container-Start` and `X-Plex-Container-Size`, each a row count in decimal digits within a Go `int`, read from the query or from the headers. When both are present, the query wins and the header is not read. A missing start is 0, and a missing size means every row from the start.
- `SetPageCap(n)` caps every listing and history page served from data to n rows, an unwindowed one included. A cap of 0 or less removes it. A scripted answer is sent as given.
- The envelope: `size` counts the rows sent. A request that asks for a window also gets `totalSize`, which counts every match, and `offset`, which echoes the start asked for. A request that asks for no window gets `size` only.

### Seasons and episodes

- `/children` and `/allLeaves` find what lies below a show or a season by the keys your items carry, so give each season its `ParentRatingKey` and each episode its `ParentRatingKey` and `GrandparentRatingKey`. Asking for the seasons of a show whose episodes name a season you did not set fails your test. Rows keep the order you set them in and are written like listing rows.
- A key `SetItems` does not hold gets Plex's marked 404. `/children` of anything but a show or a season gets a marked 400, and `/allLeaves` of it lists nothing. A season's `/allLeaves` lists nothing either, as Plex answers: read its `/children`.
- Beside several seasons, Plex lists an entry named `All episodes` under `Directory` and counts it in `size`. The fake does the same. A request with a window gets neither, nor does a page the cap cuts.
- The window, the page cap and the envelope work as for listings. The two routes take no other query term.

### History

- A filter is `viewedAt>=N`, its sign and N read as on a listing. `sort` takes one key, `viewedAt:asc` or `viewedAt:desc`, and rows that tie keep the order you set them in. The window, the page cap and the envelope work as for listings, and `totalSize` counts the filtered rows.
- A row carries `viewedAt` and `accountID`, plus `ratingKey` and `historyKey` when they are set. The fake does not join a play with the items you set, so a test that needs a play's title scripts its answer.
- One measured history read, whose answer is not stored here, carried no `ratingKey` on any of its 24,545 rows. Another server's plays each carried one. Test both where your code reads it.

### Each endpoint's shape

Each answer is written the way Plex writes that endpoint:

- Listing and file-search rows carry `Media` and `Part` but no `Stream`, no `Label`, and no `librarySectionID` or `librarySectionTitle`. They carry `Guid` only when the request asks for `includeGuids=1`.
- The item by key carries its whole `Media`, `Part` and `Stream` graph and its `Guid` and `Label` arrays.
- Neither carries the session fields, which are `User`, `Player`, `TranscodeSession`, `Session`, `sessionKey` and a part's `decision`. Neither carries the history fields `viewedAt` and `accountID`. So an item you set in both `SetItems` and `SetSessions` shows its transcode decision only on the sessions route.
- The sessions route quotes each `Media`, `Part`, `Stream` and `User` id, as Plex does there. Every other route writes `Media`, `Part` and `Stream` ids as numbers.
- Every number keeps its exact digits. An empty string, a nil pointer and an empty array are left out, and so are an item's `addedAt` and `updatedAt` at 0 or less. Any other numeric zero is written, so a season 0 survives.
- A stream's `selected`, `default`, `forced`, `hearingImpaired` and `visualImpaired` are sent only when true.
- A session's hardware transcode flags are sent as `true` or `false`, and left out when nil. A flag that decoded from no accepted form fails the test at the setter.
- A `Part.File` that is not UTF-8 fails the test at `SetItems` or `SetSessions`, and is stored empty. JSON writes such a byte as U+FFFD, so the path a file search matched would not be the path your code reads.

## Script an answer

`Answer`, `Queue` and `Hang` take a key, which is a method, one space, then a request target.

- The target is exact, query or none. `GET /library/sections` matches only a request with no query.
- A target whose query is exactly `*` is a route key. `GET /library/sections?*` matches that path with any query or none.
- An exact key wins over the route key. For each key, an `Answer` wins over a `Queue`. A script answers before the data does.

What each one does:

- `Answer(key, a)` answers every matching request with `a`. A second `Answer` on the same key replaces the first.
- `Queue(key, answers...)` appends answers that are each sent once, in order. Once the queue is empty, every later match gets a marked 500.
- `Hang(key)` holds every authenticated matching request until you call the release it returns, or until cleanup. A second `Hang` on a key whose hang is active returns a release of the same hang. A released request takes its answer from the scripts and data as they are at that moment.
- `Requests()` returns every request line, `METHOD RequestURI`, in arrival order. Queued answers go out in the order requests reach them after any hang, which can differ from that order.

An `Answer` is what the fake hands to net/http. Its `Header` is copied with each name canonicalised, so a recording's lower-case names work, and names that differ only in case merge in sorted order. Blank `X-Plex-Protocol` values are dropped, and `X-Plex-Protocol: 1.0` is set when none is left. `Unmarked: true` sends no `X-Plex-Protocol` at all, which is how an answer reads when a proxy or another site writes it in Plex's place. A Plex answer a proxy forwards keeps the marker.

net/http then frames it as it frames any handler's answer, so the rules of [http.ResponseWriter](https://pkg.go.dev/net/http#ResponseWriter) decide when `Date`, `Content-Length` and a sniffed `Content-Type` are added, and when no body is sent.

## Requests that fail your test

Some requests plexapi can send are not modelled by the fake. Such a request, sent with the fake's token, fails your test with an error that names what to script, and the code under test gets a marked 500, unless a script answers it:

- A route the fake serves only from scripts: `GET /library/all` with any query, `PUT /library/parts/<id>`, `GET /media/providers`, `GET /statistics/resources`, `GET /statistics/bandwidth`, `GET /activities`, `GET /updater/status`, `GET /:/prefs` and `GET /identity`.
- A query term the fake does not model, on any route it serves from data. The error names the first such term by its position, counted from 1, and never its text. Only listings, history, `/children` and `/allLeaves` model any term:
  - The window, on all of them, takes a row count.
  - A listing's `type` takes a type the section lists: 1 in a movie section, and 2, 3 or 4 in a show section. Its `sort` takes one `addedAt` or `updatedAt` key, its `file` a path that is valid UTF-8 and not empty, and its `includeGuids` only `1`. Its filters are `addedAt>=` and `updatedAt>=`.
  - History's `sort` takes one `viewedAt` key, and its filter is `viewedAt>=`.

  Any other parameter is unmodelled, such as Plex's `id=` filter on a listing or `includePreferences=1` on an item by key. So are a parameter or filter sent twice, a filter whose bound is not a decimal integer, a term that does not decode, and an empty term such as the one a trailing `&` leaves. A bare `?` carries no term.
- A listing with no `type` in a section the fake does not list, such as an artist or photo section. The error names the section's kind.
- On a read that takes a window, a window header the query does not override, when it is sent twice, whatever its values, or holds no row count. The error names the header.

A route the fake does not serve gets Plex's marked 404 when no script answers it, and your test goes on. A test that expects a 404 from one of the script-only routes, such as a server with no Plex Pass, scripts the 404 itself with the body Plex sends: `<html><head><title>Not Found</title></head><body><h1>404 Not Found</h1></body></html>`.

## Fixture conventions

No recorded Plex answer measures these behaviours. A test that relies on a different behaviour scripts it.

- The token check's 404-before-401 order on by-key paths other than `GET /library/metadata/<key>`.
- The query form of the window winning over the header form.
- Window headers read only on listing and history reads.
- Listing rows carrying `Guid` only under `includeGuids=1`, and never `Label`.
- An item with no `addedAt` passing an `addedAt>=` bound of 0 or less, and no other.
- A file search lower-casing both paths with Go's Unicode mapping (`strings.ToLower`). The recordings measure ASCII case only.
- The sessions route writing every field of the items you set except `viewedAt` and `accountID`, under the presence rules above, beyond the fields the one checked session answer shows.
- File-search rows carrying `lastViewedAt` and `viewCount`, as the recorded listing rows do.
- The `forced`, `hearingImpaired` and `visualImpaired` stream flags sent only when true.
- A home-video section listing as a movie section.
