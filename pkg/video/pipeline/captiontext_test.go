package pipeline

import (
	"encoding/binary"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/obinnaokechukwu/ffgo"
	"github.com/obinnaokechukwu/ffgo/avcodec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mediactl/clusterplex/pkg/video"
)

func TestACaptionScreenIsDrawnAsItsPlainLines(t *testing.T) {
	// cc_dec's screens: an ASS event per change, each row placed on its
	// 384x288 grid with its style's tags.
	for name, c := range map[string]struct {
		ass, text string
		top       bool
	}{
		"one row at the foot": {`3,0,Default,,0,0,0,,{\an7}{\pos(38,243)}HELLO`, "HELLO", false},
		"two rows, an indent and a style's tags": {
			`4,0,Default,,0,0,0,,{\an7}{\pos(38,228)}\h\h{\i1}Who here{\i0} remembers\N{\an7}{\pos(38,243)}{\c&H00FFFF&}{\3c&H000000&}the period?`,
			"Who here remembers\nthe period?", false,
		},
		"a row at the top":           {`5,0,Default,,0,0,0,,{\an7}{\pos(96,28)}NEWS AT 11`, "NEWS AT 11", true},
		"commas in the text":         {`6,0,Default,,0,0,0,,{\an7}{\pos(38,243)}OKAY, SO, TAKE, A, LOOK, NOW, AT, IT`, "OKAY, SO, TAKE, A, LOOK, NOW, AT, IT", false},
		"glyphs the face lacks":      {`7,0,Default,,0,0,0,,{\an7}{\pos(38,243)}♪ LA LA ♪ ┌█┘`, "# LA LA # + +", false},
		"an erased screen":           {``, ``, false},
		"an event with no prefix":    {`{\an7}{\pos(38,28)}TOP`, "TOP", true},
		"an empty row at the top":    {`8,0,Default,,0,0,0,,{\an7}{\pos(38,28)}\h\h`, ``, false},
		"rows apart, joined in turn": {`9,0,Default,,0,0,0,,{\an7}{\pos(38,197)}ONE\N{\an7}{\pos(38,243)}TWO`, "ONE\nTWO", false},
	} {
		t.Run(name, func(t *testing.T) {
			text, top := captionText(c.ass)
			assert.Equal(t, c.text, text)
			assert.Equal(t, c.top, top)
		})
	}
}

func TestAnASSColourIsDrawtexts(t *testing.T) {
	for in, want := range map[string]string{
		"&H00FFFFFF":  "0xFFFFFF@1.000", // Plex's text
		"&H00020713":  "0x130702@1.000", // its outline, BGR
		"&HCC000000":  "0x000000@0.200", // its shadow, 80% transparent
		"&HFFFFFF&":   "0xFFFFFF@1.000",
		"&h0000ff00&": "0x00FF00@1.000",
	} {
		got, err := assColour(in)
		require.NoError(t, err, in)
		assert.Equal(t, want, got, in)
	}
	for _, bad := range []string{"white", "&H", "&HGG000000"} {
		_, err := assColour(bad)
		assert.Error(t, err, bad)
	}
}

// face is a font of nothing but the head, hhea and OS/2 tables metricsOf
// reads: Noto Sans Medium's figures, its OS/2 typo metrics in use or not.
func face(useTypo bool) []byte {
	head, hhea, os2 := make([]byte, 54), make([]byte, 36), make([]byte, 96)
	be := binary.BigEndian
	be.PutUint16(head[18:], 1000)
	be.PutUint16(hhea[4:], 1069)
	be.PutUint16(hhea[6:], uint16(0x10000-293)) // descender, negative
	be.PutUint16(hhea[8:], 0)
	if useTypo {
		be.PutUint16(os2[62:], 1<<7|1<<6)
	}
	be.PutUint16(os2[68:], 1100)
	be.PutUint16(os2[70:], uint16(0x10000-300))
	be.PutUint16(os2[72:], 0)
	be.PutUint16(os2[74:], 1124)
	be.PutUint16(os2[76:], 395)
	tables := []struct {
		tag  string
		data []byte
	}{{"OS/2", os2}, {"head", head}, {"hhea", hhea}}
	b := make([]byte, 12+16*len(tables))
	be.PutUint32(b, 0x00010000)
	be.PutUint16(b[4:], uint16(len(tables)))
	for i, tb := range tables {
		rec := b[12+16*i:]
		copy(rec, tb.tag)
		be.PutUint32(rec[8:], uint32(len(b)))
		be.PutUint32(rec[12:], uint32(len(tb.data)))
		b = append(b, tb.data...)
	}
	return b
}

