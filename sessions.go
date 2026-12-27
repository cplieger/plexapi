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
// request, under the general read cap. It ends and fails as WalkSectionItems
// does. A row is known by its historyKey, and one without counts as a play of its
// own.
func (c *Client) WalkHistory(ctx context.Context, sinceUnix int64, page Page) iter.Seq2[HistoryEntry, error] {
	return walkPages(ctx, listWalk[HistoryEntry]{
		route:  requestRoute(historyPagePath(sinceUnix, page).path),
		page:   page,
		rowCap: c.maxListRows,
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
				entries[i] = listedRow[HistoryEntry]{row: r.entry(), id: r.id(p.Start + i)}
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

type historyRow struct {
	RatingKey  string    `json:"ratingKey"`
	HistoryKey string    `json:"historyKey"`
	ViewedAt   FlexInt64 `json:"viewedAt"`
	AccountID  FlexInt64 `json:"accountID"`
}

// id names the row by the key Plex gives each play (testdata/README.md). A row
// without one is known by its place alone, since two plays can agree in every
// other field.
func (r *historyRow) id(at int) rowID {
	if r.HistoryKey != "" {
		return rowDigest("key " + r.HistoryKey)
	}
	return rowDigest(fmt.Sprintf("row %d", at))
}

func (r *historyRow) entry() HistoryEntry {
	e := HistoryEntry{RatingKey: r.RatingKey, ViewedAt: int64(r.ViewedAt), AccountID: int64(r.AccountID)}
	if len(r.HistoryKey) <= maxHistoryKeyBytes {
		e.HistoryKey = r.HistoryKey
	}
	return e
}
