// Package plexapi is a small client for the HTTP API of Plex Media Server, and
// for the one call of plex.tv that lists a server's shared users.
//
// [New] takes the server's address, a token as a masked.Secret and the
// http.Client that carries the requests. [Client.Identity] reads which server
// answers, [Client.WalkSectionItems] and [Client.WalkHistory] read long lists
// page by page, [Client.Metadata] reads one item, and [Client.SetAudioStream]
// and [Client.SetSubtitleStream] choose a user's tracks. [Client.FetchMetadata]
// and [Client.FetchMetadataByKey] read into types of your own.
//
// The requests go through github.com/cplieger/go/outbound/rest, so its errors
// are this package's too. None shows the token, the address or an argument, and
// none says that an item is gone: Plex never does. The package plextest is a
// fake Plex server for tests.
package plexapi