func TestAFontsHeightsAreReadFromItsTables(t *testing.T) {
	// libass sizes a face by its Windows height; FreeType spaces drawtext's
	// lines by its typo metrics where the face says to use them, else hhea.
	m, err := parseMetrics(face(true))
	require.NoError(t, err)
	assert.InDelta(t, 1.519, m.heightEm, 1e-9)
	assert.InDelta(t, 1.4, m.lineEm, 1e-9)
	m, err = parseMetrics(face(false))
	require.NoError(t, err)
	assert.InDelta(t, 1.362, m.lineEm, 1e-9)

	_, err = parseMetrics(face(true)[:40])
	assert.Error(t, err, "a font cut short")
	_, err = parseMetrics(nil)
	assert.Error(t, err)
}

func TestTheCopiedSubtitleIsPlexsIndexOrTheOneBefore(t *testing.T) {
	// Hallmark's streams as FFmpeg reads the session's segments; Plex
	// counts the eia_608 stream it makes of the captions before the
	// subtitle, and copies it as 0:4.
	hallmark := []*ffgo.StreamInfo{
		{Index: 0, Type: ffgo.MediaTypeVideo, Codec: "h264"},
		{Index: 1, Type: ffgo.MediaTypeAudio, Codec: "aac", Language: "eng"},
		{Index: 2, Type: ffgo.MediaTypeAudio, Codec: "aac", Language: "spa"},
		{Index: 3, Type: ffgo.MediaTypeSubtitle, Codec: "dvb_subtitle", Language: "eng"},
	}
	two := slices.Concat(hallmark, []*ffgo.StreamInfo{{Index: 4, Type: ffgo.MediaTypeSubtitle, Codec: "dvb_subtitle", Language: "spa"}})
	// The session's segments as Plex's grabber writes them: no stream
	// metadata, so the TS muxer tags the subtitle "und".
	grabbed := slices.Clone(hallmark)
	grabbed[3] = &ffgo.StreamInfo{Index: 3, Type: ffgo.MediaTypeSubtitle, Codec: "dvb_subtitle", Language: "und"}
	// A subtitle further on than Plex's index or the one before it.
	further := []*ffgo.StreamInfo{
		{Index: 0, Type: ffgo.MediaTypeVideo, Codec: "h264"},
		{Index: 1, Type: ffgo.MediaTypeAudio, Codec: "aac"},
		{Index: 2, Type: ffgo.MediaTypeData, Codec: "bin_data"},
		{Index: 3, Type: ffgo.MediaTypeData, Codec: "bin_data"},
		{Index: 4, Type: ffgo.MediaTypeAudio, Codec: "aac"},
		{Index: 5, Type: ffgo.MediaTypeData, Codec: "bin_data"},
		{Index: 6, Type: ffgo.MediaTypeSubtitle, Codec: "dvb_subtitle", Language: "eng"},
	}
	for name, c := range map[string]struct {
		streams []*ffgo.StreamInfo
		want    video.SubtitleOut
		index   int // -1: refused
	}{
		"past the captions Plex counts":     {hallmark, video.SubtitleOut{Stream: 4, Language: "eng"}, 3},
		"where Plex counts no captions":     {hallmark, video.SubtitleOut{Stream: 3, Language: "eng"}, 3},
		"its index another language's":      {two, video.SubtitleOut{Stream: 4, Language: "eng"}, 3},
		"the last of two":                   {two, video.SubtitleOut{Stream: 5, Language: "spa"}, 4},
		"no language asked":                 {hallmark, video.SubtitleOut{Stream: 4}, 3},
		"tagged und, as the grabber writes": {grabbed, video.SubtitleOut{Stream: 4, Language: "eng"}, 3},
		"the language in capitals":          {hallmark, video.SubtitleOut{Stream: 4, Language: "ENG"}, 3},
		"the only one, further on":          {further, video.SubtitleOut{Stream: 4, Language: "eng"}, 6},
		"two further on":                    {slices.Concat(further, []*ffgo.StreamInfo{{Index: 7, Type: ffgo.MediaTypeSubtitle, Codec: "dvb_teletext"}}), video.SubtitleOut{Stream: 4, Language: "eng"}, -1},
		"Plex's index an audio stream's":    {hallmark, video.SubtitleOut{Stream: 2, Language: "eng"}, 3},
		"no subtitle in the language":       {hallmark, video.SubtitleOut{Stream: 4, Language: "fra"}, -1},
		"a subtitle MPEG-TS cannot carry": {[]*ffgo.StreamInfo{
			{Index: 0, Type: ffgo.MediaTypeVideo, Codec: "h264"},
			{Index: 1, Type: ffgo.MediaTypeSubtitle, Codec: "hdmv_pgs_subtitle", Language: "eng"},
		}, video.SubtitleOut{Stream: 1, Language: "eng"}, -1},
	} {
		t.Run(name, func(t *testing.T) {
			s, err := subtitleStream(c.streams, c.want)
			if c.index < 0 {
				require.ErrorIs(t, err, video.ErrShape)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, c.index, s.Index)
		})
	}

	// A refusal names what the worker saw, so the log can say why.
	_, err := subtitleStream(hallmark, video.SubtitleOut{Stream: 4, Language: "fra"})
	require.ErrorIs(t, err, video.ErrShape)
	assert.ErrorContains(t, err, "the input: 0 video h264, 1 audio aac eng, 2 audio aac spa, 3 subtitle dvb_subtitle eng")
}

