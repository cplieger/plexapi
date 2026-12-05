# Walking a large listing

This page covers the calls that read a listing too large for one answer, for developers who page through a section or read what changed in it. `WalkSectionItems` and `WalkHistory` page by offset, and `UpdatedSince` reads the items changed since a time. Each returns an iterator that yields one row at a time, or one error that ends the walk.

`SectionItems` pages the same way behind a slice, and the rule below covers it too. `RecentlyAdded` is the one listing read that does not page, for a reason this page states.

## Did the walk read everything

One rule covers every walk: **a walk that ends with no error read every row at or past `page.Start` that its own answers advertised, and any error ends it incomplete.** So the check a caller already writes, the `err != nil` arm of the range loop, is the whole signal. Nothing has to be read after the loop, and no flag can be forgotten.

The rule is about the window the walk asked for: a walk resumed at or past the count its answers advertise ends complete with no row, there being no row at or past that offset to deliver.

`WalkHistory` carries two limits on that rule, and both come from the route rather than from the library. The history route takes no second sort key, measured, so a `viewedAt` second has no order on it, and a second split across two pages can hand one of its rows over twice and leave another unread while the rows still count up to `totalSize`. Such a walk ends with no error, so its nil end counts rows rather than identifying them. Where that matters, narrow `sinceUnix` so one answer covers the window, and reconcile the rows by `HistoryKey`.

The second limit is a measurement that does not exist yet. Every counted end of a history walk, `StopBelowTotal` included, is judged against the `totalSize` that route advertises under a `viewedAt>=N` filter, and whether that number counts the filtered window or the whole history is unmeasured. The filtered count is measured on the section route and on no answer of this one, and the capture is owed in `testdata/README.md`.

An unfiltered count would stop a filtered walk on a `StopBelowTotal` that never happened. Until the capture lands, a history walk whose end has to be trusted reads from `sinceUnix` 0, where the filter selects the whole history and the two numbers cannot differ.

Two answers that a page alone cannot tell apart end a walk with `*IncompleteReadError`, which `IsIncompleteRead` reports:

| `Stop` | The answer that ended the walk | What `Total` holds |
| --- | --- | --- |
| `StopNoTotal` | carried rows under no `totalSize`, so none of them can be placed in a listing: nothing says whether they are the whole of it | the highest count an earlier answer gave, 0 when none did |
| `StopBelowTotal` | listed no row while a `totalSize` the walk had seen, that answer's own or an earlier one's, advertised more rows than the walk had yielded. A walk starting at or past that count is not this stop: it ends complete with no row | that advertised number |
| `StopRowLimit` | advertised, or kept delivering, more rows than the row cap in force (`WithMaxListRows`) lets the read go on accumulating, with a further request still to go out | the count the answers advertised, 0 when none did; `Limit` holds the cap |
| `StopNoProgress` | repeated the rows the answer before it delivered, so the server is answering every offset with the same window and paging cannot reach the rest. That page's rows are yielded a second time before the stop, and `Read` counts them | as above |

`Read` is the rows the read got through before it stopped. A one-shot read (`SectionItemsPage`, `CountSectionItems`) reads no page, so it reports 0, and `SectionItems` discards the rows it counts there rather than handing back half a listing. Match the `Stop` field rather than the numbers:

```go
for item, err := range c.WalkSectionItems(ctx, key, plexapi.MetadataTypeMovie, page, nil) {
    if err != nil {
        if inc, ok := errors.AsType[*plexapi.IncompleteReadError](err); ok {
            // inc.Stop, inc.Read and inc.Total say what was read and why it stopped.
            return fmt.Errorf("section %s: %w", key, err)
        }
        return err
    }
    index(item)
}
// No error: every row the section's answers advertised was read.
```

These answers do **not** end a walk incomplete:

