package plexapi

import (
	"strconv"

	"github.com/cplieger/go/outbound/rest"
)

// Plex reads a filter such as viewedAt>=N only with its comparator unescaped
// and written once. Any other form it ignores and answers the whole list, so
// the filters stand in the route, which goes out as it is written.

// maxList is the longest answer of a library list, in bytes. One row is 2.7 KB
// on average (testdata/README.md). Any other answer may have rest's 10 MiB: for
// the history that turns a filter Plex ignored into an error.
const maxList = 40 << 20

// Path is a list of items, for [Client.FetchMetadata].
type Path struct{ request rest.Request }

// SessionsPath is what plays now.
func SessionsPath() Path { return Path{rest.Request{Route: "/status/sessions"}} }

// HistoryPath is what was played at or after sinceUnix, newest first.
func HistoryPath(sinceUnix int64) Path {
	return Path{rest.Request{
		Route: "/status/sessions/history/all?sort=viewedAt:desc&viewedAt>={since}",
		Path:  []string{strconv.FormatInt(sinceUnix, 10)},
	}}
}

// RecentlyAddedPath is what was added to a section at or after sinceUnix, newest
// first, of one metadata type such as [MetadataTypeEpisode]. Plex keeps the time
// when a file is replaced by a better one, so that is not in it.
func RecentlyAddedPath(section RatingKey, metadataType int, sinceUnix int64) (Path, error) {
	if err := section.Validate(); err != nil {
		return Path{}, err
	}
	return Path{rest.Request{
		Route: "/library/sections/{section}/all?type={type}&sort=addedAt:desc&addedAt>={since}&includeGuids=1",
		Path:  []string{section.String(), strconv.Itoa(metadataType), strconv.FormatInt(sinceUnix, 10)},
		Max:   maxList,
	}}, nil
}

// ChildrenPath is what is directly under an item: the seasons of a show or the
// episodes of a season. An empty list says nothing about the item.
func ChildrenPath(key RatingKey) (Path, error) {
	return under("/library/metadata/{key}/children", key)
}

// AllLeavesPath is every episode of a show.
func AllLeavesPath(key RatingKey) (Path, error) {
	return under("/library/metadata/{key}/allLeaves", key)
}

func under(route string, key RatingKey) (Path, error) {
	if err := key.Validate(); err != nil {
		return Path{}, err
	}
	return Path{rest.Request{Route: route, Path: []string{key.String()}}}, nil
}
