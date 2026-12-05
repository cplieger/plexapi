package plexapi

import (
	"context"
	"fmt"
	"iter"
	"net/http"
	"net/url"
	"strconv"
)

// Sections returns every library section. Filter by Section.Type
// (SectionTypeMovie, SectionTypeShow) app-side. An answer carrying no
// MediaContainer envelope is *UnknownAnswerError; one listing no section is
// zero sections with a nil error, which reports what this server listed and
// never what a library holds (docs/walks.md).
func (c *Client) Sections(ctx context.Context) ([]Section, error) {
	return c.FetchDirectory[Section](ctx, SectionsPath())
}

// listingPageRows is the window the whole-listing read pages with. A listing
// row measures 2.7 KB with its external GUIDs asked for (testdata/README.md),
// so a page of this many is about 2.7 MB, an order of magnitude inside
// DefaultMaxListBodyBytes. It is no caller's choice: one sizing its own
// window walks the section with [Client.WalkSectionItems].
const listingPageRows = 1000

// collectRows reads a walk out into one slice, returning the walk's terminal
// error and no rows: a slice read cannot hand back half a listing.
func collectRows(rows iter.Seq2[Item, error]) ([]Item, error) {
	var out []Item
	for item, err := range rows {
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

// SectionItems returns all items in a library section — the full listing used
// to index a library (rating keys, titles, years, GUIDs). It reads the section
// out through [Client.WalkSectionItems], ends as that walk ends, and holds the
// rows its answers advertise: a listing at the [DefaultMaxListRows] cap is
// about 540 MB of decoded rows at the 2.7 KB a row measures, so one wanting a
// bounded footprint walks instead. An item added, removed or updated mid-read
// can be skipped or read twice.
func (c *Client) SectionItems(ctx context.Context, sectionKey RatingKey) ([]Item, error) {
	return collectRows(c.WalkSectionItems(ctx, sectionKey, 0, Page{Size: listingPageRows}, nil))
}

// SectionItemsPage returns one page of a section listing (see
// SectionItemsPagePath) and the section's totalSize, under the list cap. An
// answer listing rows under no totalSize cannot place them and is
// *IncompleteReadError; one listing no row under none is no rows of 0. An
// envelope counting fewer rows than it listed, every negative count included,
// or naming an offset other than the one asked for, is the wire fault the
// walks refuse.
func (c *Client) SectionItemsPage(ctx context.Context, section RatingKey, metadataType int, page Page) ([]Item, int64, error) {
	path, err := SectionItemsPagePath(section, metadataType, page)
	if err != nil {
		return nil, 0, err
	}
	items, env, err := c.listPage(ctx, path)
	if err != nil {
		return nil, 0, err
	}
	if err := wrongWindow(len(items), page, env.offset); err != nil {
		return nil, 0, err
	}
	switch {
	case env.total != nil && int64(len(items)) > *env.total:
		return nil, 0, rowsPastTotal(len(items), *env.total)
	case env.total != nil:
		return items, *env.total, nil
	case len(items) > 0:
		return nil, 0, &IncompleteReadError{Method: http.MethodGet, Path: requestRoute(path.path), Stop: StopNoTotal}
	}
	return items, 0, nil
}

func (c *Client) listPage(ctx context.Context, path ListPath) ([]Item, envelope, error) {
	var resp MC[struct {
		TotalSize *int64 `json:"totalSize"`
		Offset    *int64 `json:"offset"`
		Metadata  []Item `json:"Metadata"`
	}]
	if err := fetchList(ctx, c, path, &resp); err != nil {
		return nil, envelope{}, err
	}
	mc := resp.MediaContainer
	return mc.Metadata, envelope{total: mc.TotalSize, offset: mc.Offset}, nil
}

// WalkSectionItems pages through a section listing from page.Start, page.Size
// items per request with one in flight, in SectionItemsPagePath's order and
// filter. An end with no error handed over every row at or past page.Start
// its answers advertised, each exactly once, as far as those answers named
// the window they held (docs/walks.md); *IncompleteReadError ends one an
// answer stopped short or left unidentified, and a plain error one whose
// request or wait failed, whose answer contradicted the paging asked for or
// left a row with no ratingKey, or whose listing kept growing.
func (c *Client) WalkSectionItems(ctx context.Context, section RatingKey, metadataType int, page Page, wait func(context.Context) error) iter.Seq2[Item, error] {
	return walkPages(ctx, listWalk[Item]{
		page:   page,
		rowCap: c.maxListRows,
		// A listing row with no ratingKey names no library item, so this
		// route answering one is a wire fault rather than a row the walk
		// cannot place.
		unnamedIsFault: true,
		wait:           wait,
		fetch: func(ctx context.Context, p Page) (listedPage[Item], error) {
			path, err := SectionItemsPagePath(section, metadataType, p)
			if err != nil {
				return listedPage[Item]{}, err
			}
			items, env, err := c.listPage(ctx, path)
			if err != nil {
				return listedPage[Item]{}, err
			}
			rows := make([]listedRow[Item], len(items))
			for i := range items {
				rows[i] = listedRow[Item]{row: items[i], id: rowDigest(items[i].RatingKey)}
			}
			return listedPage[Item]{route: requestRoute(path.path), env: env, rows: rows}, nil
		},
	})
}

// RecentlyAdded returns a section's items of the given metadata type added at
// or after sinceUnix, newest first, filtered server-side (see
// RecentlyAddedPath). It reads the window in one capped answer and reports no
// completeness: paging needs a fixed order and no capture measures one for
// this route's addedAt sort, so a short answer cannot be told from a whole
// one. Read the section out with [Client.WalkSectionItems] where that matters.
func (c *Client) RecentlyAdded(ctx context.Context, sectionKey RatingKey, metadataType int, sinceUnix int64) ([]Item, error) {
	path, err := RecentlyAddedPath(sectionKey, metadataType, sinceUnix)
	if err != nil {
		return nil, err
	}
	return c.FetchMetadataList[Item](ctx, path)
}

// UpdatedSince walks a section's items of metadataType updated at or after
// sinceUnix (UpdatedSincePath), oldest update first, up to size new items per
// request, calling a non-nil wait before each, under the row cap
// [WithMaxListRows] sets. Each request reads from the first item updated at
// or after the newest updatedAt yielded, so an item that changes mid-walk
// never hides an unread one; an updated one comes again. Every error is
// yielded once and ends the walk, the cap's *IncompleteReadError with
// StopRowLimit among them (docs/walks.md lists them).
func (c *Client) UpdatedSince(ctx context.Context, section RatingKey, metadataType int, sinceUnix int64, size int, wait func(context.Context) error) iter.Seq2[Item, error] {
	path, err := UpdatedSincePath(section, metadataType, sinceUnix)
	if err != nil {
		return func(yield func(Item, error) bool) { yield(Item{}, err) }
	}
	return walkUpdated(ctx, updatedRead{
		route:  requestRoute(path.path),
		wait:   wait,
		bound:  sinceUnix,
		rowCap: c.maxListRows,
		size:   size,
		fetch: func(ctx context.Context, since int64, size int) ([]Item, int64, error) {
			// UpdatedSincePath validated the arguments; a later bound is a checked row's, at or above sinceUnix.
			rows, env, err := c.listPage(ctx, updatedSincePagePath(section, metadataType, since, size))
			if env.total == nil {
				// This walk weighs the count it was given, so an answer carrying
				// none is read as a listing of none and its rows contradict it.
				return rows, 0, err
			}
			return rows, *env.total, err
		},
	})
}

// Metadata fetches one library item by rating key. The endpoint is
// polymorphic: the same call returns a movie, show, season, or episode Item
// depending on what the key addresses. An answer that does not hold the asked
// key, a 404 with the X-Plex-Protocol header included, is
// *UnknownAnswerError; a 404 without that header is the [StatusError]
// IsConfigError reports. [Client.FetchMetadataByKey] reads the same answer
// into a caller-owned item type.
func (c *Client) Metadata(ctx context.Context, key RatingKey) (*Item, error) {
	return fetchByKey[Item](ctx, c, key)
}

// RefreshMetadata asks Plex to refresh one item's metadata
// (PUT /library/metadata/{key}/refresh). The key is checked as Metadata checks
// it, and the PUT is sent at most once. A 404 with the X-Plex-Protocol header
// is *UnknownAnswerError, not transient because this write's outcome is
// unknown: re-read the key ([Client.Metadata]) rather than re-sending.
func (c *Client) RefreshMetadata(ctx context.Context, key RatingKey) error {
	path, err := metadataPath(key)
	if err != nil {
		return err
	}
	return c.put(ctx, path.path+"/refresh", path.kind)
}

// Children returns an item's direct children (a show's seasons, a season's
// episodes). No child is an empty slice with a nil error, which shows nothing
// about the item: a season genuinely without episodes answers the same way.
func (c *Client) Children(ctx context.Context, key RatingKey) ([]Item, error) {
	path, err := ChildrenPath(key)
	if err != nil {
		return nil, err
	}
	return c.FetchMetadata[Item](ctx, path)
}

// AllLeaves returns an item's leaf descendants (every episode of a show). No
// leaf is an empty slice with a nil error, as [Client.Children] reports it.
func (c *Client) AllLeaves(ctx context.Context, key RatingKey) ([]Item, error) {
	path, err := AllLeavesPath(key)
	if err != nil {
		return nil, err
	}
	return c.FetchMetadata[Item](ctx, path)
}

// ItemsByGUID returns every library item matching an external GUID
// (e.g. "plex://episode/<hash>", "imdb://tt0903747") via /library/all. An
// unknown GUID yields an empty slice, which is a search result and not a
// verdict. An empty GUID is refused before any request: answering it with no
// rows would read exactly like a GUID the library holds no item for, which is
// the absence an unset field must not buy.
func (c *Client) ItemsByGUID(ctx context.Context, guid string) ([]Item, error) {
	if guid == "" {
		return nil, fmt.Errorf("plex %s %s: invalid GUID for a library search: an empty GUID names "+
			"nothing to match", http.MethodGet, itemsByGUIDRoute)
	}
	return c.FetchMetadata[Item](ctx, Path{path: itemsByGUIDPath(guid), kind: callRoute})
}

// itemsByGUIDRoute is the GUID search's route, which is what its errors name:
// the GUID is the caller's own argument, and a caller-supplied value can carry
// a credential into a consumer's logs.
const itemsByGUIDRoute = "/library/all"

// itemsByGUIDPath is the GUID search's request path. The path filters a listing
// and names no object, so the search sends a route call.
func itemsByGUIDPath(guid string) string {
	return itemsByGUIDRoute + "?" + url.Values{"guid": {guid}}.Encode()
}

// ShowForEpisodeGUID resolves an episode GUID to the rating key of the show
// currently containing it. It returns ("", nil) when no match named a show,
// which a GUID matching nothing or matching non-episode rows both produce: a
// search result, not a verdict. Matches that disagree answer ErrAmbiguousGUID,
// a grandparentRatingKey that is no canonical rating key is refused, and an
// empty GUID as [Client.ItemsByGUID] refuses it.
func (c *Client) ShowForEpisodeGUID(ctx context.Context, episodeGUID string) (string, error) {
	items, err := c.ItemsByGUID(ctx, episodeGUID)
	if err != nil {
		return "", err
	}
	show := ""
	for i := range items {
		gp := items[i].GrandparentRatingKey
		if gp == "" {
			continue // a row that is not an episode names no show
		}
		if err := RatingKey(gp).Validate(); err != nil {
			return "", fmt.Errorf("plex %s %s: answer's grandparentRatingKey %q: %w",
				http.MethodGet, itemsByGUIDRoute, gp, err)
		}
		switch {
		case show == "":
			show = gp
		case show != gp:
			return "", fmt.Errorf("plex %s %s: %w", http.MethodGet, itemsByGUIDRoute, ErrAmbiguousGUID)
		}
	}
	return show, nil
}

// CountSectionItems returns the number of items in a library section,
// optionally filtered to one metadata type (metadataType > 0 adds ?type=N;
// 0 means unfiltered). It requests a single item and reads the container's
// totalSize, because the X-Plex-Container-Total-Size header is empty on a
// type-filtered query; one row is no listing, so it decodes under the general
// cap. An answer carrying no envelope, or one listing a row under no
// totalSize, counts nothing rather than zero (docs/walks.md); a count below
// the rows it listed, every negative one included, is a wire fault.
func (c *Client) CountSectionItems(ctx context.Context, section RatingKey, metadataType int) (int64, error) {
	listing, err := SectionItemsPath(section)
	if err != nil {
		return 0, err
	}
	q := url.Values{}
	if metadataType > 0 {
		q.Set("type", strconv.Itoa(metadataType))
	}
	q.Set("X-Plex-Container-Start", "0")
	q.Set("X-Plex-Container-Size", "1")
	count := Path{path: listing.path + "?" + q.Encode(), kind: listing.kind}

	var resp MC[struct {
		TotalSize *int64     `json:"totalSize"`
		Metadata  []struct{} `json:"Metadata"`
	}]
	if err := fetchPath(ctx, c, count, &resp); err != nil {
		return 0, err
	}
	switch n, total := len(resp.MediaContainer.Metadata), resp.MediaContainer.TotalSize; {
	case total != nil && int64(n) > *total:
		return 0, rowsPastTotal(n, *total)
	case total != nil:
		return *total, nil
	case n > 0:
		return 0, &IncompleteReadError{Method: http.MethodGet, Path: requestRoute(count.path), Stop: StopNoTotal}
	}
	return 0, nil
}
