package plexapi

import (
	"context"
	"fmt"
)

// StreamSelection names which stream to select on which media part. The two
// IDs are a struct rather than two adjacent ints because a transposition
// type-checked and produced a request against a part that does not exist,
// detectable only after the round trip.
//
// Both fields are required. The zero value selects nothing meaningful: part 0
// is not a Plex part id, so a zero StreamSelection reaches the server and is
// refused there rather than silently retargeting.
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
// as a proxy's sign-in page, is *UnknownAnswerError too.
func (c *Client) SetAudioStream(ctx context.Context, sel StreamSelection) error {
	return c.put(ctx, fmt.Sprintf("/library/parts/%d?audioStreamID=%d&allParts=1", sel.PartID, sel.StreamID), callByObject)
}

// SetSubtitleStream selects the subtitle stream for a media part. Same
// user-scoping and answer contract as SetAudioStream.
func (c *Client) SetSubtitleStream(ctx context.Context, sel StreamSelection) error {
	return c.put(ctx, fmt.Sprintf("/library/parts/%d?subtitleStreamID=%d&allParts=1", sel.PartID, sel.StreamID), callByObject)
}

// DisableSubtitles turns subtitles off for a media part (stream ID 0).
func (c *Client) DisableSubtitles(ctx context.Context, partID int) error {
	return c.SetSubtitleStream(ctx, StreamSelection{PartID: partID, StreamID: 0})
}
