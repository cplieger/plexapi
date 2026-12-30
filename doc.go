// Package plexapi is a typed, resilient client for the Plex Media Server HTTP
// API, plus a small plex.tv account client.
//
// [New] builds the server [Client] and [NewTV] the plex.tv [TV] client.
//
// # Security
//
// The X-Plex-Token is a [github.com/cplieger/go/core/masked.Secret] wherever the
// package holds one and travels only in the X-Plex-Token header. Every
// request path must be server-relative. The built-in transports refuse every
// redirect, and [WithCACertPEM] pins a private CA with verification on. A
// client passed with [WithHTTPClient] or [WithTVHTTPClient] keeps its own TLS
// policy and follows no redirect either.
//
// # Resilience
//
// The built-in server transport retries a GET on the statuses httpclient's
// rule accepts and on transient transport errors, honoring Retry-After, and
// never retries a PUT. [Paced] paces the attempts made under its context.
// Bodies are size-capped.
//
// # Errors
//
// No Plex answer reports absence: judge a key gone only from a complete
// [Client.WalkSectionItems] walk of the server [Client.Identity] pinned. A
// 404 is Plex-marked when its first X-Plex-Protocol value is nonempty. An
// [UnknownAnswerError] answers a call whose answer leaves open whether the
// server holds what it named, [ErrRouteNotServed] a marked 404 for an
// unserved route, a [StatusError] every other non-200, an
// [IncompleteReadError] a listing read that stopped short and an [InputError]
// an argument refused before sending.
//
// # Wire model
//
// [MC] is Plex's MediaContainer envelope, [Item] the polymorphic metadata
// item and [FlexInt] a number Plex may send quoted. The path builders carry
// each endpoint's path and read cap, and [Client.FetchMetadata] and its
// siblings decode into types of your own. docs/how-it-works.md covers every
// option, cap and error.
package plexapi
