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
// MediaContainer envelope, which lists no section rather than listing none, is
// *UnknownAnswerError, the check every read with a typed decode target takes.
// An envelope listing no section is zero sections with a nil error, and it
// says what this server listed, not what any library holds: it names no
// server, so pin it with [Client.Identity] before reading zero sections, or a
// section list far shorter than before, as a library that lost its content.
func (c *Client) Sections(ctx context.Context) ([]Section, error) {
	return c.FetchDirectory[Section](ctx, SectionsPath())
}

// listingPageRows is the window the whole-listing reads page with. The
// captured answers (testdata/README.md) hold 3.4 KB rows, so a page of this
// many is about 3.4 MB, an order of magnitude inside DefaultMaxListBodyBytes,
// and the largest captured section, 4461 items, reads out in five requests. It
// is deliberately no caller's choice: a caller sizing its own window walks the
// section with [Client.WalkSectionItems].
const listingPageRows = 1000

// collectRows reads a walk out into one slice, returning the walk's terminal
// error and no rows: a read answering a slice cannot hand back half a listing
// and an error beside it.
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

// SectionItems returns all items in a library section — the full listing
// used to index a library (rating keys, titles, years, GUIDs). It reads the
// section out by pages, as [Client.WalkSectionItems] does and with the same
// ends: a section larger than one capped answer comes back whole, and a read
// that stopped early is *IncompleteReadError rather than a short slice. The
// answer says what the section listed, not what the server holds: it names no
// server, and a section whose storage is unmounted lists zero rows with a 200.
func (c *Client) SectionItems(ctx context.Context, sectionKey RatingKey) ([]Item, error) {
	return collectRows(c.WalkSectionItems(ctx, sectionKey, 0, Page{Size: listingPageRows}, nil))
}

// SectionItemsPage returns one page of a section listing (see
// SectionItemsPagePath) and the section's totalSize. An answer listing rows
// under no totalSize cannot place them in their listing and is
// *IncompleteReadError; one listing no row under none is the empty answer a
// server holding nothing writes, no rows of 0. It decodes under the list cap.
func (c *Client) SectionItemsPage(ctx context.Context, section RatingKey, metadataType int, page Page) ([]Item, int64, error) {
	path, err := SectionItemsPagePath(section, metadataType, page)
	if err != nil {
		return nil, 0, err
	}
	items, total, err := c.listPage(ctx, path)
	switch {
	case err != nil:
		return nil, 0, err
	case total != nil:
		return items, *total, nil
	case len(items) > 0:
		return nil, 0, &IncompleteReadError{Method: http.MethodGet, Path: path.String(), Stop: StopNoTotal}
	}
	return items, 0, nil
}

func (c *Client) listPage(ctx context.Context, path ListPath) ([]Item, *int64, error) {
	var resp MC[struct {
		TotalSize *int64 `json:"totalSize"`
		Metadata  []Item `json:"Metadata"`
	}]
	if err := fetchList(ctx, c, path, &resp); err != nil {
		return nil, nil, err
	}
	return resp.MediaContainer.Metadata, resp.MediaContainer.TotalSize, nil
}

// WalkSectionItems pages through a section listing from page.Start, page.Size
// items per request with one request in flight; metadataType filters as in
// SectionItemsPagePath. An end with no error read out every row the answers
// advertised; *IncompleteReadError ends a walk whose answer listed rows under
// no totalSize or no row below the total it advertised, and a plain error one
// whose request or wait failed, whose answer contradicted the paging asked
// for, or whose listing still grew page.Size rows past the first totalSize.
// An item added or removed mid-walk can be skipped or read twice.
func (c *Client) WalkSectionItems(ctx context.Context, section RatingKey, metadataType int, page Page, wait func(context.Context) error) iter.Seq2[Item, error] {
	return walkPages(ctx, page, wait, func(ctx context.Context, p Page) (listedPage[Item], error) {
		path, err := SectionItemsPagePath(section, metadataType, p)
		if err != nil {
			return listedPage[Item]{}, err
		}
		items, total, err := c.listPage(ctx, path)
		return listedPage[Item]{path: path.String(), total: total, rows: items}, err
	})
}

// RecentlyAdded returns a section's items of the given metadata type added
// at or after sinceUnix, newest first, filtered server-side (see
// RecentlyAddedPath for the literal-operator wire contract). It pages the
// window out and reports the ends [Client.SectionItems] reports; an item added
// during the read can be read twice or missed, as in any offset walk. The
// answer says what the section listed, not what the server holds: it names no
// server, and an unmounted section lists zero rows with a 200.
func (c *Client) RecentlyAdded(ctx context.Context, sectionKey RatingKey, metadataType int, sinceUnix int64) ([]Item, error) {
	return collectRows(walkPages(ctx, Page{Size: listingPageRows}, nil, func(ctx context.Context, p Page) (listedPage[Item], error) {
		path, err := recentlyAddedPagePath(sectionKey, metadataType, sinceUnix, p)
		if err != nil {
			return listedPage[Item]{}, err
		}
		items, total, err := c.listPage(ctx, path)
		return listedPage[Item]{path: path.String(), total: total, rows: items}, err
	}))
}

