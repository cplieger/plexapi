package plextest

import (
	"slices"
	"unicode/utf8"

	"github.com/cplieger/plexapi/v4"
)

// SetIdentity sets the answer to GET / to a copy of *id. Before it, the
// identity is plexapi.ServerIdentity{MachineIdentifier: "plextest"}.
func (s *Server) SetIdentity(id *plexapi.ServerIdentity) {
	v := *id
	s.mu.Lock()
	s.identity = v
	s.mu.Unlock()
}

// SetSections replaces the library sections. A listing of a key no
// section has answers Plex's marked 404.
func (s *Server) SetSections(sections ...plexapi.Section) {
	out := make([]plexapi.Section, len(sections))
	for i, sec := range sections {
		sec.ScannedAt = clonePtr(sec.ScannedAt)
		sec.Locations = slices.Clone(sec.Locations)
		out[i] = sec
	}
	s.mu.Lock()
	s.sections = out
	s.mu.Unlock()
}

// SetItems replaces the items of one section. They are the catalog: the
// section's listings, the item by key and its refresh, what lies below a show
// or a season, and the keys the token check holds. A Part.File that is not UTF-8 fails the test and is
// stored empty.
func (s *Server) SetItems(section string, items ...plexapi.Item) {
	s.tb.Helper()
	out := s.cloneItems(items)
	s.mu.Lock()
	s.items[section] = out
	s.mu.Unlock()
}

// SetSessions replaces the playing items GET /status/sessions lists. They
// are not catalog data. A Part.File that is not UTF-8 fails the test and
// is stored empty.
func (s *Server) SetSessions(items ...plexapi.Item) {
	s.tb.Helper()
	out := s.cloneItems(items)
	s.mu.Lock()
	s.sessions = out
	s.mu.Unlock()
}

// SetHistory replaces the plays GET /status/sessions/history/all lists.
// A row carries only its own fields: no join with the catalog.
func (s *Server) SetHistory(rows ...plexapi.HistoryEntry) {
	out := slices.Clone(rows)
	s.mu.Lock()
	s.history = out
	s.mu.Unlock()
}

// SetAccounts replaces the accounts GET /accounts lists. Before it, the list
// holds the owner alone, plexapi.Account{ID: 1, Name: "Administrator"}, as on
// a new server.
func (s *Server) SetAccounts(accounts ...plexapi.Account) {
	out := slices.Clone(accounts)
	s.mu.Lock()
	s.accounts = out
	s.mu.Unlock()
}

// SetPageCap bounds every listing and history page served from data to n
// rows, a page asked with no window included; 0 or less removes the cap.
// Scripted answers are sent as given.
func (s *Server) SetPageCap(n int) {
	s.mu.Lock()
	s.pageCap = max(n, 0)
	s.mu.Unlock()
}

func (s *Server) cloneItems(items []plexapi.Item) []plexapi.Item {
	s.tb.Helper()
	out := make([]plexapi.Item, len(items))
	for i := range items {
		it := items[i]
		// The wire leaves out an AddedAt or UpdatedAt at 0 or less, which the
		// client reads as 0, so the fake filters and sorts on 0 too.
		it.AddedAt, it.UpdatedAt = max(it.AddedAt, 0), max(it.UpdatedAt, 0)
		it.LastViewedAt = clonePtr(it.LastViewedAt)
		it.ViewCount = clonePtr(it.ViewCount)
		it.User = clonePtr(it.User)
		it.Session = clonePtr(it.Session)
		it.Player = clonePtr(it.Player)
		if ts := it.TranscodeSession; ts != nil {
			c := *ts
			c.TranscodeHwRequested = s.cloneFlag(it.RatingKey, c.TranscodeHwRequested)
			c.TranscodeHwFullPipeline = s.cloneFlag(it.RatingKey, c.TranscodeHwFullPipeline)
			it.TranscodeSession = &c
		}
		it.GUIDs = slices.Clone(it.GUIDs)
		it.Label = slices.Clone(it.Label)
		it.Media = slices.Clone(it.Media)
		for m := range it.Media {
			it.Media[m].Part = slices.Clone(it.Media[m].Part)
			for p := range it.Media[m].Part {
				part := &it.Media[m].Part[p]
				// JSON writes a byte that is not UTF-8 as U+FFFD, so no file search
				// may match such a path: the client could not read it back.
				if !utf8.ValidString(part.File) {
					s.tb.Errorf("plextest: item %q, media %d, part %d: Part.File is not UTF-8, which JSON needs", it.RatingKey, m, p)
					part.File = ""
				}
				part.Size = clonePtr(part.Size)
				part.Stream = slices.Clone(part.Stream)
			}
		}
		out[i] = it
	}
	return out
}

// cloneFlag copies a hardware flag. A flag that decoded from no accepted
// form has no wire value to send, so it is a setup error and is stored as
// nil.
func (s *Server) cloneFlag(key string, f *plexapi.FlexBool) *plexapi.FlexBool {
	s.tb.Helper()
	if f == nil {
		return nil
	}
	if !f.Valid() {
		s.tb.Errorf("plextest: item %q: an invalid TranscodeSession flag has no wire form", key)
		return nil
	}
	return clonePtr(f)
}

func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	c := *p
	return &c
}
