package plexapi

import (
	"context"
	"net/url"
	"strconv"

	"github.com/cplieger/go/outbound/rest"
)

// StreamSelection is one stream of one media part. The two are named so that
// they cannot be swapped by mistake.
type StreamSelection struct {
	PartID   int // [Part].ID
	StreamID int // [Stream].ID; 0 turns the subtitles off
}

// SetAudioStream chooses the audio stream of a media part for the user whose
// token the Client has ([Client.ForToken]). It is sent once. After a 404 read
// the item again: Plex answers it for a part it does not hold.
func (c *Client) SetAudioStream(ctx context.Context, sel StreamSelection) error {
	return c.selectStream(ctx, "audioStreamID", sel)
}

// SetSubtitleStream chooses the subtitle stream of a media part, as
// [Client.SetAudioStream] does.
func (c *Client) SetSubtitleStream(ctx context.Context, sel StreamSelection) error {
	return c.selectStream(ctx, "subtitleStreamID", sel)
}

func (c *Client) selectStream(ctx context.Context, kind string, sel StreamSelection) error {
	return c.put(ctx, rest.Request{
		Route: "/library/parts/{part}",
		Path:  []string{strconv.Itoa(sel.PartID)},
		Query: url.Values{kind: {strconv.Itoa(sel.StreamID)}, "allParts": {"1"}},
	})
}