// UpdatedSince walks a section's items of metadataType updated at or after
// sinceUnix (UpdatedSincePath), oldest update first, up to size new items per
// request, calling a non-nil wait before each. Each request reads from the
// first item at or after the newest updatedAt yielded, so an item changing
// mid-walk never hides an unread one and comes again. Its rows carry no
// external Guid array, which these requests do not ask for. Any error ends
// the walk: *IncompleteReadError for an answer that cannot be placed in its
// listing, *TieOverflowError for a crowded updatedAt second (docs/walks.md).
func (c *Client) UpdatedSince(ctx context.Context, section RatingKey, metadataType int, sinceUnix int64, size int, wait func(context.Context) error) iter.Seq2[Item, error] {
	if _, err := UpdatedSincePath(section, metadataType, sinceUnix); err != nil {
		return func(yield func(Item, error) bool) { yield(Item{}, err) }
	}
	return walkUpdated(ctx, sinceUnix, size, c.maxTieRows, wait, func(ctx context.Context, since int64, size int) (listedPage[Item], error) {
		// UpdatedSincePath validated the arguments; a later bound is a checked row's, at or above sinceUnix.
		path := updatedSincePagePath(section, metadataType, since, size)
		rows, total, err := c.listPage(ctx, path)
		return listedPage[Item]{path: path.String(), total: total, rows: rows}, err
	})
}

// Metadata fetches one library item by rating key. The endpoint is
// polymorphic: the same call returns a movie, show, season, or episode Item
// depending on what the key addresses. An answer that does not hold the asked
// key, a 404 with the X-Plex-Protocol header included, returns
// *UnknownAnswerError: Plex's answer never says the item is gone. A 404
// without that header is the [StatusError] IsConfigError reports, a stripped
// Plex 404 included. [Client.FetchMetadataByKey] is the same read into a
// caller-owned item type.
func (c *Client) Metadata(ctx context.Context, key RatingKey) (*Item, error) {
	return fetchByKey[Item](ctx, c, key)
}

// RefreshMetadata asks Plex to refresh one item's metadata
// (PUT /library/metadata/{key}/refresh). The key is checked as Metadata checks
// it before any request is built, and the PUT is sent at most once. A 404 with
// the X-Plex-Protocol header is *UnknownAnswerError and shows nothing about
// the item: Plex answers a refresh of a missing key exactly as an unserved
// route. It is not transient, since the outcome is unknown and nothing may
// re-send it on that verdict; re-read the key ([Client.Metadata]). A 404
// without that header is the [StatusError] IsConfigError reports.
func (c *Client) RefreshMetadata(ctx context.Context, key RatingKey) error {
	path, err := metadataPath(key)
	if err != nil {
		return err
	}
	return c.put(ctx, path.path+"/refresh", path.kind)
}

// Children returns an item's direct children (a show's seasons, a season's
// episodes). An item with no children answers with an empty slice and a nil
// error, which is no evidence that the item is absent: a season genuinely
// without episodes answers the same way.
func (c *Client) Children(ctx context.Context, key RatingKey) ([]Item, error) {
	path, err := ChildrenPath(key)
	if err != nil {
		return nil, err
	}
	return c.FetchMetadata[Item](ctx, path)
}

// AllLeaves returns an item's leaf descendants (every episode of a show).
// An item with no leaves answers with an empty slice and a nil error, which is
// no evidence that the item is absent: a show genuinely without episodes
// answers the same way.
func (c *Client) AllLeaves(ctx context.Context, key RatingKey) ([]Item, error) {
	path, err := AllLeavesPath(key)
	if err != nil {
		return nil, err
	}
	return c.FetchMetadata[Item](ctx, path)
}

// ItemsByGUID returns every library item matching an external GUID
// (e.g. "plex://episode/<hash>", "imdb://tt0903747") via /library/all.
// An unknown GUID yields an empty slice (Plex answers 200 with no items),
// which is a search result and not a verdict that an item is gone. An empty
// GUID is refused with an error before any request: it names nothing to match,
// and answering it with no rows reads at a caller exactly like a GUID the
// library holds no item for, which is the absence an unset field must not buy.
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
// currently containing it. Returns ("", nil) when no match named a show, the
// GUID matching nothing or matching rows that are not episodes (a movie or
// show row carries no grandparentRatingKey): a search result, not a verdict
// that a show is gone. Matches that disagree answer ErrAmbiguousGUID, a
// grandparentRatingKey that is no canonical rating key is refused, and an
// empty GUID is refused as [Client.ItemsByGUID] refuses it. A non-nil error
// means the lookup did not complete, and no outcome of it means a show is gone.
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
// totalSize field, because the X-Plex-Container-Total-Size header is empty on
// a type-filtered query; one row is no listing, so it decodes under the
// general cap. An answer carrying no envelope, or one listing a row under no
// totalSize, counts nothing rather than zero. The count is what the section
// listed: it names no server, and an unmounted section counts 0 with a 200.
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
	switch {
	case resp.MediaContainer.TotalSize != nil:
		return *resp.MediaContainer.TotalSize, nil
	case len(resp.MediaContainer.Metadata) > 0:
		return 0, &IncompleteReadError{Method: http.MethodGet, Path: count.path, Stop: StopNoTotal}
	}
	return 0, nil
}
