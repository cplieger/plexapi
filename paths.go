package plexapi

import (
	"fmt"
	"strconv"
	"strings"
)

// Path builders own every modelled endpoint's wire grammar: its path, Plex's
// literal filter operators, rating-key validation before any interpolation,
// through Path or ListPath the read cap it decodes under, and what the path
// addresses, which decides what its 404 means. A filter's `>=`
// is one literal `>`, unencoded: Plex ignores a doubled (`>>=`) or encoded
// operator and returns the UNFILTERED listing, which on a large server blows
// the read cap; Go's url.Parse keeps the literal form.

// Path is a server-relative endpoint path whose response decodes under the
// general read cap (WithMaxBodyBytes). It carries what the path names, so a
// 404 for a path a key-validating builder produced is *UnknownAnswerError and a
// 404 for a path a route builder produced is ErrRouteNotServed. RawPath builds
// one for an endpoint no builder models, classifying nothing, so its 404 fails
// closed onto *UnknownAnswerError. The zero value carries no path, and a path
// resolving to the server root names nothing either: a row-returning fetcher
// refuses both before sending anything.
type Path struct {
	path string
	kind callKind
}

// RawPath returns a Path for an endpoint no builder models. The library cannot
// know whether a hand-built path names one object, so the descriptor stays
// unclassified and its 404 is *UnknownAnswerError: the one class that neither
// reads as absence nor lands on the arm a caller degrades on quietly. On a read
// that error reports transient, so a retry wrapper re-asks a permanently
// unserved route until the caller's attempt budget is spent. Read one object by
// key through [Client.Metadata] or [Client.FetchMetadataByKey]; reach a route a
// caller degrades on, or must not re-ask, through [Client.Get].
func RawPath(path string) Path { return Path{path: path, kind: callUnclassified} }

// String returns the server-relative path.
func (p Path) String() string { return p.path }

// route is the path without its query, the only form of a request target an
// error or a log line may carry: Plex accepts its token as the X-Plex-Token
// query parameter, so a field holding whatever a target held is a credential
// waiting to be logged. What it drops, which window or filter the request
// asked for, the errors carry as their own numbers.
func (p Path) route() string { return routeOf(p.path) }

func routeOf(path string) string {
	route, _, _ := strings.Cut(path, "?")
	return route
}

// ListPath is a server-relative full-listing endpoint path whose response
// decodes under the large-listing read cap (WithMaxListBodyBytes), and which
// Client.FetchMetadataList alone accepts. The listing builders produce one
// from a validated section key, so a 404 for it is an unknown answer, and so
// is one for a RawListPath, which classifies nothing and fails closed. The
// zero value carries no path, which every call refuses before sending
// anything.
type ListPath struct {
	path string
	kind callKind
}

// RawListPath returns a ListPath for a large-listing endpoint no builder
// models: the list-cap half of the escape hatch [RawPath] opens, since a
// hand-built listing read under the general cap fails on
// *ResponseTooLargeError once the listing is genuinely large, which no caller
// can act on from outside. It classifies nothing, as RawPath does not, so its
// 404 is *UnknownAnswerError rather than the arm a caller degrades on, and a
// path that is empty or resolves to the rowless server root is refused before
// anything is sent.
func RawListPath(path string) ListPath { return ListPath{path: path, kind: callUnclassified} }

// String returns the server-relative path.
func (p ListPath) String() string { return p.path }

// route is the path without its query, as [Path.route] is.
func (p ListPath) route() string { return routeOf(p.path) }

// SessionsPath returns the active-sessions endpoint path
// (GET /status/sessions).
func SessionsPath() Path { return Path{path: "/status/sessions", kind: callRoute} }

// SectionsPath returns the library-sections directory endpoint path
// (GET /library/sections).
func SectionsPath() Path { return Path{path: "/library/sections", kind: callRoute} }

