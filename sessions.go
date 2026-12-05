package plexapi

import (
	"context"
	"fmt"
	"iter"
)

// Sessions returns the currently playing sessions (GET /status/sessions).
// Session items populate User, Player, Session, TranscodeSession, and the
// Media graph; a direct-play session has no TranscodeSession.
func (c *Client) Sessions(ctx context.Context) ([]Item, error) {
	return c.FetchMetadata[Item](ctx, SessionsPath())
}

// History returns watch-history entries viewed at or after sinceUnix, newest
// first, filtered server-side (see HistoryPath for the literal-operator wire
// contract). It reads one capped answer and reports no completeness: read
// history with [Client.WalkHistory] where a short answer must be told apart.
func (c *Client) History(ctx context.Context, sinceUnix int64) ([]Item, error) {
	return c.FetchMetadata[Item](ctx, HistoryPath(sinceUnix))
}

// WalkHistory pages through watch history viewed at or after sinceUnix,
// oldest first (see HistoryPagePath), from page.Start, page.Size rows per
// request, under the general read cap. It fails and calls a non-nil wait as
// WalkSectionItems does. Two limits are this route's, not this package's
// (docs/walks.md): it reports no counted end until a capture measures what
// its totalSize counts under the filter, so a rowless answer, StopNoProgress
// and StopRowLimit are its ends, and it takes no second sort key, so a tied
// viewedAt second can hand a row over twice without the walk telling.
func (c *Client) WalkHistory(ctx context.Context, sinceUnix int64, page Page, wait func(context.Context) error) iter.Seq2[HistoryEntry, error] {
	return walkPages(ctx, listWalk[HistoryEntry]{
		page:   page,
		rowCap: c.maxListRows,
		wait:   wait,
		fetch: func(ctx context.Context, p Page) (listedPage[HistoryEntry], error) {
			var resp MC[struct {
				TotalSize *int64       `json:"totalSize"`
				Offset    *int64       `json:"offset"`
				Metadata  []historyRow `json:"Metadata"`
			}]
			path := historyPagePath(sinceUnix, p) // walkPages validated the page
			if err := fetchPath(ctx, c, path, &resp); err != nil {
				return listedPage[HistoryEntry]{}, err
			}
			rows := resp.MediaContainer.Metadata
			entries := make([]listedRow[HistoryEntry], len(rows))
			for i, r := range rows {
				entries[i] = listedRow[HistoryEntry]{row: r.entry(), id: historyRowID(r)}
			}
			return listedPage[HistoryEntry]{
				route: requestRoute(path.path),
				env:   envelope{total: resp.MediaContainer.TotalSize, offset: resp.MediaContainer.Offset},
				rows:  entries,
			}, nil
		},
	})
}

// maxHistoryKeyBytes bounds HistoryEntry.HistoryKey. A longer key is
// dropped rather than cut, because a cut key could collide with another.
const maxHistoryKeyBytes = 512

// historyRowID identifies one history row of the wire answer, so a page
// repeating the page before it is recognised. It reads historyKey as
// received and falls back to the view a row names, whether its rows hold a
// historyKey being unmeasured (testdata/README.md). Those three fields do not
// name a row uniquely, two plays of one item by one account inside one
// viewedAt second sharing them, so a page holding one identity twice is
// evidence of no repeat and no repeat stop fires on it.
func historyRowID(r historyRow) rowID {
	if r.HistoryKey != "" {
		return rowDigest(r.HistoryKey)
	}
	if r.RatingKey == "" {
		return rowID{}
	}
	return rowDigest(fmt.Sprintf("%s/%d/%d", r.RatingKey, int64(r.ViewedAt), int64(r.AccountID)))
}

type historyRow struct {
	RatingKey  string    `json:"ratingKey"`
	HistoryKey string    `json:"historyKey"`
	ViewedAt   FlexInt64 `json:"viewedAt"`
	AccountID  FlexInt64 `json:"accountID"`
}

func (r *historyRow) entry() HistoryEntry {
	e := HistoryEntry{RatingKey: r.RatingKey, ViewedAt: int64(r.ViewedAt), AccountID: int64(r.AccountID)}
	if len(r.HistoryKey) <= maxHistoryKeyBytes {
		e.HistoryKey = r.HistoryKey
	}
	return e
}
