package plexapi

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestPlayerStateKnown(t *testing.T) {
	for word, want := range map[PlayerState]bool{
		"playing":   true,
		"paused":    true,
		"buffering": true,
		"stopped":   true,
		"":          false,
		"Playing":   false,
		"stopping":  false,
	} {
		if got := word.Known(); got != want {
			t.Errorf("PlayerState(%q).Known() = %v, want %v", word, got, want)
		}
	}
}

func TestStreamSubtitleCodec(t *testing.T) {
	for _, tc := range []struct {
		name   string
		stream Stream
		want   SubtitleCodec
	}{
		{"a subtitle word as sent", Stream{StreamType: StreamTypeSubtitle, Codec: "srt"}, "srt"},
		{"ASCII letters lowercased", Stream{StreamType: StreamTypeSubtitle, Codec: "DVB_Subtitle"}, "dvb_subtitle"},
		{"other letters kept", Stream{StreamType: StreamTypeSubtitle, Codec: "ÀSS"}, "Àss"},
		{"an audio stream", Stream{StreamType: StreamTypeAudio, Codec: "srt"}, ""},
		{"a video stream", Stream{StreamType: StreamTypeVideo, Codec: "pgs"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.stream.SubtitleCodec(); got != tc.want {
				t.Errorf("SubtitleCodec() = %q, want %q", got, tc.want)
			}
		})
	}
	if got := SubtitleCodec("SRT").Kind(); got != SubtitleUnknown {
		t.Errorf(`SubtitleCodec("SRT").Kind() = %v, want SubtitleUnknown: Kind reads the lowercased word`, got)
	}
}

// TestSubtitleCodecsMatchRecordedAnswers holds the codec constants to the
// recorded answers both ways: every subtitle word a recorded Plex answer
// carries has a constant of the kind testdata/README.md gives it, and every
// constant was recorded.
func TestSubtitleCodecsMatchRecordedAnswers(t *testing.T) {
	kinds := map[SubtitleCodec]SubtitleKind{
		"srt": SubtitleText, "smi": SubtitleText, "vtt": SubtitleText, "webvtt": SubtitleText, "mov_text": SubtitleText,
		"ass": SubtitleStyled, "ssa": SubtitleStyled,
		"pgs": SubtitleImage, "vobsub": SubtitleImage, "idx": SubtitleImage, "dvb_subtitle": SubtitleImage,
	}
	files, err := filepath.Glob(filepath.Join("testdata", "answers", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	seen := map[SubtitleCodec]bool{}
	for _, f := range files {
		a := loadAnswer(t, strings.TrimSuffix(filepath.Base(f), ".json"))
		if a.Status != 200 || !strings.HasPrefix(a.Body, "{") {
			continue
		}
		var mc MC[struct{ Metadata []Item }]
		if err := json.Unmarshal([]byte(a.Body), &mc); err != nil {
			t.Fatalf("%s: %v", filepath.Base(f), err)
		}
		for _, item := range mc.MediaContainer.Metadata {
			for _, m := range item.Media {
				for _, p := range m.Part {
					for _, s := range p.Stream {
						if !s.IsSubtitle() {
							continue
						}
						c := s.SubtitleCodec()
						seen[c] = true
						want, ok := kinds[c]
						if !ok {
							t.Errorf("%s: subtitle word %q is not in the recorded table", filepath.Base(f), c)
						}
						if got := c.Kind(); got != want {
							t.Errorf("%s: %q.Kind() = %v, want %v", filepath.Base(f), c, got, want)
						}
					}
				}
			}
		}
	}
	for c := range subtitleKinds {
		if !seen[c] {
			t.Errorf("codec constant %q is in no recorded answer", c)
		}
	}
	for c := range kinds {
		if !seen[c] {
			t.Errorf("recorded table word %q is in no recorded answer", c)
		}
	}
}
