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
// REQUESTING TOKEN's user, and a library read returns the reading token's own
// selection. Selecting for another user requires that user's token — use
// ForToken. Mutations are applied at most once (never retried).
//
// A 404 Plex wrote is *UnknownAnswerError: the path names a media part, so the
// answer says this server does not hold that part, the write did not happen,
// and nothing about the part being gone. It is not [ErrRouteNotServed], so a
// caller degrading on an unserved route does not swallow a failed write.
func (c *Client) SetAudioStream(ctx context.Context, sel StreamSelection) error {
	return c.put(ctx, fmt.Sprintf("/library/parts/%d?audioStreamID=%d&allParts=1", sel.PartID, sel.StreamID), callByObject)
}

// SetSubtitleStream selects the subtitle stream for a media part. Same
// user-scoping and 404 contract as SetAudioStream.
func (c *Client) SetSubtitleStream(ctx context.Context, sel StreamSelection) error {
	return c.put(ctx, fmt.Sprintf("/library/parts/%d?subtitleStreamID=%d&allParts=1", sel.PartID, sel.StreamID), callByObject)
}

// DisableSubtitles turns subtitles off for a media part (stream ID 0).
func (c *Client) DisableSubtitles(ctx context.Context, partID int) error {
	return c.SetSubtitleStream(ctx, StreamSelection{PartID: partID, StreamID: 0})
}
