package pipeline_test

import (
	"bytes"
	"math/bits"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/obinnaokechukwu/ffgo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mediactl/clusterplex/pkg/video"
	"github.com/mediactl/clusterplex/pkg/video/pipeline"
)

// hallmarkTS is 6 s shaped as Live TV's Hallmark Channel reaches the
// worker (talos, 2026-12-08): H.264, AAC in English and in Spanish, and
// DVB subtitles, a box from 1 s to 3 s, in English if tagged, else with
// no stream metadata, as Plex's grabber writes the session's segments
// (the TS muxer then tags the subtitle "und").
func hallmarkTS(t *testing.T, tagged bool) string {
	t.Helper()
	box := red
	box.start, box.end, box.x, box.y, box.w, box.h = time.Second, 3*time.Second, 100, 300, 64, 32
	meta := []string{"-map_metadata", "-1"}
	if tagged {
		meta = []string{"-metadata:s:a:0", "language=eng", "-metadata:s:a:1", "language=spa", "-metadata:s:s:0", "language=eng"}
	}
	args := []string{
		"-copyts",
		"-f", "lavfi", "-i", "testsrc2=size=640x360:rate=25",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000",
		"-f", "lavfi", "-i", "sine=frequency=660:sample_rate=48000",
		"-i", writeSup(t, 640, 360, box),
		"-t", "6", "-map", "0:v", "-map", "1:a", "-map", "2:a", "-map", "3:s",
		"-c:v", "libx264", "-preset", "ultrafast", "-g", "25", "-pix_fmt", "yuv420p", "-c:a", "aac", "-c:s", "dvbsub",
	}
	args = append(append(args, meta...), "-f", "mpegts")
	return makeClip(t, filepath.Join(t.TempDir(), "hallmark.ts"), args...)
}

// subtitlePackets is how many subtitle packets the file at path holds.
func subtitlePackets(t *testing.T, path string) int {
	t.Helper()
	out, err := exec.Command("ffprobe", "-v", "error", "-select_streams", "s",
		"-show_entries", "packet=pts", "-of", "csv=p=0", path).Output()
	require.NoError(t, err)
	return len(strings.Fields(string(out)))
}

func TestADVBSubtitleIsCopiedIntoTheSegments(t *testing.T) {
	// livetv-hls-dvbsub: Plex copies the channel's subtitles as 0:4, past
	// the eia_608 stream it counts; the segments carry them as their third
	// stream, every packet, and each list line reports its end.
	need(t)
	for name, tagged := range map[string]bool{"tagged English": true, "with no metadata, as the grabber writes it": false} {
		t.Run(name, func(t *testing.T) {
			ts := hallmarkTS(t, tagged)
			job := shapeJob(t, "livetv-hls-dvbsub", "")
			require.Equal(t, &video.SubtitleOut{Stream: 4, Language: "eng"}, job.Subtitle)
			job.Inputs[0] = video.Input{Path: ts}
			job.Audio = &video.AudioOut{Stream: 1, Copy: true, Language: "eng"}
			job.Video.Width, job.Video.Height, job.Video.FrameRate = 640, 360, video.Rational{Num: 25, Den: 1}

			r := &recorder{}
			require.NoError(t, pipeline.Run(t.Context(), job, cpu, r))
			require.NotEmpty(t, r.segments)
			var all bytes.Buffer
			for _, s := range r.segments {
				require.Len(t, s.Streams, 3, s.Name)
				assert.Equal(t, 2, s.Streams[2].Stream, s.Name)
				assert.Len(t, strings.Split(strings.TrimSpace(video.SegmentListLine(s.SegmentTimes)), ","), 6, s.Name)
				all.Write(s.Data)
			}
			out := filepath.Join(t.TempDir(), "out.ts")
			require.NoError(t, os.WriteFile(out, all.Bytes(), 0o644))

			streams, err := exec.Command("ffprobe", "-v", "error", "-show_entries", "stream=codec_name:stream_tags=language",
				"-of", "csv=p=0", out).Output()
			require.NoError(t, err)
			assert.Equal(t, []string{"h264", "aac,eng", "dvb_subtitle,eng"}, strings.Fields(string(streams)), "the job's languages")
			want := subtitlePackets(t, ts)
			require.Positive(t, want)
			assert.Equal(t, want, subtitlePackets(t, out), "every subtitle packet copied")
		})
	}
}

// cc608 is one EIA-608 pair as a picture's A53 cc_data triplet: field 1,
// valid, each byte given odd parity.
func cc608(a, b byte) []byte {
	odd := func(c byte) byte {
		c &= 0x7f
		if bits.OnesCount8(c)%2 == 0 {
			c |= 0x80
		}
		return c
	}
	return []byte{0xfc, odd(a), odd(b)}
}

// ccText is the caption the clips carry.
const ccText = "HELLO THERE HOW ARE YOU"

