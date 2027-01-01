// Package plextest is a fake Plex Media Server for tests of code that
// reads Plex through plexapi, which runs its own tests on it.
//
// New builds the fake and registers its cleanup. URL starts a loopback
// listener on its first call. Transport serves the same fake in process,
// with no socket; a test in a testing/synctest bubble calls New inside the
// bubble and uses it. Every request needs the header X-Plex-Token: Token.
//
// The setters take plexapi's own types and store deep copies, from which
// the fake serves the identity, the sections, their listings, the item by key
// and its refresh, what lies below it, the accounts, the sessions and the history, in Plex's
// shape for each endpoint. A TranscodeSession flag or a Part.File with no
// wire form fails the test at its setter.
//
// Answer, Queue and Hang script a request by its key, "METHOD target",
// before the data. The target is exact unless its query is exactly "*",
// which matches the path with any query.
//
// Unless a script answers it, a request with the fake's token that the
// fake does not model fails the test and answers a marked 500: a query
// term or value a data route does not read, a listing or history window
// header the query does not override that is sent twice or holds no row
// count, a listing of a section kind it does not list, or a script-only
// route. An unscripted route it does not serve gets Plex's marked 404.
//
// The rules, shapes and unmeasured conventions are in
// https://github.com/escarcelle/plexapi/blob/dev/docs/testing.md.
package plextest
