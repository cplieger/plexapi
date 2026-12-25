package plexapi

import (
	"context"
	"iter"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/cplieger/go/outbound/rest"
)

// Sections reads every library section. A server without one answers an empty
// list; the answer does not say which server that is ([Client.Identity]). A
// section without a folder has an empty, non-nil Locations.
func (c *Client) Sections(ctx context.Context) ([]Section, error) {
	mc, err := read[struct {
		Directory []Section `json:"Directory"`
	}](ctx, c, rest.Request{Route: "/library/sections"})
	if err != nil {
		return nil, err
	}
	for i := range mc.Directory {
		if mc.Directory[i].Locations == nil {
			mc.Directory[i].Locations = []Location{}
		}
	}
	return mc.Directory, nil
}

const sectionRoute = "/library/sections/{section}/all"

// listingRows is the page [Client.SectionItems] asks for, about 2.7 MB.
const listingRows = 1000

// SectionItems reads all items of a section, page by page as
// [Client.WalkSectionItems] does, and returns none beside an error. 200,000
// items need about 210 MB; walk the section to hold less.
func (c *Client) SectionItems(ctx context.Context, section RatingKey) ([]Item, error) {
	var items []Item
	for item, err := range c.WalkSectionItems(ctx, section, 0, Page{Size: listingRows}) {
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, nil
}

// WalkSectionItems yields the items of a section from page.Start on, page.Size
// at a time, in Plex's own order: those of one metadata type, or for 0 those
// Plex lists by itself. If it ends without an error, it yielded every item the
// answers counted, each once, unless the section changed meanwhile. One that may
// lack items ends on an *[IncompleteReadError]. docs/walks.md says what a walk
// proves.
func (c *Client) WalkSectionItems(ctx context.Context, section RatingKey, metadataType int, page Page) iter.Seq2[Item, error] {
	if err := section.Validate(); err != nil {
		return func(yield func(Item, error) bool) { yield(Item{}, err) }
	}
	request := func(p Page) rest.Request {
		q := window(metadataType, p)
		q.Set("includeGuids", "1")
		return rest.Request{Route: sectionRoute, Path: []string{section.String()}, Query: q, Max: maxList}
	}
	return walk[Item]{
		request: request(page), page: page, maxRows: c.MaxListRows, keyed: true,
		fetch: func(ctx context.Context, p Page) (answered[Item], error) {
			mc, err := read[pageOf[Item]](ctx, c, request(p))
			if err != nil {
				return answered[Item]{}, err
			}
			keys := make([]string, len(mc.Rows))
			for i := range mc.Rows {
				keys[i] = mc.Rows[i].RatingKey
			}
			return answered[Item]{total: mc.TotalSize, offset: mc.Offset, rows: mc.Rows, keys: keys}, nil
		},
	}.all(ctx)
}

type pageOf[T any] struct {
	Size      *int64 `json:"size"`
	TotalSize *int64 `json:"totalSize"`
	Offset    *int64 `json:"offset"`
	Rows      []T    `json:"Metadata"`
}

func window(metadataType int, p Page) url.Values {
	q := url.Values{"X-Plex-Container-Start": {strconv.Itoa(p.Start)}, "X-Plex-Container-Size": {strconv.Itoa(p.Size)}}
	if metadataType > 0 {
		q.Set("type", strconv.Itoa(metadataType))
	}
	return q
}

// CountSectionItems reads how many items a section has, of one metadata type or
// for 0 of those Plex lists by itself. An answer without a count is an
// *[rest.AnswerError] and never 0.
func (c *Client) CountSectionItems(ctx context.Context, section RatingKey, metadataType int) (int64, error) {
	if err := section.Validate(); err != nil {
		return 0, err
	}
	r := rest.Request{Route: sectionRoute, Path: []string{section.String()}, Query: window(metadataType, Page{Size: 1})}
	mc, err := read[pageOf[struct{}]](ctx, c, r)
	switch {
	case err != nil:
		return 0, err
	case mc.TotalSize == nil:
		return 0, unusable(r, noCount)
	case *mc.TotalSize < int64(len(mc.Rows)):
		return 0, unusable(r, wrongCount)
	}
	return *mc.TotalSize, nil
}

// Metadata reads one item, of any kind, with its files and streams, as
// [Client.FetchMetadataByKey] does.
func (c *Client) Metadata(ctx context.Context, key RatingKey) (*Item, error) {
	return c.FetchMetadataByKey[Item](ctx, key)
}

// RefreshMetadata asks Plex to read one item again. It is sent once. After a
// 404 look for the item again; the answer does not say that it is gone.
func (c *Client) RefreshMetadata(ctx context.Context, key RatingKey) error {
	if err := key.Validate(); err != nil {
		return err
	}
	return c.put(ctx, rest.Request{Route: "/library/metadata/{key}/refresh", Path: []string{key.String()}})
}

// fileSearchRows is the one page a file search asks for: room for every episode
// of one file and the other files whose path contains this one.
const fileSearchRows = 100

var (
	missized = flaw{field: "/MediaContainer/size", text: "it is missing or not the number of rows"}
	cutShort = flaw{field: inCount, text: "it is not the number of rows, so some may be missing"}
	fileless = flaw{field: inRows + "/[]", text: "it has a part without a file, or none"}
)

// ItemsByFile reads the items of a section, of [MetadataTypeMovie] or
// [MetadataTypeEpisode], that have file, a path as the server sees it, as one of
// their files. Two episodes in one file are two items. Plex also finds longer
// paths and other letter cases; those are left out. No match is an empty,
// non-nil slice, and an answer that may lack a match an *[rest.AnswerError].
func (c *Client) ItemsByFile(ctx context.Context, section RatingKey, metadataType int, file string) ([]Item, error) {
	if err := section.Validate(); err != nil {
		return nil, err
	}
	switch {
	case metadataType != MetadataTypeMovie && metadataType != MetadataTypeEpisode:
		return nil, refuse("the metadata type", "must be a movie or an episode for a file search")
	case !serverAbsolute(file):
		return nil, refuse("the file", "must have its whole path on the server")
	case !utf8.ValidString(file):
		// JSON cannot carry such a path, so no answer could name the file.
		return nil, refuse("the file", "must have a path that is valid UTF-8")
	}
	q := window(metadataType, Page{Size: fileSearchRows})
	q.Set("file", file)
	r := rest.Request{Route: sectionRoute, Path: []string{section.String()}, Query: q}
	mc, err := read[pageOf[Item]](ctx, c, r)
	if err != nil {
		return nil, err
	}
	n := int64(len(mc.Rows))
	switch {
	case mc.TotalSize == nil:
		return nil, unusable(r, noCount)
	case mc.Size == nil || *mc.Size != n:
		return nil, unusable(r, missized)
	case *mc.TotalSize != n:
		return nil, unusable(r, cutShort)
	}
	held := []Item{}
	for i := range mc.Rows {
		named, holds := itemFile(&mc.Rows[i], file)
		switch {
		case holds:
			held = append(held, mc.Rows[i])
		case !named: // the file may be the one it does not name
			return nil, unusable(r, fileless)
		}
	}
	return held, nil
}

// itemFile reports whether item has parts and each names a file, and whether one
// names this one.
func itemFile(item *Item, file string) (named, holds bool) {
	parts, nameless := 0, false
	for _, m := range item.Media {
		for _, p := range m.Part {
			parts++
			nameless = nameless || p.File == ""
			holds = holds || p.File == file
		}
	}
	return parts > 0 && !nameless, holds
}

// serverAbsolute reports whether p is a whole path on the server, which may run
// on another system than this program: /..., C:\..., C:/... or \\host\share.
func serverAbsolute(p string) bool {
	if share, ok := strings.CutPrefix(p, `\\`); ok {
		host, below, _ := strings.Cut(share, `\`)
		name, _, _ := strings.Cut(below, `\`)
		return host != "" && name != ""
	}
	if len(p) >= 3 && p[1] == ':' && (p[2] == '\\' || p[2] == '/') {
		letter := p[0] | 0x20
		return letter >= 'a' && letter <= 'z'
	}
	return strings.HasPrefix(p, "/")
}

var (
	badShow  = flaw{field: inRows + "/[]/grandparentRatingKey", text: "it is no rating key"}
	twoShows = flaw{field: inRows, text: "its episodes belong to more than one show"}
)

// ShowForEpisodeGUID reads the key of the show that holds the episode with this
// GUID, such as "plex://episode/...". It is "" if the server finds no episode,
// which does not prove that the show is gone. Episodes of several shows are an
// *[rest.AnswerError].
func (c *Client) ShowForEpisodeGUID(ctx context.Context, guid string) (string, error) {
	if guid == "" {
		return "", refuse("the GUID", "is empty")
	}
	r := rest.Request{Route: "/library/all", Query: url.Values{"guid": {guid}}}
	mc, err := read[metadata[Item]](ctx, c, r)
	if err != nil {
		return "", err
	}
	show := ""
	for i := range mc.Rows {
		key := mc.Rows[i].GrandparentRatingKey
		switch {
		case key == "" || key == show: // a movie or a show has none
		case RatingKey(key).Validate() != nil:
			return "", unusable(r, badShow)
		case show != "":
			return "", unusable(r, twoShows)
		default:
			show = key
		}
	}
	return show, nil
}
