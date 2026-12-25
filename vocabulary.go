package plexapi

// PlayerState is the state word Plex sends for a session's [Player]. A word
// outside the four constants decodes as sent; Known tells them apart.
type PlayerState string

// The player states Plex sends.
const (
	PlayerPlaying   PlayerState = "playing"
	PlayerPaused    PlayerState = "paused"
	PlayerBuffering PlayerState = "buffering"
	PlayerStopped   PlayerState = "stopped"
)

// Known reports whether s is one of the four player states.
func (s PlayerState) Known() bool {
	switch s {
	case PlayerPlaying, PlayerPaused, PlayerBuffering, PlayerStopped:
		return true
	}
	return false
}

// SubtitleCodec is the codec word Plex sends for a subtitle stream, in
// lowercase ASCII as [Stream.SubtitleCodec] returns it.
type SubtitleCodec string

// SubtitleKind is what a subtitle codec carries: text, the ASS and SSA family
// of styled text, or images.
type SubtitleKind int

// The subtitle kinds. SubtitleText is a text format other than ASS and SSA,
// which can still carry some formatting. SubtitleUnknown is the kind of a
// word Plex is not known to send.
const (
	SubtitleUnknown SubtitleKind = iota
	SubtitleText
	SubtitleStyled
	SubtitleImage
)

// subtitleKinds are the words Plex Media Server sends, each recorded from a
// server's answer (testdata/README.md).
var subtitleKinds = map[SubtitleCodec]SubtitleKind{
	"srt":          SubtitleText,
	"smi":          SubtitleText,
	"vtt":          SubtitleText,
	"webvtt":       SubtitleText,
	"mov_text":     SubtitleText,
	"ass":          SubtitleStyled,
	"ssa":          SubtitleStyled,
	"pgs":          SubtitleImage,
	"vobsub":       SubtitleImage,
	"idx":          SubtitleImage,
	"dvb_subtitle": SubtitleImage,
}

// Kind returns the kind of c, or SubtitleUnknown for any other word.
func (c SubtitleCodec) Kind() SubtitleKind { return subtitleKinds[c] }

// SubtitleCodec returns the codec word of a subtitle stream with its ASCII
// letters lowercased and every other byte kept, and "" for any other stream.
func (s *Stream) SubtitleCodec() SubtitleCodec {
	if !s.IsSubtitle() {
		return ""
	}
	b := []byte(s.Codec)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return SubtitleCodec(b)
}
