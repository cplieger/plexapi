package plexapi

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/url"
	"strconv"

	"github.com/cplieger/go/outbound/rest"
)

var (
	noIdentity = flaw{field: "/MediaContainer/machineIdentifier", text: "it is missing, so nothing says which server answered"}
	noOwner    = flaw{field: "/MediaContainer/Account", text: "it does not hold account 1, the owner's"}
)

// Identity reads which server answers. An answer without a machineIdentifier is
// an *[rest.AnswerError], so a caller that remembers the server never stores "".
func (c *Client) Identity(ctx context.Context) (*ServerIdentity, error) {
	r := rest.Request{Route: "/"}
	id, err := read[ServerIdentity](ctx, c, r)
	if err != nil {
		return nil, err
	}
	if id.MachineIdentifier == "" {
		return nil, unusable(r, noIdentity)
	}
	return id, nil
}

// ownerID is the account Plex keeps for the owner. 0 is a placeholder, and
// /myplex/account cannot stand in: it answers no user name (Plex 1.43.3).
const ownerID = 1

// AdminAccount reads the owner's account on the server, the id that sessions and
// history name them by.
func (c *Client) AdminAccount(ctx context.Context) (*Account, error) {
	r := rest.Request{Route: "/accounts"}
	mc, err := read[struct {
		Account []Account `json:"Account"`
	}](ctx, c, r)
	if err != nil {
		return nil, err
	}
	for _, a := range mc.Account {
		if a.ID == ownerID {
			return &a, nil
		}
	}
	return nil, unusable(r, noOwner)
}

// Providers reads the media providers, with the duration and the storage of each
// library.
func (c *Client) Providers(ctx context.Context) (*MediaProviders, error) {
	return read[MediaProviders](ctx, c, rest.Request{Route: "/media/providers", Query: url.Values{"includeStorage": {"1"}}})
}

func statistics(route string, timespan int) rest.Request {
	return rest.Request{Route: route, Query: url.Values{"timespan": {strconv.Itoa(timespan)}}}
}

// StatisticsResources reads samples of the host's processor and memory use.
// Without Plex Pass it is [ErrRouteNotServed].
func (c *Client) StatisticsResources(ctx context.Context, timespan int) ([]StatisticsResource, error) {
	mc, err := read[struct {
		Samples []StatisticsResource `json:"StatisticsResources"`
	}](ctx, c, statistics("/statistics/resources", timespan))
	if err != nil {
		return nil, err
	}
	return mc.Samples, nil
}

// StatisticsBandwidth reads samples of the bandwidth. Without Plex Pass it is
// [ErrRouteNotServed].
func (c *Client) StatisticsBandwidth(ctx context.Context, timespan int) ([]StatisticsBandwidth, error) {
	mc, err := read[struct {
		Samples []StatisticsBandwidth `json:"StatisticsBandwidth"`
	}](ctx, c, statistics("/statistics/bandwidth", timespan))
	if err != nil {
		return nil, err
	}
	return mc.Samples, nil
}

// Activities reads the tasks the server runs in the background.
func (c *Client) Activities(ctx context.Context) ([]Activity, error) {
	mc, err := read[struct {
		Activity []struct {
			Progress *float64       `json:"progress"`
			Type     string         `json:"type"`
			Context  jsontext.Value `json:"Context"`
		} `json:"Activity"`
	}](ctx, c, rest.Request{Route: "/activities"})
	if err != nil {
		return nil, err
	}
	out := make([]Activity, len(mc.Activity))
	for i, a := range mc.Activity {
		out[i] = Activity{Progress: a.Progress, Type: a.Type, LibrarySectionID: contextSection(a.Context)}
	}
	return out, nil
}

// contextSection reads the section out of an activity's Context, in which Plex
// may put anything: a text or a number, "" for all else.
func contextSection(raw jsontext.Value) string {
	var fields struct {
		ID jsontext.Value `json:"librarySectionID"`
	}
	if json.Unmarshal(raw, &fields) != nil {
		return ""
	}
	id := string(fields.ID)
	switch fields.ID.Kind() {
	case '0':
		return id
	case '"':
		if json.Unmarshal(fields.ID, &id) == nil {
			return id
		}
	}
	return ""
}

// UpdateStatus reads what the server last found when it looked for an update. A
// server without an updater is [ErrRouteNotServed].
func (c *Client) UpdateStatus(ctx context.Context) (*UpdateStatus, error) {
	return read[UpdateStatus](ctx, c, rest.Request{Route: "/updater/status"})
}