// ccClip is 6 s of black 1280x720 H.264 at 24 fps in MPEG-TS whose
// pictures carry, in their A53 side data as a broadcast's do, a pop-on
// caption on the row pac places it (0x14 0x70 the foot, 0x11 0x50 the
// top), shown at 1.6 s, and its erasure at 3 s.
func ccClip(t *testing.T, pac [2]byte) string {
	t.Helper()
	pairs := [][]byte{cc608(0x14, 0x20), cc608(0x14, 0x2e), cc608(pac[0], pac[1])} // resume loading, erase hidden, the row
	for i := 0; i < len(ccText); i += 2 {
		b := byte(0)
		if i+1 < len(ccText) {
			b = ccText[i+1]
		}
		pairs = append(pairs, cc608(ccText[i], b))
	}
	pairs = append(pairs, cc608(0x14, 0x2f))           // end of caption: shown
	carried := map[int64][]byte{72: cc608(0x14, 0x2c)} // erase displayed memory
	for i, p := range pairs {
		carried[int64(24+i)] = p
	}
	path := filepath.Join(t.TempDir(), "cc.ts")
	enc, err := ffgo.NewVideoStreamEncoder(ffgo.VideoStreamEncoderConfig{
		VideoEncoderConfig: ffgo.VideoEncoderConfig{
			EncoderName: "libx264", Width: 1280, Height: 720, FrameRate: ffgo.NewRational(24, 1),
			PixelFormat: ffgo.PixelFormatYUV420P, GOPSize: 24, Preset: ffgo.EncoderPreset("ultrafast"),
		},
		TimeBase: ffgo.NewRational(1, 24),
	})
	require.NoError(t, err)
	defer func() { _ = enc.Close() }()
	m, err := ffgo.NewMuxer(path, "mpegts")
	require.NoError(t, err)
	defer func() { _ = m.Close() }()
	ms, err := m.AddEncoderStream(enc, ffgo.StreamOptions{})
	require.NoError(t, err)
	require.NoError(t, m.WriteHeader())
	write := func(p *ffgo.Packet) error { return m.WritePacket(ms, p) }
	for i := range int64(144) {
		f, err := ffgo.NewVideoFrame(ffgo.PixelFormatYUV420P, 1280, 720)
		require.NoError(t, err)
		f.SetPTS(i)
		if cc, ok := carried[i]; ok {
			require.NoError(t, f.AddSideData(ffgo.FrameSideA53CC(), cc))
		}
		require.NoError(t, enc.Encode(f, write))
		_ = f.Free()
	}
	require.NoError(t, enc.Flush(write))
	require.NoError(t, m.WriteTrailer())
	return path
}

// changedAbove is changedBelow's twin for the top fifth.
func changedAbove(a, b []byte, w, h int) float64 {
	n, changed := 0, 0
	for y := range h / 5 {
		for x := range w {
			d := int(a[y*w+x]) - int(b[y*w+x])
			if d > 32 || d < -32 {
				changed++
			}
			n++
		}
	}
	return float64(changed) / float64(n)
}

func TestClosedCaptionsAreBurnedIn(t *testing.T) {
	// livetv-hls-captions: Plex's inlineass atsc_cc=1 draws the captions
	// the video's own pictures carry, at the top or the foot as their rows
	// stand, from the picture that shows them until the one that erases them.
	need(t)
	for name, c := range map[string]struct {
		pac [2]byte
		top bool
	}{
		"at the foot": {[2]byte{0x14, 0x70}, false},
		"at the top":  {[2]byte{0x11, 0x50}, true},
	} {
		t.Run(name, func(t *testing.T) {
			job := shapeJob(t, "livetv-hls-captions", "")
			require.True(t, job.Burn.Captions)
			job.Inputs[0] = video.Input{Path: ccClip(t, c.pac)}
			job.Video.Width, job.Video.Height, job.Video.FrameRate = 1280, 720, video.Rational{Num: 24, Den: 1}
			o := cpu
			o.FontsDir, o.InputsDir = fontsDir(t), t.TempDir()
			plain := job
			plain.Burn = nil
			w, h := job.Video.Width, job.Video.Height
			with, without := convert(t, job, o), convert(t, plain, o)
			at2a, at2b := frame(t, with, 48, w, h), frame(t, without, 48, w, h)
			at5a, at5b := frame(t, with, 120, w, h), frame(t, without, 120, w, h)
			shown, other := changedBelow(at2a, at2b, w, h), changedAbove(at2a, at2b, w, h)
			if c.top {
				shown, other = other, shown
			}
			assert.Greater(t, shown, 0.005, "the caption is drawn at 2 s")
			assert.Less(t, other, 0.0005, "and only there")
			assert.Less(t, changedBelow(at5a, at5b, w, h)+changedAbove(at5a, at5b, w, h), 0.0005, "and erased by 5 s")
			_, err := os.Stat(filepath.Join(o.InputsDir, job.Session))
			assert.True(t, os.IsNotExist(err), "the captions' files are gone after the run")
		})
	}
}
