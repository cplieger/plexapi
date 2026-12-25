package plextest

import (
	"bytes"
	"encoding/json"
	"net/http"

	"github.com/cplieger/plexapi/v4"
)

func (s *Server) encode(v any) Answer {
	b, err := json.Marshal(v)
	if err != nil {
		s.tb.Errorf("plextest: encode: %v", err)
		return status(http.StatusInternalServerError)
	}
	return Answer{
		Body:   string(b),
		Header: http.Header{"Content-Type": {"application/json"}, protocolHeader: {protocolVersion}},
	}
}

// tree is v as plexapi's type marshals it, decoded with UseNumber so every
// number keeps its exact digits. plexapi's wire types always marshal.
func tree(v any) map[string]any {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var m map[string]any
	if err := d.Decode(&m); err != nil {
		panic(err)
	}
	return m
}

// project applies the presence rules every route shares: an empty string,
// a null and an empty array are absent; numbers and booleans are written.
func project(v any) map[string]any {
	m := tree(v)
	prune(m)
	return m
}

func prune(v any) bool {
	switch t := v.(type) {
	case nil:
		return true
	case string:
		return t == ""
	case []any:
		for _, x := range t {
			prune(x)
		}
		return len(t) == 0
	case map[string]any:
		for k, x := range t {
			if prune(x) {
				delete(t, k)
			}
		}
	}
	return false
}

var (
	sessionOnly = []string{"User", "Player", "TranscodeSession", "Session", "sessionKey"}
	// Sent only when true: measured for selected and default, a fixture
	// convention for the other three.
	trueOnly = []string{"selected", "default", "forced", "hearingImpaired", "visualImpaired"}
)

// catalogRow is an item as a listing (byKey false) or the item by key
// writes it: no session field. A listing row has no streams, and its
// section's id sits on Plex's container.
func catalogRow(it *plexapi.Item, byKey, guids bool) map[string]any {
	m := tree(it)
	for _, k := range sessionOnly {
		delete(m, k)
	}
	if !guids {
		delete(m, "Guid")
	}
	if !byKey {
		delete(m, "librarySectionID")
	}
	parts(m, func(p map[string]any) {
		delete(p, "decision")
		if !byKey {
			delete(p, "Stream")
		}
	})
	itemRules(m)
	prune(m)
	return m
}

// sessionRow is an item as the sessions route writes it: the Media, Part
// and Stream ids are quoted, as Plex quotes them there.
func sessionRow(it *plexapi.Item) map[string]any {
	m := tree(it)
	parts(m, func(p map[string]any) {
		quote(p)
		each(p["Stream"], quote)
	})
	each(m["Media"], quote)
	if t, ok := m["TranscodeSession"].(map[string]any); ok {
		flag(t, "transcodeHwRequested", it.TranscodeSession.TranscodeHwRequested)
	}
	itemRules(m)
	prune(m)
	return m
}

func historyRow(h plexapi.HistoryEntry) map[string]any {
	m := map[string]any{viewedAt: h.ViewedAt, "accountID": h.AccountID}
	if h.RatingKey != "" {
		m["ratingKey"] = h.RatingKey
	}
	if h.HistoryKey != "" {
		m["historyKey"] = h.HistoryKey
	}
	return m
}

// itemRules drops an addedAt at or below 0, which plexapi's Item documents as
// absent, and the false Stream flags trueOnly names.
func itemRules(m map[string]any) {
	if n, ok := m[addedAt].(json.Number); ok {
		if v, err := n.Int64(); err == nil && v <= 0 {
			delete(m, addedAt)
		}
	}
	parts(m, func(p map[string]any) {
		each(p["Stream"], func(st map[string]any) {
			for _, k := range trueOnly {
				if st[k] == false {
					delete(st, k)
				}
			}
		})
	})
}

func parts(m map[string]any, fn func(map[string]any)) {
	each(m["Media"], func(media map[string]any) { each(media["Part"], fn) })
}

func each(v any, fn func(map[string]any)) {
	list, _ := v.([]any)
	for _, x := range list {
		if m, ok := x.(map[string]any); ok {
			fn(m)
		}
	}
}

func quote(m map[string]any) {
	if n, ok := m["id"].(json.Number); ok {
		m["id"] = string(n)
	}
}

// flag writes a decode-only FlexBool, which marshals as {}: nil is absent.
func flag(m map[string]any, k string, f *plexapi.FlexBool) {
	if f == nil {
		delete(m, k)
		return
	}
	m[k] = f.Bool()
}
