# Walking a large list

This page says what a paged read proves and when it stops, for developers who read a whole section or the watch history. `WalkSectionItems` and `WalkHistory` yield one row at a time, or one error that ends the walk. `SectionItems` reads a section the same way and returns no item beside an error.

```go
for item, err := range client.WalkSectionItems(ctx, key, plexapi.MetadataTypeMovie, plexapi.Page{Size: 500}) {
	if err != nil {
		if stop, ok := errors.AsType[*plexapi.IncompleteReadError](err); ok && stop.Stop == plexapi.StopRowLimit {
			return fmt.Errorf("section %s is larger than MaxListRows: %w", key, err)
		}
		return err
	}
	index(item)
}
// No error: every item the answers counted was read.
```

## What an end without an error means

**A section** was read whole: every item the answers counted from `page.Start` on was yielded, each once. That holds while the section does not change. An item that is deleted while another is added can make the walk miss a third one without an error. Read the section again to be sure.

**The history** had no row at all. Nothing recorded shows what Plex counts there under a filter, and no field is known to name a row. So a walk that yielded rows always ends on an error, at best `StopEndUnconfirmed`: Plex sent no more rows, which is how a finished list looks, and a server that stopped too. Rows of the same second have no order, so one of them can come twice or be skipped. Take the rows by their `HistoryKey` where that matters.

No walk proves that an item is gone. An answer does not say which server wrote it, and a section whose disk is not mounted lists nothing with a 200. Compare `Identity` with the server you know, and read a section that is suddenly empty or much shorter as a fault to look into.

## The stops

An `*IncompleteReadError` comes after the rows that were read. `Stop` says why, `Read` how many came and `Total` the highest count an answer gave, 0 for the history.

| `Stop` | What happened |
| --- | --- |
| `StopNoTotal` | An answer had rows but no `totalSize`, after one that counted more |
| `StopBelowTotal` | An answer had no row before the count was reached |
| `StopRowLimit` | The list has, or is counted to have, more rows than `MaxListRows` |
| `StopNoProgress` | A page had the rows of the page before it, so the server ignores the offset. They are yielded twice |
| `StopUnidentified` | A row came twice, so another one was skipped: the section changed meanwhile |
| `StopWindowUnconfirmed` | The walk began above 0 and the first answer did not name that offset, so the rows can be others |
| `StopEndUnconfirmed` | An answer had no row and no count says that the list ends there |

`StopNoTotal`, `StopBelowTotal`, `StopNoProgress` and `StopUnidentified` need a count or a name for each row, so the history never ends on them. A history server stuck on one page ends on `StopRowLimit`.

These are a `*rest.AnswerError`, because the answer contradicts itself or the request:

- a count below the rows sent, or a row without a rating key, in a section
- more rows than asked for, unless they are the whole list
- rows from another offset, which end past the count
- a count that grows as fast as the list is read

The rows of such a page are not yielded where the page itself shows the fault.

A page shorter than asked for is no fault. Plex may cap its pages, so the walk goes on from the rows it has.

## How many rows

`MaxListRows` of a `Client` is how many rows one walk may gather, 200,000 unless you change it before the first call. It counts from `page.Start` on. The answer that passes it is still yielded, and a list that arrives whole in one answer is never stopped. For the history, whose count is not trusted, it is what ends a server that never stops.

A row is 2.7 KB on average, so a page of 500 is well below the 40 MiB one answer may have. 200,000 items take about 210 MB in memory with `SectionItems`; a walk holds one page.

## What is asked

- A section is read in Plex's own order. No sort is sent, because nothing shows which one holds for every kind of section, and Plex answers 500 to one it does not know.
- Each item is asked for with its `Guid` list. No recorded answer shows that Plex sends it in a section list, so read an item by its key before you take an empty list for no GUID.
- The history is asked for with one sort key. Plex answers 400 to two.
- A filter such as `viewedAt>=1700000000` is sent as it is written here. Plex ignores one whose comparator is escaped or doubled and answers the whole list.

`testdata/README.md` lists what was recorded, from which Plex version, and what is still open.
