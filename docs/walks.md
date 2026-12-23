# Walking a large listing

This page covers the calls that read a listing too large for one answer, for developers who page through a section or read what changed in it. `WalkSectionItems` and `WalkHistory` page by offset, and `UpdatedSince` reads the items changed since a time. Each returns an iterator that yields one row at a time, or one error that ends the walk.

`SectionItems` pages the same way behind a slice, and the rule below covers it too. `RecentlyAdded` and `History` are the two listing reads that do not page, for reasons this page states.

## Did the walk read everything

One rule covers every walk whose route's count this library weighs: **a walk that ends with no error handed over every row its own answers advertised at or past `page.Start`, each exactly once**. That holds as far as the listing's rows did not change under the read. So the check a caller already writes, the `err != nil` arm of the range loop, is the whole signal. Nothing has to be read after the loop, and no flag can be forgotten.

`WalkHistory` is the one walk outside that rule, because nothing measures what its route's `totalSize` counts under a filter: rows that count includes may be the ones the filter excluded. From offset 0 it ends with no error only where its first answer listed no row under a `totalSize` of its own counting zero rows or more, a history window counted and holding nothing. Every other end of it is an error. The `err != nil` arm is still the whole signal there, and it is a weaker one.

A walk resumed at a nonzero `page.Start` carries one more condition, and only the server can meet it: its first answer has to name that offset. A listing answer carries an `offset` beside its `size` and `totalSize`. The echo of a nonzero start is measured for the header form of that request, and for the query form this library sends only at start 0 (`testdata/README.md`). A first answer naming another offset, or naming none, therefore leaves the window unagreed: the walk hands over every row it was given and ends on `StopWindowUnconfirmed`.

No answer is refused on that field, in either direction. An offset that disagrees is not a wire fault; it is a window the walk cannot place, and absence is not agreement either. A walk resumed at a nonzero start against this Plex ends normally, the offset it answers with matching the one asked for. The stop exists for a server or intermediary that answers a window other than the one asked for. The capture that would settle the echo for the form this library sends is owed in `testdata/README.md`.

A walk from offset 0 on a route whose rows name themselves is covered by identity instead. A server answering every window with the listing's head hands back rows the walk has already seen, which ends it on `StopNoProgress` or `StopUnidentified`. A resumed walk's first answer is all new rows, so nothing there contradicts such a server, which is why that walk needs the offset named.

The rule is about the window the walk asked for. A walk resumed at or past the count its answers advertise ends with no row, and with the stop above unless that answer named its offset.

The rule identifies rows rather than only counting them, on every walk of a route whose rows name themselves. The section listing is one: a row carries a `ratingKey`, and a `ratingKey` names one library item.

A section page is read in the server's default order, these reads sending no sort at all, and that order is not measured. So a listing that changes between two requests can hand one row over twice and leave another unread while the offsets still reach `totalSize`. A walk weighs what it handed over by row identity, under a `totalSize` and under none alike, so that read ends on `StopUnidentified` instead of reporting complete.

