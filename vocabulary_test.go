package plexapi

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestPlayerStateKnown(t *testing.T) {
	for c, word := range map[PlayerState]string{
		PlayerPlaying: "playing", PlayerPaused: "paused", PlayerBuffering: "buffering", PlayerStopped: "stopped",
	} {
		if string(c) != word || !c.Known() {
			t.Errorf("constant %q: want the word %q and Known", c, word)
		}
	}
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

func TestPlayerStateDecodesAsSent(t *testing.T) {
	var p Player
	if err := json.Unmarshal([]byte(`{"state":"Buffering"}`), &p); err != nil {
		t.Fatal(err)
	}
	if p.State != "Buffering" || p.State.Known() {
		t.Errorf("State = %q, Known %v; want the word as sent and not known", p.State, p.State.Known())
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
		{"the first and the last letter", Stream{StreamType: StreamTypeSubtitle, Codec: "AZ"}, "az"},
		{"other letters kept", Stream{StreamType: StreamTypeSubtitle, Codec: "ÀSS"}, "Àss"},
		{"other bytes kept", Stream{StreamType: StreamTypeSubtitle, Codec: "A\xff"}, "a\xff"},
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

func TestSubtitleCodecsMatchRecordedAnswers(t *testing.T) {
	constants := []struct {
		c    SubtitleCodec
		word string
		kind SubtitleKind
	}{
		{SubtitleCodecSRT, "srt", SubtitleText},
		{SubtitleCodecSMI, "smi", SubtitleText},
		{SubtitleCodecVTT, "vtt", SubtitleText},
		{SubtitleCodecWebVTT, "webvtt", SubtitleText},
		{SubtitleCodecMovText, "mov_text", SubtitleText},
		{SubtitleCodecASS, "ass", SubtitleStyled},
		{SubtitleCodecSSA, "ssa", SubtitleStyled},
		{SubtitleCodecPGS, "pgs", SubtitleImage},
		{SubtitleCodecVobSub, "vobsub", SubtitleImage},
		{SubtitleCodecIDX, "idx", SubtitleImage},
		{SubtitleCodecDVB, "dvb_subtitle", SubtitleImage},
	}
	if len(subtitleKinds) != len(constants) {
		t.Errorf("the kind table holds %d words, want the %d constants", len(subtitleKinds), len(constants))
	}
	kinds := map[string]SubtitleKind{}
	for _, tc := range constants {
		if string(tc.c) != tc.word || tc.c.Kind() != tc.kind {
			t.Errorf("constant %q: Kind %v, want the word %q of kind %v", tc.c, tc.c.Kind(), tc.word, tc.kind)
		}
		kinds[tc.word] = tc.kind
	}
	files, err := filepath.Glob(filepath.Join("testdata", "answers", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, f := range files {
		a := loadAnswer(t, strings.TrimSuffix(filepath.Base(f), ".json"))
		if a.Status != 200 || !bytes.HasPrefix(a.Body, []byte("{")) {
			continue
		}
		var raw MC[struct {
			Metadata []struct {
				Media []struct {
					Part []struct {
						Stream []struct {
							Codec      string `json:"codec"`
							StreamType int    `json:"streamType"`
						} `json:"Stream"`
					} `json:"Part"`
				} `json:"Media"`
			} `json:"Metadata"`
		}]
		var mc MC[struct{ Metadata []Item }]
		if err := json.Unmarshal(a.Body, &raw); err != nil {
			t.Fatalf("%s: %v", filepath.Base(f), err)
		}
		if err := json.Unmarshal(a.Body, &mc); err != nil {
			t.Fatalf("%s: %v", filepath.Base(f), err)
		}
		for i, item := range raw.MediaContainer.Metadata {
			for j, m := range item.Media {
				for k, p := range m.Part {
					for l, s := range p.Stream {
						decoded := mc.MediaContainer.Metadata[i].Media[j].Part[k].Stream[l]
						if s.StreamType != 3 {
							if got := decoded.SubtitleCodec(); got != "" {
								t.Errorf("%s: stream type %d: SubtitleCodec() = %q, want empty", filepath.Base(f), s.StreamType, got)
							}
							continue
						}
						seen[s.Codec] = true
						want, ok := kinds[s.Codec]
						if !ok {
							t.Errorf("%s: recorded subtitle word %q has no constant", filepath.Base(f), s.Codec)
						}
						if got := decoded.SubtitleCodec(); string(got) != s.Codec || got.Kind() != want {
							t.Errorf("%s: recorded %q: SubtitleCodec() = %q of kind %v, want kind %v", filepath.Base(f), s.Codec, got, got.Kind(), want)
						}
					}
				}
			}
		}
	}
	for c := range subtitleKinds {
		if !seen[string(c)] {
			t.Errorf("codec constant %q is in no recorded answer", c)
		}
	}
}