// HistoryPath returns the watch-history endpoint path filtered server-side
// to entries viewed at or after sinceUnix, newest first. One sort key, because
// this route answers 400 to a comma-bearing sort, measured, so history cannot
// order or page inside a tied viewedAt second (testdata/README.md). It is
// deliberately a general-cap Path, not a ListPath: an over-cap error here
// is the tripwire for the malformed-operator failure mode (Plex answering
// with the FULL unfiltered history).
func HistoryPath(sinceUnix int64) Path {
	return Path{
		path: fmt.Sprintf("/status/sessions/history/all?sort=viewedAt:desc&viewedAt>=%d", sinceUnix),
		kind: callRoute,
	}
}

// SectionItemsPath returns the full-listing endpoint path for a library
// section, validating the section key first.
func SectionItemsPath(section RatingKey) (ListPath, error) {
	if err := section.Validate(); err != nil {
		return ListPath{}, err
	}
	return ListPath{path: "/library/sections/" + section.String() + "/all", kind: callByObject}, nil
}

// RecentlyAddedPath returns a section's listing path filtered server-side
// to items of metadataType added at or after sinceUnix, newest first, asking
// for each row's external GUIDs. A recently-added window is a section listing
// (ListPath): a generous window on a large section outgrows the general cap.
// One sort key, the one the capture was taken with: no capture measures
// whether this route applies a second key or whether its offsets compose
// under it, and this route answers 500 to a sort field it does not know, so
// [Client.RecentlyAdded] reads the window in one answer rather than paging an
// order nothing has measured (testdata/README.md).
func RecentlyAddedPath(section RatingKey, metadataType int, sinceUnix int64) (ListPath, error) {
	if err := section.Validate(); err != nil {
		return ListPath{}, err
	}
	return ListPath{
		path: fmt.Sprintf("/library/sections/%s/all?type=%d&sort=addedAt:desc&addedAt>=%d&includeGuids=1",
			section.String(), metadataType, sinceUnix),
		kind: callByObject,
	}, nil
}

// UpdatedSincePath returns a section's listing path filtered server-side to
// items of metadataType (MetadataTypeMovie or MetadataTypeEpisode) whose
// updatedAt is at or after sinceUnix, in listingSort's order, asking for each
// row's external GUIDs. It refuses an invalid section key, any other metadata
// type and a negative bound. The filter drops every row carrying no updatedAt
// at all, so only a full section read sees such an item (testdata/README.md).
func UpdatedSincePath(section RatingKey, metadataType int, sinceUnix int64) (ListPath, error) {
	if err := section.Validate(); err != nil {
		return ListPath{}, err
	}
	if metadataType != MetadataTypeMovie && metadataType != MetadataTypeEpisode {
		return ListPath{}, fmt.Errorf("invalid metadata type %d for an updated-since listing", metadataType)
	}
	if sinceUnix < 0 {
		return ListPath{}, fmt.Errorf("invalid updated-since bound %d", sinceUnix)
	}
	return updatedSincePath(section, metadataType, sinceUnix), nil
}

// listingSort is the order every offset-paged section listing is read in.
// Both keys are measured honoured on /library/sections/<key>/all, where the
// second one orders a tied updatedAt second by rating key, and a sort field
// the route does not know answers 500, so the string is part of the wire
// contract (testdata/README.md). Offset paging needs a fixed order to be a
// window of anything, which is why the same sort rides on a full section read
// and on the incremental one.
const listingSort = "updatedAt:asc,id:asc"

func updatedSincePath(section RatingKey, metadataType int, sinceUnix int64) ListPath {
	return ListPath{
		path: fmt.Sprintf("/library/sections/%s/all?type=%d&sort=%s&updatedAt>=%d&includeGuids=1",
			section.String(), metadataType, listingSort, sinceUnix),
		kind: callByObject,
	}
}

func updatedSincePagePath(section RatingKey, metadataType int, sinceUnix int64, size int) ListPath {
	p := updatedSincePath(section, metadataType, sinceUnix)
	p.path += fmt.Sprintf("&X-Plex-Container-Start=0&X-Plex-Container-Size=%d", size)
	return p
}

