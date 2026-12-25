package plexapi

import (
	"context"
	"iter"
	"strconv"

	"github.com/cplieger/go/outbound/rest"
)

// Sessions reads what plays now. Only the owner's token may. An item has its
// User, Player, Session and files, and a TranscodeSession unless it is played
// as it is.
func (c *Client) Sessions(ctx context.Context) ([]Item, error) {
	return c.FetchMetadata[Item](ctx, SessionsPath())
}

// WalkHistory yields what was played at or after sinceUnix, oldest first, from
// page.Start on and page.Size at a time. Nothing says what Plex counts here and
// no field names a row, so it reads on until an answer has no row, and once it
// yielded one its best end is an *[IncompleteReadError] with
// [StopEndUnconfirmed]. Rows of the same second have no order: one of them can
// come twice or be skipped.
func (c *Client) WalkHistory(ctx context.Context, sinceUnix int64, page Page) iter.Seq2[HistoryEntry, error] {
	request := func(p Page) rest.Request {
		return rest.Request{
			// A second sort key is a 400 here.
			Route: "/status/sessions/history/all?sort=viewedAt:asc&viewedAt>={since}" +
				"&X-Plex-Container-Start={start}&X-Plex-Container-Size={size}",
			Path: []string{strconv.FormatInt(sinceUnix, 10), strconv.Itoa(p.Start), strconv.Itoa(p.Size)},
		}
	}
	return walk[HistoryEntry]{
		request: request(page), page: page, maxRows: c.MaxListRows,
		fetch: func(ctx context.Context, p Page) (answered[HistoryEntry], error) {
			mc, err := read[pageOf[historyRow]](ctx, c, request(p))
			if err != nil {
				return answered[HistoryEntry]{}, err
			}
			rows := make([]HistoryEntry, len(mc.Rows))
			for i := range mc.Rows {
				rows[i] = mc.Rows[i].entry()
			}
			return answered[HistoryEntry]{total: mc.TotalSize, offset: mc.Offset, rows: rows}, nil
		},
	}.all(ctx)
}

// maxHistoryKey bounds HistoryEntry.HistoryKey. A longer one is left out and not
// cut: cut, it could equal another.
const maxHistoryKey = 512

type historyRow struct {
	RatingKey  string  `json:"ratingKey"`
	HistoryKey string  `json:"historyKey"`
	ViewedAt   FlexInt `json:"viewedAt"`
	AccountID  FlexInt `json:"accountID"`
}

func (r *historyRow) entry() HistoryEntry {
	e := HistoryEntry{RatingKey: r.RatingKey, ViewedAt: int64(r.ViewedAt), AccountID: int64(r.AccountID)}
	if len(r.HistoryKey) <= maxHistoryKey {
		e.HistoryKey = r.HistoryKey
	}
	return e
}