// requireFFmpeg skips a test that needs FFmpeg's libraries, unless make
// test-native asked for the ffgo suites to run for real.
func requireFFmpeg(t *testing.T) {
	t.Helper()
	if err := ffgo.Init(); err != nil {
		if os.Getenv("CLUSTERPLEX_REQUIRE_FFGO") == "1" {
			t.Fatalf("FFmpeg: %v", err)
		}
		t.Skipf("FFmpeg: %v", err)
	}
}

func TestACopiedSubtitlesDecodeTimesOnlyRise(t *testing.T) {
	// Hallmark's DVB subtitles step back about 0.6 s every few seconds,
	// which the TS muxer refuses: the packet is moved to just past the
	// last, its display kept. One before the output's start stands from it.
	requireFFmpeg(t)
	tb := ffgo.NewRational(1, 90000)
	queuedTimes := func(start time.Duration, pts ...int64) []int64 {
		c := &cutter{scopy: &ffgo.StreamInfo{TimeBase: tb}}
		defer c.close()
		for _, v := range pts {
			p, err := ffgo.NewPacketFromData([]byte{0x20, 0x00, 0xff})
			require.NoError(t, err)
			avcodec.SetPacketPTS(p.Raw(), v)
			avcodec.SetPacketDTS(p.Raw(), v)
			require.NoError(t, c.subtitle(p, 0, start))
			_ = p.Free()
		}
		var got []int64
		for _, q := range c.sq {
			require.Equal(t, q.p.PTS(), q.p.DTS())
			got = append(got, q.p.PTS())
		}
		return got
	}
	assert.Equal(t, []int64{90000, 180000, 180001, 270000}, queuedTimes(0, 90000, 180000, 126000, 270000))
	assert.Equal(t, []int64{180000, 180001, 270000}, queuedTimes(2*time.Second, 90000, 150000, 270000))
}
