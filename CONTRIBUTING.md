# Contributing to plexapi

The [shared rules](https://github.com/cplieger/.github/blob/main/CONTRIBUTING.md) for commits, releases, synced files and checks apply here.

## Rules

- Send every read of the server through `read`, which wants Plex's envelope, and every write through `Client.put`.
- An error says fixed words, a route as it is written, a status code or a count, and nothing else. The server's text and address, an argument and the token stay out.
- Name what makes an answer unusable as a `flaw`, with the place and fixed words, and return it through `unusable`.
- Write a filter such as `viewedAt>={since}` into the route. Plex ignores one whose comparator is escaped.
- Record a behaviour before you rely on it. `testdata/README.md` says how a recording is scrubbed and what is still open.
