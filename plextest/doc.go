// Package plextest is a fake Plex Media Server for tests of code that
// reads Plex through plexapi. plexapi's own tests run on it, so it answers
// as the client expects Plex to.
//
// New builds the fake and registers its cleanup. URL starts a loopback
// listener on its first call. Transport serves the same fake in process,
// with no socket, and a test in a testing/synctest bubble calls New inside
// the bubble and uses Transport. Every request needs the header
// X-Plex-Token: Token.
//
// The setters take plexapi's own types and store deep copies. The fake
// serves the identity, the sections, each section's listings, the item by
// key and its refresh, the sessions and the history from them, each in
// Plex's shape for its endpoint. A TranscodeSession flag that decoded from
// no accepted form, or a Part.File that is not UTF-8, has no wire form and
// fails the test at its setter.
//
// Answer, Queue and Hang script a request by its key, "METHOD target",
// before the data. The target is exact unless its query is exactly "*",
// which matches the path with any query. Requests lists every request
// line in arrival order.
//
// Unless a script answers it, a request with the fake's token fails the
// test and answers a marked 500 when it is a data request with a query
// term or value the fake does not model, a listing or history read with a
// window header the query does not override that is sent twice or holds
// no row count, a listing of a section kind the fake does not list, or a
// request to a script-only route. Any other path gets Plex's marked 404
// for a route it does not serve.
//
// The rules, each endpoint's shape and the conventions no recorded Plex
// answer measures are in
// https://github.com/cplieger/plexapi/blob/dev/docs/testing.md.
package plextest
