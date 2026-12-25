package plexapi

import (
	"context"
	"encoding/xml"
	"net/http"

	"github.com/cplieger/go/core/masked"
	"github.com/cplieger/go/core/xmlx"
	"github.com/cplieger/go/outbound/httpclient"
	"github.com/cplieger/go/outbound/rest"
)

const plexTV = "https://plex.tv"

// TV is a client for the account service plex.tv. Make it with [NewTV]. It is
// safe for concurrent use.
type TV struct{ server *rest.Service }

// NewTV is plex.tv with a user's token. client, opts and [ErrKey] are as for
// [New].
func NewTV(key masked.Secret, client *http.Client, opts ...httpclient.Option) (*TV, error) {
	server, err := connect(plexTV, key, client, opts)
	if err != nil {
		return nil, err
	}
	return &TV{server: server}, nil
}

// SharedServer is a user a server is shared with, and that user's token for it,
// for [Client.ForToken].
type SharedServer struct {
	AccessToken masked.Secret
	UserID      string
	Username    string
}

// maxShared bounds the elements and attributes of an answer, far above what
// anyone shares.
const maxShared = 1 << 19

var notShared = flaw{text: "it is no list of shared servers"}

// SharedServers reads whom the server with this machineIdentifier is shared
// with ([Client.Identity]). plex.tv sometimes answers nothing at all for nobody.
func (t *TV) SharedServers(ctx context.Context, machineIdentifier string) ([]SharedServer, error) {
	if machineIdentifier == "" {
		return nil, refuse("the machine identifier", "is empty")
	}
	r := rest.Request{Route: "/api/servers/{machineIdentifier}/shared_servers", Path: []string{machineIdentifier}}
	var body []byte
	if err := t.server.Do(ctx, r, &body); err != nil {
		return nil, err
	}
	if len(body) == 0 {
		return nil, nil
	}
	var list struct {
		XMLName xml.Name `xml:"MediaContainer"`
		Shared  []struct {
			UserID      string `xml:"userID,attr"`
			Username    string `xml:"username,attr"`
			AccessToken string `xml:"accessToken,attr"`
		} `xml:"SharedServer"`
	}
	if xmlx.Unmarshal(body, &list, maxShared) != nil { // its error can quote the answer, which holds tokens
		return nil, unusable(r, notShared)
	}
	out := make([]SharedServer, len(list.Shared))
	for i, s := range list.Shared {
		out[i] = SharedServer{AccessToken: masked.NewSecret(s.AccessToken), UserID: s.UserID, Username: s.Username}
	}
	return out, nil
}
