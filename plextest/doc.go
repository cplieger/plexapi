// Package plextest is a fake Plex Media Server for tests of code that
// reads Plex through plexapi. plexapi's own tests run on it, so it answers
// as the client expects Plex to.
//
// # Two doors
//
// New builds the fake and registers its cleanup. URL starts a loopback
// listener on its first call; Transport serves the same fake in process,
// with no socket:
//
//	s := plextest.New(t)
//	c, err := plexapi.New(s.URL(), masked.NewSecret(plextest.Token))
//
//	c, err := plexapi.New("http://plex.test", masked.NewSecret(plextest.Token),
//		plexapi.WithHTTPClient(&http.Client{Transport: s.Transport()}))
//
// A test in a testing/synctest bubble calls New inside the bubble with the
// bubble's t and uses Transport. Cleanup releases every hang, then closes
// the listener; a request held at cleanup ends with a broken connection,
// and a request through the transport after cleanup fails at once.
//
// # Data
//
// The setters take plexapi's own types and store deep copies. The fake
// serves from them: GET / (SetIdentity), GET /library/sections
// (SetSections), GET /library/sections/<key>/all and the item by key with
// its refresh (SetItems), GET /status/sessions (SetSessions) and
// GET /status/sessions/history/all (SetHistory). Every request needs the
// header X-Plex-Token: Token. A wrong token gets Plex's marked 404 for a
// by-key path whose key SetItems does not hold and for a route plexapi
// never reads, and a marked 401 otherwise.
//
// Each answer takes Plex's shape for its endpoint: listing rows carry no
// streams, catalog answers carry no session or history field, and the
// sessions route quotes its Media, Part, Stream and User ids.
//
// # Scripts
//
// Answer, Queue and Hang take a key, "METHOD target". The target is exact,
// query or none, unless its query is exactly "*", which matches the path
// with any query. Lookup tries the exact key's Answer, its Queue, then the
// route's Answer and Queue. Queue claims follow the order requests reach
// their claim, which can differ from the order of Requests.
//
// # Unmodelled requests
//
// A request plexapi can send that the fake does not model fails the test
// unless a script answers it: the script-only routes (children, allLeaves,
// GET /library/all, PUT /library/parts/<id>, /accounts, /media/providers,
// /statistics/*, /activities, /updater/status, /:/prefs, /identity), a
// listing other than a movie section's (no type or type 1) or a show
// section's (no type or type 2, 3 or 4), and a sort other than one
// addedAt or updatedAt key on a listing, or one viewedAt key on history.
// Any other path gets Plex's marked 404 for a route it does not serve.
//
// # Fixture conventions
//
// No recorded Plex answer measures these; a test that relies on another
// behaviour scripts it: the 404-before-401 order on by-key paths other
// than GET /library/metadata/<k>; the echo of a nonzero query-form start
// in offset; a count on an empty window; the query form winning over the
// header form; listing rows carrying Guid only under includeGuids=1;
// history's totalSize counting the filtered rows; the forced,
// hearingImpaired and visualImpaired flags sent only when true; and a
// home-video section listing as a movie section.
package plextest
