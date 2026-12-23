// Package plexapi is a typed, resilient client for the Plex Media Server
// HTTP API, plus a small client for the plex.tv account API.
//
// [New] builds the server [Client] and [NewTV] the plex.tv [TV] client.
//
// # Security model
//
// The X-Plex-Token grants full server access, so the client defends it on
// every request:
//
//   - The token is a [github.com/cplieger/go/masked.Secret] wherever the
//     package holds one, so no printer shows it, and it is revealed only
//     into the X-Plex-Token header, never a query string. A caller's proxy
//     function ([WithProxy], [WithTVProxy]) sees a copy of the request
//     without it, and a [WithObserver] observer's records hold no request.
//   - The built-in transports never follow a redirect, because Go forwards
//     custom headers on a cross-origin redirect. A client passed with
//     [WithHTTPClient] or [WithTVHTTPClient] keeps its own redirect policy.
//   - Every request path must be server-relative. An absolute or
//     scheme-relative reference is rejected.
//   - A self-signed Plex works by pinning its CA with [WithCACertPEM], and TLS
//     verification stays on.
//
// # Resilience model
//
// GET requests on the built-in server client retry the answers httpclient's status rule
// accepts (408, 429 and a 5xx other than 501, 505, 506, 508, 510 and 511) and
// transient transport errors with jittered exponential backoff, honoring
// Retry-After. A PUT is never retried, so a change is applied at most once per
// call. Response bodies are size-capped before decode.
//
// # Error model
//
// An [UnknownAnswerError] answers a call whose answer does not say whether
// this server holds what the request named. Its 404 answers a call whose
// path named an object, an item, a section or, on a stream write, a media
// part, and a call the library could not classify ([RawPath],
// [RawListPath]), which is how the call kind's zero value fails closed.
// Its 200 answers a body no read can use. A by-key read answers it when
// the envelope does not hold the asked rating key. A GUID search answers
// it when a match names its show by a key that is no rating key. A read
// through the [MC] envelope answers it for a body carrying no
// MediaContainer at all, which is not an envelope carrying nothing, for a
// body with data after its JSON value, and for a body holding no JSON
// value. Every read with a typed target makes those envelope checks,
// [Client.Identity], [Client.Activities] and the statistics reads
// included, and so does [Client.GetInto]; [Client.Get] decodes
// into the caller's own result and judges no answer's shape, so there
// the caller owns the check. Its IsTransient is true
// only for a read's 404, judged by whether the method is a write, since a
// write's outcome is unknown. [ErrRouteNotServed], wrapped with the method
// and path, answers a 404 for a call the library classified as a route,
// whose path names no object: this server does not serve that route. A
// [StatusError] answers every other non-200, the 401 a missing or wrong
// token gets and a 404 carrying no X-Plex-Protocol header, which either no
// Plex server wrote or an intermediary stripped the header off a genuine
// Plex 404, the two reading the same way (docs/migrating.md). The last two
// of those [IsConfigError] reports. An [ErrAmbiguousGUID],
// wrapped the same way, answers a GUID search whose matches sit under more
// than one show, and a [ResponseTooLargeError] an answer over the read cap
// its call decodes under. An [InputError] answers a call that refused its
// caller's argument before sending anything; [IsInputError] matches it.
//
// An [IncompleteReadError] ends a listing read that did not deliver the rows
// its own answers accounted for, its Stop naming which answer ended the read,
// and [IsIncompleteRead] reports it.
//
// No error reports absence, because no Plex answer marks it: a missing item, an
// unserved route and a refresh of a missing key come back as the same 404 with
// the same body, naming no server. Decide that a key is gone from a complete
// listing walk ([Client.WalkSectionItems]) against the server pinned with
// [Client.Identity]'s MachineIdentifier, never from one answer.
//
// A walk reports what a section listed, and cannot say which server answered
// or whether the section was mounted: no listing answer carries the server's
// identity, so another Plex server behind a wrong base URL walks its own
// section, and a section whose storage is unmounted lists zero rows with a 200,
// which ends a walk from offset 0 with no error where its envelope counts zero
// and on [IncompleteReadError] where that envelope counts more or carries no
// count at all. Pin the server with [Client.Identity]'s MachineIdentifier, and
// read a section that walks empty, or far shorter than before, as a fault to
// investigate rather than as items that went away.
//
// # Wire model
//
// [MC] is Plex's MediaContainer envelope, [Item] the polymorphic metadata item
// and [FlexInt] a numeric field Plex sends as a number or a quoted string. A
// path builder carries its endpoint's path, read cap and what the path names,
// which decides whether a 404 for it is an [UnknownAnswerError] or
// [ErrRouteNotServed], and [Client.FetchMetadata], [Client.FetchMetadataList]
// and [Client.FetchDirectory] decode it into a caller-owned type, with
// [Client.FetchMetadataByKey] reading one item by key under the keyed-answer
// check. [RawPath] builds an unclassified path for an endpoint no builder
// models, [Client.GetInto] is the route-call escape hatch for one with no
// typed method and [Client.Get] the same read into a result of the caller's
// own, and a zero descriptor carries no path, which every call refuses
// before it sends anything, as a row-returning fetcher refuses a path
// resolving to the rowless server root. docs/how-it-works.md covers every
// option, cap and error.
package plexapi
