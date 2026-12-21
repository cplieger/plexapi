package plexapi

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"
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
// can act on from outside. Like RawPath it classifies nothing, so its
// 404 is *UnknownAnswerError rather than the arm a caller degrades on, and a
// path that is empty or resolves to the rowless server root is refused before
// anything is sent.
func RawListPath(path string) ListPath { return ListPath{path: path, kind: callUnclassified} }

// String returns the server-relative path.
func (p ListPath) String() string { return p.path }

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
	return sectionItemsPath(section), nil
}

func sectionItemsPath(section RatingKey) ListPath {
	return ListPath{path: "/library/sections/" + section.String() + "/all", kind: callByObject}
}

// RecentlyAddedPath returns a section's listing path filtered server-side
// to items of metadataType added at or after sinceUnix, newest first, asking
// for each row's external GUIDs. A recently-added window is a section listing
// (ListPath): a generous window on a large section outgrows the general cap.
// One sort key, the one the capture was taken with: nothing measures whether
// this route takes a second or whether its offsets compose, and it answers 500
// to a sort field it does not know, so [Client.RecentlyAdded] reads one answer
// rather than paging an unmeasured order (testdata/README.md).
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
// updatedAt is at or after sinceUnix, oldest update first, asking for each
// row's external GUIDs as every section listing read does. It refuses an
// invalid section key, any other metadata type and a negative bound.
func UpdatedSincePath(section RatingKey, metadataType int, sinceUnix int64) (ListPath, error) {
	if err := section.Validate(); err != nil {
		return ListPath{}, err
	}
	if metadataType != MetadataTypeMovie && metadataType != MetadataTypeEpisode {
		return ListPath{}, refuse("invalid metadata type %d for an updated-since listing", metadataType)
	}
	if sinceUnix < 0 {
		return ListPath{}, refuse("invalid updated-since bound %d", sinceUnix)
	}
	return updatedSincePath(section, metadataType, sinceUnix), nil
}

func updatedSincePath(section RatingKey, metadataType int, sinceUnix int64) ListPath {
	return ListPath{
		path: fmt.Sprintf("/library/sections/%s/all?type=%d&sort=updatedAt:asc&updatedAt>=%d&includeGuids=1",
			section.String(), metadataType, sinceUnix),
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
		return refuse("invalid page: start %d, size %d", p.Start, p.Size)
	}
	return nil
}

// SectionItemsPagePath returns one page of a section listing; metadataType
// > 0 adds a ?type= filter (0 is unfiltered). It validates the section key
// and the page. It asks for each row's external GUIDs, which a section
// listing otherwise omits. It sends no sort, so the order is the server's
// default: nothing measures what that order is on the section kinds these
// pages are read for, and a sort field this route does not know answers 500
// (testdata/README.md).
func SectionItemsPagePath(section RatingKey, metadataType int, page Page) (ListPath, error) {
	if err := section.Validate(); err != nil {
		return ListPath{}, err
	}
	if err := page.validate(); err != nil {
		return ListPath{}, err
	}
	return sectionItemsPagePath(section, metadataType, page), nil
}

func sectionItemsPagePath(section RatingKey, metadataType int, page Page) ListPath {
	path := sectionItemsPath(section)
	q := url.Values{}
	if metadataType > 0 {
		q.Set("type", strconv.Itoa(metadataType))
	}
	q.Set("includeGuids", "1")
	q.Set("X-Plex-Container-Start", strconv.Itoa(page.Start))
	q.Set("X-Plex-Container-Size", strconv.Itoa(page.Size))
	path.path += "?" + q.Encode()
	return path
}

// fileSearchRows is the one page a file search asks for: room for every
// episode one file holds and the substring hits Plex counts beside them. A
// search counting more is refused, never paged.
const fileSearchRows = 100

// itemsByFilePath returns the file search's request: one page of the
// section's items of metadataType whose part's file Plex matches against
// file. It refuses an invalid section key, a type other than
// MetadataTypeMovie or MetadataTypeEpisode (a show section answers 500 to no
// type, testdata/README.md) and a file that is not absolute or not valid
// UTF-8, each as *InputError rendering neither the key nor the file.
func itemsByFilePath(section RatingKey, metadataType int, file string) (Path, error) {
	if err := section.Validate(); err != nil {
		return Path{}, err
	}
	if metadataType != MetadataTypeMovie && metadataType != MetadataTypeEpisode {
		return Path{}, refuse("invalid metadata type %d for a file search", metadataType)
	}
	if !serverAbsolute(file) {
		return Path{}, refuse("invalid file path for a file search: it must be absolute on the server")
	}
	// encoding/json decodes a byte that is not UTF-8 as U+FFFD, so no
	// answer's part file could equal such a path.
	if !utf8.ValidString(file) {
		return Path{}, refuse("invalid file path for a file search: it must be valid UTF-8")
	}
	// The captures sent a space as %20; how Plex reads a '+' there is
	// unmeasured. QueryEscape writes a literal '+' as %2B, so none is lost.
	q := "type=" + strconv.Itoa(metadataType) +
		"&file=" + strings.ReplaceAll(url.QueryEscape(file), "+", "%20") +
		"&X-Plex-Container-Start=0&X-Plex-Container-Size=" + strconv.Itoa(fileSearchRows)
	return Path{path: sectionItemsPath(section).path + "?" + q, kind: callByObject}, nil
}

// serverAbsolute reports whether p is absolute on the server's file system,
// which need not be this client's: rooted at "/", at a drive letter's root
// (C:\ or C:/), or at a UNC share (\\host\share), the forms a Windows
// server's paths take.
func serverAbsolute(p string) bool {
	switch {
	case strings.HasPrefix(p, "/"):
		return true
	case strings.HasPrefix(p, `\\`):
		host, rest, _ := strings.Cut(p[2:], `\`)
		share, _, _ := strings.Cut(rest, `\`)
		return host != "" && share != ""
	case len(p) >= 3 && p[1] == ':' && (p[2] == '\\' || p[2] == '/'):
		letter := p[0] | 0x20
		return letter >= 'a' && letter <= 'z'
	}
	return false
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