- A walk's **first** answer that lists no row under no `totalSize` is the answer a server genuinely holding nothing writes, so it ends the walk with no error and no row. A later answer of that shape does not: once an answer of the walk has counted rows, one that lists none and counts none contradicts it, and the walk ends incomplete.
- A zero-row page whose `totalSize` is 0 is the same case with the number spelled out, as long as no earlier answer of the same read counted more. A read is judged against the highest count its own answers gave, so an answer counting nothing after one that counted rows ends it on `StopBelowTotal` rather than completing it.
- A listing **no** answer of which carries a `totalSize` is read out page by page, and the end has to come from the server rather than from a count. A rowless answer is that end, and it ends the walk with no error. An answer **shorter** than the window asked for is the server capping the page, not the listing running out, so the walk reads on from the advanced offset: a server that caps every page is read out in full.
- Two shapes end such a listing incomplete instead: an answer repeating the rows of the answer before it, `StopNoProgress`, which is a server ignoring the start offset, and a listing that never ends, `StopRowLimit` at the row cap. An answer holding **more** rows than the window asked for ends the walk with a plain error: the server answered something other than the page asked for.
- An answer whose `totalSize` is **below** the rows it delivered, a negative one included, ends every walk with a plain error naming the wrong `totalSize`, and none of its rows is yielded. The server contradicted itself, which is a wire fault rather than an incomplete read, and both walks give that one answer the same verdict.

A page carrying no `MediaContainer` envelope at all, which an empty body, `null` and `{}` are, ends the walk with `*UnknownAnswerError` and code 200 instead: it holds no row list, so it is not a page listing no rows, and a wrong base URL or a non-Plex JSON origin answers that way.

`SectionItems` answers a slice rather than an iterator, and it reads the section out by pages, so the same rule covers it: a nil error means the read got every row its answers advertised, and an error means it stopped early and no row comes back with it. There is no page size to pass, because a caller sizing its own window walks the section with `WalkSectionItems` instead. The slice holds the rows the answers advertised, so a caller that wants a bounded footprint streams the walk.

`RecentlyAdded` reads its window in one capped answer and reports no completeness. Offset paging needs an order whose windows compose, and the only order measured on that route is the `addedAt:desc` sort the capture was taken with, at one offset. Nothing measures whether two of its offsets compose, and a sort field this route does not know answers 500, so sending an unmeasured one could break the call outright.

A short answer there therefore cannot be told from a whole one. Read the section out with `WalkSectionItems` and filter app-side where that matters. The missing measurement is owed, and `testdata/README.md` records it; when it exists this call becomes a walk like the others.

`SectionItemsPage` and `CountSectionItems` read one answer rather than a listing, and they report `*IncompleteReadError` with `StopNoTotal` for an answer that lists a row under no `totalSize`: rows that cannot be placed in a listing are not a page of a listing, and they are not a count of 0. Their `Read` is 0, because they hand the caller nothing.

`UpdatedSince` is the one walk that cannot read a listing whose answers carry no `totalSize`: the bound it stops an endless listing at is the first answer's count plus `size`, so an answer listing rows under no count ends it on `StopNoTotal` whatever came before. Read such a server's sections with `WalkSectionItems` or `SectionItems`.

## Pacing a walk

- A walk's `wait` is a function or `nil`. The walk calls it right before every request, after a page shorter than asked too, so you can pace the requests.
- An error from `wait` ends the walk like a failed request.

## Paging by offset

