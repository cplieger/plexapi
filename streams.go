package plexapi

import (
	"context"
	"fmt"

	"github.com/cplieger/go/httpclient/v2"
)

// StreamSelection names which stream to select on which media part. The two
// IDs are a struct rather than two adjacent ints because a transposition
// type-checked and produced a request against a part that does not exist,
// detectable only after the round trip.
//
// Both fields are required. A part below 1, a stream below 0 or an audio stream 0
// cannot exist, so a call with one is an [InputError] and sends nothing.
type StreamSelection struct {
	// PartID is the media part whose stream selection changes (Part.ID).
	PartID int
	// StreamID is the stream to select (Stream.ID). Zero disables the track
	// for a subtitle selection; see DisableSubtitles for the named form.
	StreamID int
}

// SetAudioStream selects the audio stream for a media part.
//
// Plex stores stream selection per user: a write is recorded against the
// REQUESTING TOKEN's user, a read returns the reading token's own, and
// selecting for another takes that user's token (ForToken). The built-in
// retry loop never resends the PUT. Its 404 reads by the X-Plex-Protocol
// header: with a nonempty one *UnknownAnswerError, never [ErrRouteNotServed]
// since its path names a part, and not transient, so re-ask the part;
// without one a [StatusError]. A 200 with content and without that header, such
// as a proxy's sign-in page, is *UnknownAnswerError too. [httpclient.IsTransient]
// is false for every error of a track change, a refused connection included: read the
// item before you change it again. Ask it about the error returned, since a
// [StatusError] below that one judges its status alone.
func (c *Client) SetAudioStream(ctx context.Context, sel StreamSelection) error {
	return c.selectStream(ctx, "audioStreamID", 1, sel)
}

// SetSubtitleStream selects the subtitle stream for a media part. Same
// user-scoping and answer contract as SetAudioStream.
func (c *Client) SetSubtitleStream(ctx context.Context, sel StreamSelection) error {
	return c.selectStream(ctx, "subtitleStreamID", 0, sel)
}

// selectStream refuses a stream below lowest.
func (c *Client) selectStream(ctx context.Context, param string, lowest int, sel StreamSelection) error {
	if sel.PartID < 1 || sel.StreamID < lowest {
		return refuse("invalid stream selection: part %d, stream %d", sel.PartID, sel.StreamID)
	}
	err := c.put(ctx, fmt.Sprintf("/library/parts/%d?%s=%d&allParts=1", sel.PartID, param, sel.StreamID), callByObject)
	if err != nil {
		// Plex may have made the change, and sent again it could undo a newer one.
		return httpclient.Permanent(err)
	}
	return nil
}

// DisableSubtitles turns subtitles off for a media part (stream ID 0).
func (c *Client) DisableSubtitles(ctx context.Context, partID int) error {
	return c.SetSubtitleStream(ctx, StreamSelection{PartID: partID, StreamID: 0})
}