What the identity cannot see is a row deleted and another added mid-read. The walk then hands over as many distinct rows as its answers advertised and ends with no error, having never seen the deleted one. A reshuffle alone cannot do that, because a row that moves out of an unread window moves another into one already read, and that row comes over twice. [Paging by offset](#paging-by-offset) covers how to reconcile both.

`WalkHistory` carries two limits on that rule, and both come from the route rather than from the library. The history route takes no second sort key, measured, so a `viewedAt` second has no order on it. A second split across two pages can hand one of its rows over twice and leave another unread.

That walk cannot see it happen either, because it reads no row identity at all. No capture has settled which field names a history row. Whether its rows carry a `historyKey` is unmeasured, and the captured server's history rows carry no `ratingKey` at all. The view a row names, `ratingKey`, `viewedAt` and `accountID` together, is shared by two plays of one item by one account inside one second.

So the walk builds no identity there and no end of that route is read from one. Both captures are owed in `testdata/README.md`.

The second limit is the route's count. What the `totalSize` of a `viewedAt>=N` answer counts, the filtered window or the whole history, is unmeasured, and an unfiltered count would end every filtered walk on a `StopBelowTotal` that never happened. So that route reports no counted end until the capture lands, rather than reading a stop out of a number nobody measured. No answer of it is refused on that count either: a server counting the window it answered would otherwise have every page after its first read as a wire fault.

A history walk therefore ends on one of three stops. An answer listing no row stops it on `StopEndUnconfirmed`, where earlier answers of the same walk delivered rows or where its own envelope carried no `totalSize` at all, or one below zero. The row cap stops it on `StopRowLimit`. A walk resumed at a nonzero `page.Start` whose first answer does not name it reports `StopWindowUnconfirmed` wherever it would otherwise end complete or unconfirmed, the row cap still reporting `StopRowLimit`. Those three sit beside the plain wire faults that route refuses.

A server stuck at one window ends that walk at the row cap rather than on a repeated page, this route carrying no identity a repeat could be recognised by.

A first answer listing no row under a `totalSize` of its own counting zero rows or more ends it with no error. That holds where the walk started at offset 0, or where that answer named the offset it was resumed at. Nothing was promised there.

A first answer whose count is above zero beside no row ends it with no error too, the number being unmeasured under the filter and so placing no row of the window that answer covered. The filter can exclude rows that count includes, so five counted beside no row is an ordinary answer rather than a contradiction. The section route's count is measured against the walk's own filter (`testdata/README.md`), so it weighs that count instead and the same bytes end a section walk on `StopBelowTotal`.

That walk asked for more rows because earlier answers delivered some, and on a route whose count cannot be weighed a finished listing and a server that stopped answer that request alike. So the end is reported rather than claimed. Where a stronger end is needed, narrow `sinceUnix` so one answer covers the window, and reconcile the rows by `HistoryKey`.

Seven stops end a walk with `*IncompleteReadError`, which `IsIncompleteRead` reports, and `Stop` names which:

| `Stop` | The answer that ended the walk | What `Total` holds |
| --- | --- | --- |
| `StopNoTotal` | carried rows under no `totalSize` while the offsets had not reached a count the walk weighed, so none of those rows can be placed in a listing: nothing says whether they are the whole of it | the highest count an earlier answer gave, 0 when none did |
| `StopBelowTotal` | listed no row while a `totalSize` the walk had weighed, that answer's own or an earlier one's, advertised more rows than the walk had yielded. A walk starting at or past that count is not this stop: it ends with no row, and complete where its first answer named that offset | that advertised number |
| `StopRowLimit` | advertised, or kept delivering, more rows than the row cap in force (`WithMaxListRows`) lets the read go on accumulating, with a further request still to go out | the count the answers advertised, 0 when none did; `Limit` holds the cap |
| `StopNoProgress` | repeated the rows the answer before it delivered, so the server is answering every offset with the same window and paging cannot reach the rest. That page's rows are yielded a second time before the stop, and `Read` counts them. Only a route whose rows name themselves reports it: where two rows can share an identity, a page comparing equal is evidence of no repeat, and a server stuck at one window ends that walk at the row cap | as above |
| `StopUnidentified` | handed a row over twice on a route whose rows name themselves: either its offsets reached the count the answers advertised with fewer rows than that the walk could tell apart, or an identity it had already handed over arrived again where no answer counted rows. Every row is yielded before the stop | the advertised number, 0 where no answer carried one; `Read` holds the rows handed over |
| `StopWindowUnconfirmed` | was the first answer of a walk resumed at a nonzero `page.Start` and named another `offset`, or none, so no row of that walk can be placed in the window it asked for. Every row it was given is yielded first, and the doubt is the read's: wherever that walk would otherwise end complete or on `StopEndUnconfirmed`, first answer or later, this is the stop instead. A walk that stops for a named reason of its own, the row cap and the four stops above among them, reports that reason | as above |
| `StopEndUnconfirmed` | listed no row where no count this read weighed had placed the rows before it, after an earlier answer of the same walk had delivered rows: the walk asked for more and the server handed over none, which a finished listing and a server that stopped do alike. A read reaches it on `WalkHistory`, whose route's count is not weighed, and on a section listing read no answer of which carried a count, in both cases from offset 0 or an offset its first answer named. A first answer listing no row reaches it too, where its envelope carried no `totalSize` at all, or, on a route whose count is not weighed, one below zero, a count that places a row being what would have measured the emptiness | 0, no count having been weighed |

A walk that weighs no count reports `Total` 0 however many rows its answers advertised, and `WalkHistory` is that walk: the stop says what ended it, not what a number nobody measured claimed.

`Read` is the rows the read got through before it stopped. A one-shot read (`SectionItemsPage`, `CountSectionItems`) reads no page, so it reports 0, and `SectionItems` discards the rows it counts there rather than handing back half a listing. Match the `Stop` field rather than the numbers:

```go
for item, err := range c.WalkSectionItems(ctx, key, plexapi.MetadataTypeMovie, page) {
    if err != nil {
        if inc, ok := errors.AsType[*plexapi.IncompleteReadError](err); ok && inc.Stop == plexapi.StopRowLimit {
            return fmt.Errorf("section %s passed the row cap of %d: %w", key, inc.Limit, err)
        }
        return err
    }
    index(item)
}
// No error: every row the section's answers advertised was read.
```

These answers do **not** end a walk incomplete:

- A walk's **first** answer that lists no row **under a `totalSize` of 0 of its own**, from offset 0 or an offset that answer named, read a listing holding nothing. The walk ends with no error and no row. That field is what says the server counted the window it answered, and a count of 0 beside no row is a server counting nothing. An envelope carrying no `totalSize` at all ends no walk that way, and the paragraph below holds it. A count below zero is the wire fault the last bullet states, and the unconfirmed end on `WalkHistory`.
- That same first answer ends the walk with no error under any count of 0 or more on `WalkHistory`, from offset 0 or an offset it named. That route's filter can exclude rows its `totalSize` counts: five counted beside no row is five items none matching it. The section route's count is measured against the walk's own filter, so a rowless answer there is judged against the highest count the read weighed, its own included. A first answer counting above zero ends a section walk on `StopBelowTotal`, as does a later answer counting nothing after one that counted rows.
- An answer **shorter** than the window asked for is the server capping the page, not the listing running out. The walk reads on from the advanced offset, under a `totalSize` and under none alike. A server that caps every page is read on from until one of its answers lists no row.
- An answer carrying no `totalSize` whose rows **reach** a count an earlier answer of the same read weighed is that count's end. Every row the read was told to expect came over, so the walk ends with no error, from offset 0 or an offset its first answer named. It still weighs the rows it handed over by identity.
- An answer whose `totalSize` is **below** the rows it delivered, a negative one included, ends a section listing read with a plain error naming the wrong `totalSize`, and none of its rows is yielded. The server contradicted itself, which is a wire fault rather than an incomplete read. `WalkHistory` refuses nothing on that count, its route's count not being weighed, so it hands those rows over and reads on.

A listing **no** answer of which carries a `totalSize` is a different case: five shapes end such a read incomplete.

- The end itself: an answer listing no row, which no count of the read places, its first answer included, from offset 0 or an offset its first answer named. The walk hands over every row it was given, none at all where that first answer listed none, and ends on `StopEndUnconfirmed`, nothing saying whether the listing ran out or the server stopped.
- The end of a read resumed at a nonzero `page.Start` whose first answer did not name that offset, `StopWindowUnconfirmed` instead. The rows it may have skipped are the doubt its caller acts on, so the window outranks the unconfirmed end, first answer or later. The three stops below are a read stopping for a named reason of its own, and each reports that reason.
- An answer repeating the rows of the answer before it on a route whose rows name themselves, `StopNoProgress`, which is a server ignoring the start offset.
- A row handed over twice on a route whose rows name themselves, `StopUnidentified`, which is a listing that changed under the read.
- A listing that never ends, `StopRowLimit` at the row cap.

On such a listing, an answer holding **more** rows than the window asked for ends the walk with a plain error instead: the server answered something other than the page asked for.

A page carrying no `MediaContainer` envelope at all, which an empty body, `null` and `{}` are, ends the walk with `*UnknownAnswerError` and code 200 instead. It holds no row list, so it is not a page listing no rows. A wrong base URL or a non-Plex JSON origin answers that way.

`SectionItems` answers a slice rather than an iterator, and it reads the section out by pages, so the same rule covers it. A nil error means the read got every row its answers advertised. An error means it stopped early, and no row comes back with it. There is no page size to pass, because a caller sizing its own window walks the section with `WalkSectionItems` instead. The slice holds the rows the answers advertised, so a caller that wants a bounded footprint streams the walk.

`RecentlyAdded` reads its window in one capped answer and reports no completeness. Offset paging needs an order whose windows compose, and the only order measured on that route is the `addedAt:desc` sort the capture was taken with, at one offset. Nothing measures whether two of its offsets compose, and a sort field this route does not know answers 500, so sending an unmeasured one could break the call outright.

A short answer there therefore cannot be told from a whole one. Read the section out with `WalkSectionItems` and filter app-side where that matters.

`History` is the same shape for the same kind of reason. It answers one window of watch history under the general cap and reports no completeness. Page it with `WalkHistory` where a short answer has to be told from a whole one. The missing measurement is owed, and `testdata/README.md` records it; when it exists this call becomes a walk like the others.

`SectionItemsPage` and `CountSectionItems` read one answer rather than a listing. Both report `*IncompleteReadError` with `StopNoTotal` for an answer that lists a row under no `totalSize`. Rows that cannot be placed in a listing are not a page of a listing, and they are not a count of 0.

`SectionItemsPage` reports that stop for a rowless answer carrying no count too, the count being half of what it hands back; what `CountSectionItems` answers there is two paragraphs down. Their `Read` is 0, because they hand the caller nothing.

Both refuse an envelope whose `totalSize` counts fewer rows than it listed, every negative count included, with the same plain error the walks give it. Numbers that contradict each other place no row and count nothing. `SectionItemsPage` refuses an answer holding more rows than its `Page.Size` asked for too, and one whose rows run from a nonzero `Page.Start` past its own count, as the walks refuse both on the same route.

A count is the whole of what `CountSectionItems` reads, so an envelope carrying no `totalSize` at all counts nothing there and the call answers `*UnknownAnswerError` with code 200 rather than the number 0. A zero would say the section holds no item, and `{"MediaContainer":{"size":0}}` is what an intermediary that strips the field writes for a section holding thousands.

`UpdatedSince` cannot read a listing whose answers carry no `totalSize`. The bound it stops an endless listing at is a count plus `size`, so an answer under no count ends it with a plain error, a later answer listing no row included. Only its first answer listing no row under none ends it on `StopEndUnconfirmed` instead, as the paged reads end there: nothing measured that listing's emptiness either. So it reports two stops, that one and `StopRowLimit` at the row cap, and every other end short of the listing is a plain error.

No read here turns such a server's sections into a complete listing. `WalkSectionItems`, `SectionItems` and `WalkHistory` page one out and end on `StopEndUnconfirmed`, and `UpdatedSince` reports that stop for a first answer listing no row under no count. A paged read resumed at an offset its first answer did not name reports `StopWindowUnconfirmed` there instead. Each hands over every row it was given while reporting that no count of its own placed it.

## Pacing a walk

- To pace a walk, read it under the context `plexapi.Paced(ctx, wait)` returns. The server client calls `wait` before each attempt of the walk's requests whose context carries it, a retry included, after a page shorter than asked too.
- `wait` returns nothing, and it must return once the request's context ends.
- To stop a walk from `wait`, cancel the walk's context and return. The request then ends with the context's error, and the walk ends with it like a failed request.
- [Pacing requests](how-it-works.md#pacing-requests) covers `Paced` for every call.

## Paging by offset

- `WalkSectionItems(key, type, page)` returns an iterator over a section from `page.Start`, `page.Size` items per request, so no single answer holds the whole section. It ends having read out the rows at or past that offset, `totalSize` of them from offset 0. The first error ends the walk and is yielded once.
- If the listing keeps growing, the walk ends with an error. Its bound is the rows its first counted answer advertised at or past `page.Start`, plus `page.Size`, so a read resumed at offset 500 of a 1000-row listing ends after 500 rows and one page more. The page that crosses the bound is still read in full. The bound counts items, not requests, so a server sending pages shorter than `page.Size` is read in full too.
- An item added, removed or updated during a walk can be skipped or read twice. These reads send no sort, so the order is the server's default and unmeasured: a listing that changes between two requests can shift a row across the window either way. A row handed over twice ends the walk on `StopUnidentified`, whether or not its answers counted rows; a row deleted while another arrives leaves a complete end that missed one. Reconcile by reading the section out again, or by resuming an incremental poll from the largest `updatedAt` it returned.
- A walk can tell that a server ignored the page size when a page holds more rows than asked. Every page after the first like that ends the walk with a plain error, because the rows it never sent cannot be stepped over. A first page like that ends the walk too, with an error when it ends short of its `totalSize`.
- A walk can tell that a server ignored the start offset too. A page from an offset past row 0 whose rows end past `totalSize` is not the window that offset asked for, whatever its size. The walk then returns only an error, without that page's rows. `SectionItemsPage` refuses such an answer the same way. An answer listing no row is exempt, that being how a listing which shrank below the offset answers.
- A server ignoring the offset while answering every page with the same rows is caught by the repeated page instead (`StopNoProgress`), whether or not its envelopes count rows.
- A listing answer's envelope carries the `offset` it was answered from beside its `size` and `totalSize`, and no answer is refused on that field. A walk resumed at a nonzero `page.Start` whose first answer names another offset, or none, hands its rows over and ends on `StopWindowUnconfirmed` wherever it would otherwise end complete or on `StopEndUnconfirmed`. The echo is measured for the header form at a nonzero start and for the query form this library sends only at start 0 (`testdata/README.md`).
- `SectionItemsPage` hands one window to the caller that asked for it whatever offset it names.
- A row identifies itself by `ratingKey` on a section listing, and a history row carries no identity the walk reads at all. A section listing row carrying no `ratingKey` names no library item, so the walk ends with a plain error naming its offset and yields none of that page's rows.
- Every history row is handed over with no identity, no capture having settled which field names one there. So no end of that route is read from an identity.
- The repeated-page stop is reported on no history answer, and the read goes on to an answer that lists no row. A first answer of that shape under a `totalSize` of 0 or more ends the walk with no error, from offset 0 or an offset it named. Any other answer listing no row ends it on `StopWindowUnconfirmed` where the walk was resumed at an offset its first answer did not name, and on `StopEndUnconfirmed` otherwise. A server stuck at one window ends that walk at the row cap.
- A `historyKey` longer than the 512 bytes `HistoryEntry.HistoryKey` carries is dropped rather than cut, that bound being on what the field hands you.
- `SectionItems`, `SectionItemsPage` and `WalkSectionItems` return a section in the server's default order. Sending a sort would fix that order, which is what makes an offset a window of anything. The only sort measured on this route was measured on a video section. A sort field the route does not know answers 500, and these reads cover every section kind. So no sort goes out until the missing captures land, and `testdata/README.md` records them as owed.
- `WalkHistory` pages through watch history by offset too, with the ends of a route whose count is not weighed, as the bullet above states. [How plexapi works](how-it-works.md#sessions-history-and-server-calls) covers what it returns.
- The section listing route and the history route are not interchangeable, so the two walks send different queries. `/status/sessions/history/all` answers 400 to any comma-bearing sort, measured, so the history walk sends `sort=viewedAt:asc` alone and has no order inside a tied `viewedAt` second. A section page sends no sort at all.
- The two ends differ there: a section read whose rows' identities do not add up ends on `StopUnidentified`, or on `StopNoProgress` for a whole page repeated. A history read has neither a measured identity nor a measured count, so it reads on to an answer that lists no row and reports that end as unconfirmed. Only a first answer listing no row under a count of 0 or more, at offset 0 or an offset it named, ends it with no error.

## When a read is asked to hold too many rows

A read that pages a listing stops at `WithMaxListRows` rows (default `DefaultMaxListRows`), counting the rows it reads and the count its answers advertise for the rows at or past its own offset. A read resumed deep into a listing is judged by that window rather than by the listing it was cut from, so a window inside the cap is read out whatever the whole listing counts.

Every paged listing read is held to it, with no exception: `SectionItems`, `WalkSectionItems`, `WalkHistory` and `UpdatedSince`. `SectionItemsPage` and `RecentlyAdded` read one answer bounded by the caller's own window and `WithMaxListBodyBytes` instead.

The cap bounds what a read may go on accumulating, so an answer that delivered every row the listing advertised is never weighed against it. A listing that arrives whole in one answer is handed over complete however far its count sits above the cap, because there is nothing left for a further request to add.

The cap is where a read stops rather than a bound on the rows already in hand. An offset read still under the cap asks for the next window, so it hands over the cap plus that answer's rows and yields the answer that reached the cap. Where an advertised count alone passed the cap, such a read ends with `Read` below the cap, having yielded the rows that answer did carry.

Every one of those ends is `*IncompleteReadError` with `Stop` `StopRowLimit` and `Limit` the cap in force, `UpdatedSince`'s included. So no server's `totalSize` decides how many answers one read asks for: a `totalSize` of five million rows stops the read instead of being read out. What one answer may hold is the read cap its own path carries, `WithMaxListBodyBytes` for the section listing reads and `WithMaxBodyBytes` for `WalkHistory`. The cap is also the backstop under which a listing that never ends cannot be paged for ever.

Raise it with `WithMaxListRows` for a library genuinely larger than the default, or walk the listing with `WalkSectionItems`, which holds one page at a time whatever the cap. The walk still stops at the cap, so a library above it needs the option either way.

The cap counts rows rather than requests, which matters when a server answers very few rows per page. A read that weighs no count, whose answers carry one row each, is asked for the cap plus one times: 200,001 requests at the default before `StopRowLimit` ends it. A read that weighs one stops sooner, the count being weighed against the cap on the answer carrying it. A caller sizing a request budget takes its worst case from the cap it sets, not from the listing's size.

## Changes since a time

- `UpdatedSince(key, type, sinceUnix, size)` returns an iterator over a section's movies (`MetadataTypeMovie`) or episodes (`MetadataTypeEpisode`) whose `updatedAt` is at or after a time, oldest change first. Plex moves `updatedAt` on a file upgrade, a rescan and a metadata change. Every request brings up to `size` new items.
- Each request starts again at the first item of the newest `updatedAt` the walk has returned. It skips the items of that second it has already returned, by their rating key. So an item updated, added or removed during the walk never makes it skip another. An item updated during the walk comes again at its new place.
- Inside one second, each request also makes room for the items of that second already returned. A second shared by many items costs larger requests. Every section listing read asks for each row's external `Guid` array, `UpdatedSince` included, which costs no extra request, only the identifiers' bytes in each answer.
- What a row carrying that array holds is measured on the by-key answer, where an empty array says the item has no external identifier. Whether the listing route honours the parameter is not measured, and the capture is owed in `testdata/README.md`. Until it lands, read a blank `Guid` array from a listing row as unmeasured rather than as an item without identifiers, and confirm it by key. A caller passing `SectionItemsPath` to `FetchMetadataList` itself, the escape hatch `README.md` documents, asks the plain listing and gets rows without that array.
- Code that stores the largest `updatedAt` it has read and resumes from it reads the items of that second again. The request sends `sort=updatedAt:asc`, one key, so a second shared by several items has no order of its own. The walk skips the rows of that second it has already returned by rating key rather than relying on one.

## Items with no updatedAt never reach an incremental walk

Plex's `updatedAt>=N` filter excludes every row that carries no `updatedAt` at all, for any bound including 0. On the captured section, 4461 items answer unfiltered and 4455 answer `updatedAt>=0`: the six rows missing are exactly the six with no `updatedAt`.

So such an item can never reach a consumer through `UpdatedSince`, however far back the bound goes, and no error is raised for it anywhere, which is why it is written here. Only a full `WalkSectionItems` read of the section sees it. An index built from incremental polls alone stays blind to those items, so rebuild the section with `WalkSectionItems` on a schedule, or whenever the section's `CountSectionItems` disagrees with what the index holds.

## When UpdatedSince stops with an error

`UpdatedSince` ends with an error instead of leaving a gap. These answers end it:

- an item below the bound, or items out of order
- an item with no rating key, or one rating key twice
- more items than asked, or more rows than its `totalSize` counts
- any answer under no `totalSize` at all, unless it is the first answer and lists no row, which ends the read on `StopEndUnconfirmed` instead
- no item while its `totalSize` counts some
- no item the walk has not returned yet.

It also ends with an error once it has returned `size` items more than the first answer's `totalSize`. A `size` below 1 is an error before any request. A failed request ends it as it ends `WalkSectionItems`, and an answer larger than the read cap is `*ResponseTooLargeError`. Two ends of this walk are `*IncompleteReadError`: `StopRowLimit` at the row cap, and `StopEndUnconfirmed` for a first answer listing no row under no `totalSize`. Every other end short of the listing is one of the plain errors above.

One `updatedAt` second can wedge the bound, and a smaller `size` cannot free it once that second's own rows outgrow the read cap. Each request asks for the rows of that second already read plus `size`. A second holding more rows than `WithMaxListBodyBytes` can carry, about 15,500 at the 2.7 KB a row measures, fails every attempt with `*ResponseTooLargeError` whatever `size` is. The bound never moves past it.

The walk wraps that error with what it means: the rows already read at the bound are the floor of every further request's window. So ask for a smaller `size` wherever `size` is the larger term, and raise `WithMaxListBodyBytes` where that floor outgrows the cap on its own. Reading the section out with `WalkSectionItems` has no such window, paging by offset instead.

## A complete walk is evidence, not proof

A walk that ends with no error read what the server listed. That is not proof that an item is absent, and the library never reports it as one:

- No listing answer carries the server's identity. A base URL pointing at another Plex server walks that server's section, completely and with no error.
- A section whose storage is unmounted lists zero rows with a 200, and an envelope listing no row while counting zero is a complete walk of nothing from offset 0. One carrying no count at all ends that walk on `StopEndUnconfirmed` instead.
- Nothing in an answer distinguishes an item deleted from an item the server cannot see right now.

So absence stays the caller's conclusion, from a complete walk plus a pinned server. Pin it with `Identity`'s `machineIdentifier` before acting on what a walk did not list. Read a section that walks empty, or far shorter than before, as a fault to investigate rather than as items that went away.