- `WalkSectionItems(key, type, page, wait)` returns an iterator over a section from `page.Start`, `page.Size` items per request, so no single answer holds the whole section. It ends having read out the rows at or past that offset, `totalSize` of them from offset 0. The first error ends the walk and is yielded once.
- If the listing keeps growing, the walk ends with an error once it has read `page.Size` items more than the first page's `totalSize`. The page that crosses that count is still read in full. The count is in items, not requests, so a server that sends pages shorter than `page.Size` is still read in full.
- An item added, removed or updated during a walk can be skipped or read twice. `updatedAt` is the sort's primary key, and Plex moves it on a scan, a file upgrade or a metadata edit, so a row updated between two requests re-sorts behind the window and shifts the rows after it one offset earlier. Reconcile the way a tie overflow is reconciled: read the section out again and resume from the largest `updatedAt` that read returned.
- A walk can tell that a server ignored the page size when a page holds more rows than asked. Every page after the first like that ends the walk with a plain error, because the rows it never sent cannot be stepped over. A first page like that ends the walk too, with an error when it ends short of its `totalSize`.
- A walk can tell that a server ignored the start offset too: a page from an offset past row 0 whose rows end past `totalSize` is not the window that offset asked for, whatever its size, and the walk then returns only an error, without that page's rows. An answer listing no row is exempt, that being how a listing which shrank below the offset answers. A server ignoring the offset while answering every page with the same rows is caught by the repeated page instead (`StopNoProgress`), whether or not its envelopes count rows.
- Every row of a page has to identify itself for that stop to work: by `ratingKey` on a section listing, and by `historyKey` or the view it names (`ratingKey`, `viewedAt` and `accountID` together) on the history route. A page holding a row that identifies nothing ends the walk with a plain error naming its offset, and none of that page's rows is yielded, because a page that cannot be named cannot be recognised when the server sends it again.
- Every page of a section listing is read in one order, `sort=updatedAt:asc,id:asc`, which is what makes an offset a window of anything. So `SectionItems`, `SectionItemsPage` and `WalkSectionItems` return a section in that order rather than in the server's default one.
- `WalkHistory` pages through watch history by offset too, and reports the same ends. [How plexapi works](how-it-works.md#sessions-history-and-server-calls) covers what it returns.
- The section listing route and the history route are not interchangeable: the section route takes `sort=updatedAt:asc,id:asc`, measured, so a tied second has one order on it, while `/status/sessions/history/all` answers 400 to any comma-bearing sort. The history walk therefore has no order inside a tied `viewedAt` second, which is why its nil end counts rows rather than identifying them, the limit ["Did the walk read everything"](#did-the-walk-read-everything) states.

## When a read is asked to hold too many rows

A read that pages a listing stops at `WithMaxListRows` rows (default `DefaultMaxListRows`), counting the rows it reads and the count its answers advertise for the rows at or past its own offset. A read resumed deep into a listing is judged by that window rather than by the listing it was cut from, so a window inside the cap is read out whatever the whole listing counts. `SectionItems`, `WalkSectionItems`, `WalkHistory` and `UpdatedSince` are those reads. `SectionItemsPage` and `RecentlyAdded` read one answer bounded by the caller's own window and `WithMaxListBodyBytes` instead.

The cap bounds what a read may go on accumulating, so an answer that delivered every row the listing advertised is never weighed against it. A listing that arrives whole in one answer is handed over complete however far its count sits above the cap, because there is nothing left for a further request to add.

The cap is where a read stops rather than a bound on the rows already in hand. An offset read still under the cap asks for the next window, so it hands over the cap plus that answer's rows and yields the answer that reached the cap. Where an advertised count alone passed the cap, such a read ends with `Read` below the cap, having yielded the rows that answer did carry.

`UpdatedSince` reaches the cap in two ways. An answer counting more rows than it delivered, with that count past the cap, ends the walk before any of its rows is yielded, so `Read` holds the rows yielded before that answer, 0 when it is the first. An answer that delivered every row it counted finishes the read instead, so it ends with no error whatever its count. A walk whose own yielded rows pass the cap ends as an offset read does, having handed those rows over, with `Read` above `Limit`.

Every one of those ends is `*IncompleteReadError` with `Stop` `StopRowLimit` and `Limit` the cap in force. So no server's `totalSize` decides how many answers one read asks for: a `totalSize` of five million rows stops the read instead of being read out. What one answer may hold is the read cap its own path carries, `WithMaxListBodyBytes` for the section listing reads and `WithMaxBodyBytes` for `WalkHistory`. The cap is also the backstop under which a listing that never ends cannot be paged for ever.

Raise it with `WithMaxListRows` for a library genuinely larger than the default, or walk the listing with `WalkSectionItems`, which holds one page at a time whatever the cap: the walk still stops at the cap, so a library above it needs the option either way.

## Changes since a time

- `UpdatedSince(key, type, sinceUnix, size, wait)` returns an iterator over a section's movies (`MetadataTypeMovie`) or episodes (`MetadataTypeEpisode`) whose `updatedAt` is at or after a time, oldest change first. Plex moves `updatedAt` on a file upgrade, a rescan and a metadata change. Every request brings up to `size` new items.
- Each request starts again at the first item of the newest `updatedAt` the walk has returned. It skips the items of that second it has already returned, by their rating key. So an item updated, added or removed during the walk never makes it skip another. An item updated during the walk comes again at its new place.
- Inside one second, each request also makes room for the items of that second already returned. A second shared by many items costs larger requests. Every listing read asks for each row's external `Guid` array, `UpdatedSince` and `RecentlyAdded` included, which costs no extra request, only the identifiers' bytes in each answer.
- What a row carrying that array holds is measured on the by-key answer, where an empty array says the item has no external identifier; whether the listing route honours the parameter is not measured, and the capture is owed in `testdata/README.md`. Until it lands, read a blank `Guid` array from a listing row as unmeasured rather than as an item without identifiers, and confirm it by key. A caller passing `SectionItemsPath` to `FetchMetadataList` itself, the escape hatch `README.md` documents, asks the plain listing and gets rows without that array.
- Code that stores the largest `updatedAt` it has read and resumes from it reads the items of that second again. The request sends `sort=updatedAt:asc,id:asc`, so a resumed walk reads a tied second in the same order, by rating key, as the walk before it.

## Items with no updatedAt never reach an incremental walk

Plex's `updatedAt>=N` filter excludes every row that carries no `updatedAt` at all, for any bound including 0. On the captured section, 4461 items answer unfiltered and 4455 answer `updatedAt>=0`: the six rows missing are exactly the six with no `updatedAt`.

So such an item can never reach a consumer through `UpdatedSince`, however far back the bound goes, and no error is raised for it anywhere, which is why it is written here. Only a full `WalkSectionItems` read of the section sees it. An index built from incremental polls alone stays blind to those items, so rebuild the section with `WalkSectionItems` on a schedule, or whenever the section's `CountSectionItems` disagrees with what the index holds.

## When one second holds too many items

A second shared by more items than the tie limit (`WithMaxTieRows`, default `DefaultMaxTieRows`) ends an `UpdatedSince` walk with `*TieOverflowError`. The walk reads such a second whole, because stepping into it by offset can skip a row that leaves the second mid-walk, so the limit is where it stops growing the request instead of asking for an ever larger page.

The error carries `Bound`, the `updatedAt` second it could not get past, `Rows`, the rows already read there, `Limit`, and `Cause`, which is set only when a read-cap refusal inside that second stopped the walk rather than the row limit. The rows yielded before that second stand. To get past it:

- Read the section out with `WalkSectionItems(key, type, Page{Size: n}, wait)` and reconcile. That costs one request per page over the whole section and returns every row, not only the changed ones, which is the same work as a first-time index build.
- Then resume incremental polling from the largest `updatedAt` that read returned.

Raising `WithMaxTieRows` is the other lever, for a library whose ordinary editing stamps more rows into one second than the default allows. It buys larger requests: the walk asks for the rows already read at the bound plus `size`, so the largest page it will ever ask for is the limit plus `size`.

## When UpdatedSince stops with an error

`UpdatedSince` ends with an error instead of leaving a gap. These answers end it:

- an item below the bound, or items out of order
- an item with no rating key, or one rating key twice
- more items than asked, or more rows than its `totalSize` counts
- a count the answer left undelivered above the row cap, or more rows yielded than the cap allows, both `StopRowLimit`
- rows under no `totalSize`, or no row below a `totalSize` that advertises some, both `*IncompleteReadError`
- no item the walk has not returned yet.

It also ends with an error once it has returned `size` items more than the first answer's `totalSize`. A `size` below 1 is an error before any request. A failed request or `wait` ends it as it ends `WalkSectionItems`. An answer larger than the read cap is `*ResponseTooLargeError`, except when the walk had already read rows at the bound: a request grown inside a tie outgrew the cap because of that second, so it reports `*TieOverflowError` carrying that refusal as `Cause`, which `errors.As` still matches as `*ResponseTooLargeError`.

## A complete walk is evidence, not proof

A walk that ends with no error read what the server listed. That is not proof that an item is absent, and the library never reports it as one:

- No listing answer carries the server's identity. A base URL pointing at another Plex server walks that server's section, completely and with no error.
- A section whose storage is unmounted lists zero rows with a 200, and an envelope listing no row while counting none is a complete walk of nothing.
- Nothing in an answer distinguishes an item deleted from an item the server cannot see right now.

So absence stays the caller's conclusion, from a complete walk plus a pinned server. Pin it with `Identity`'s `machineIdentifier` before acting on what a walk did not list, and read a section that walks empty, or far shorter than before, as a fault to investigate rather than as items that went away.