// metadataPath returns the metadata endpoint path for one library item,
// validating the key first. The endpoint is polymorphic: the same path
// returns a movie, show, season, or episode depending on the key. Unexported,
// unlike every other builder: a single-item answer is an answer only when it
// holds the asked key, and a fetcher decoding straight into the caller's rows
// would read an empty body or another key as zero rows. [Client.Metadata] and
// [Client.FetchMetadataByKey] build it and scan for the key; RawPath is the
// knowing escape hatch, whose 404 is the same unknown answer.
func metadataPath(key RatingKey) (Path, error) {
	if err := key.Validate(); err != nil {
		return Path{}, err
	}
	return Path{path: "/library/metadata/" + key.String(), kind: callByObject}, nil
}

// ChildrenPath returns the direct-children endpoint path for an item (a
// show's seasons, a season's episodes), validating the key first.
func ChildrenPath(key RatingKey) (Path, error) {
	if err := key.Validate(); err != nil {
		return Path{}, err
	}
	return Path{path: "/library/metadata/" + key.String() + "/children", kind: callByObject}, nil
}

// AllLeavesPath returns the leaf-descendants endpoint path for an item
// (every episode of a show), validating the key first.
func AllLeavesPath(key RatingKey) (Path, error) {
	if err := key.Validate(); err != nil {
		return Path{}, err
	}
	return Path{path: "/library/metadata/" + key.String() + "/allLeaves", kind: callByObject}, nil
}

// Page selects an offset window of a paged listing: Start is the offset of
// the first row (X-Plex-Container-Start, >= 0) and Size the row count per
// request (X-Plex-Container-Size, > 0). A walk starts at Start and reads
// Size rows per request.
type Page struct {
	Start int
	Size  int
}

func (p Page) validate() error {
	if p.Start < 0 || p.Size <= 0 {
		return fmt.Errorf("invalid page: start %d, size %d", p.Start, p.Size)
	}
	return nil
}

// SectionItemsPagePath returns one page of a section listing; metadataType
// > 0 adds a ?type= filter (0 is unfiltered). It validates the section key
// and the page. It asks for each row's external GUIDs, which a section
// listing otherwise omits, because the walk reading these pages is what an
// index matches against those identifiers, and it sends listingSort, without
// which an offset window of this listing is not a window of any fixed order.
func SectionItemsPagePath(section RatingKey, metadataType int, page Page) (ListPath, error) {
	path, err := SectionItemsPath(section)
	if err != nil {
		return ListPath{}, err
	}
	if err := page.validate(); err != nil {
		return ListPath{}, err
	}
	// The sort is interpolated rather than encoded: the captured answers that
	// measure it were taken with the literal form, as the filter operators are.
	path.path += "?sort=" + listingSort
	if metadataType > 0 {
		path.path += "&type=" + strconv.Itoa(metadataType)
	}
	path.path += fmt.Sprintf("&includeGuids=1&X-Plex-Container-Start=%d&X-Plex-Container-Size=%d", page.Start, page.Size)
	return path, nil
}

// HistoryPagePath returns one page of watch history viewed at or after
// sinceUnix, oldest first, so plays recorded during a walk land after the
// read position instead of shifting earlier pages. It validates the page.
// A general-cap Path, and a single sort key, for the reasons HistoryPath
// gives.
func HistoryPagePath(sinceUnix int64, page Page) (Path, error) {
	if err := page.validate(); err != nil {
		return Path{}, err
	}
	return historyPagePath(sinceUnix, page), nil
}

func historyPagePath(sinceUnix int64, page Page) Path {
	return Path{
		path: fmt.Sprintf("/status/sessions/history/all?sort=viewedAt:asc&viewedAt>=%d&X-Plex-Container-Start=%d&X-Plex-Container-Size=%d",
			sinceUnix, page.Start, page.Size),
		kind: callRoute,
	}
}
