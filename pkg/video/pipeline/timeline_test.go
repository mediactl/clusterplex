package pipeline_test

import (
	"bytes"
	"context"
	"io"
	"math"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mediactl/clusterplex/pkg/video"
	"github.com/mediactl/clusterplex/pkg/video/pipeline"
)

// liveTS is s seconds of a Live TV-like MPEG-TS: H.264 720p at 29.97 fps,
// a keyframe every 2 s, and AAC stereo, its timestamps starting at offset.
func liveTS(t *testing.T, s, offset int) []byte {
	t.Helper()
	out := makeClip(t, filepath.Join(t.TempDir(), "live.ts"),
		"-f", "lavfi", "-i", "testsrc2=size=1280x720:rate=30000/1001",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000",
		"-t", strconv.Itoa(s), "-c:v", "libx264", "-preset", "ultrafast", "-g", "60", "-pix_fmt", "yuv420p",
		"-c:a", "aac", "-b:a", "128k", "-output_ts_offset", strconv.Itoa(offset), "-f", "mpegts")
	b, err := os.ReadFile(out)
	require.NoError(t, err)
	return b
}

// liveJob is library-hls on a streamed MPEG-TS of data.
func liveJob(t *testing.T, data []byte) (video.Job, pipeline.Options) {
	t.Helper()
	job := library(t, "")
	job.Inputs[0] = video.Input{Streamed: true, Format: "mpegts"}
	o := cpu
	o.Inputs = func(int) io.Reader { return bytes.NewReader(data) }
	return job, o
}

// covered is the media time a run's segments cover, and where the last ends.
func covered(r *recorder) (sum, end time.Duration) {
	for _, s := range r.segments {
		sum += s.End - s.Start
		end = s.End
	}
	return sum, end
}

// oracle is ffmpeg(1) converting the same bytes: it must finish.
func oracle(t *testing.T, data []byte) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "in.ts")
	require.NoError(t, os.WriteFile(path, data, 0o644))
	out, err := exec.Command("ffmpeg", "-v", "error", "-i", path, "-c:v", "libx264", "-preset", "ultrafast",
		"-c:a", "aac", "-f", "null", "-").CombinedOutput()
	require.NoError(t, err, "ffmpeg(1) carries on: %s", out)
}

func TestADamagedLiveStreamCarriesOn(t *testing.T) {
	// IPTV after a network hiccup: every 37th TS packet of the middle third
	// garbled past its header. ffmpeg(1) skips what it cannot decode; one
	// bad packet must not end the stream.
	need(t)
	data := liveTS(t, 16, 0)
	rng := rand.New(rand.NewSource(1))
	n := len(data) / 188
	for p := n / 3; p < 2*n/3; p += 37 {
		for i := 8; i < 188; i++ {
			data[p*188+i] = byte(rng.Intn(256))
		}
	}
	oracle(t, data)
	job, o := liveJob(t, data)
	var skipped atomic.Int32
	o.Skipped = func(error) { skipped.Add(1) }
	r := &recorder{}
	require.NoError(t, pipeline.Run(t.Context(), job, o, r))
	sum, _ := covered(r)
	assert.InDelta(t, 16, sum.Seconds(), 1, "the whole stream is converted")
	assert.Positive(t, skipped.Load(), "what the decoders refused is counted")
}

func TestATimestampJumpKeepsTheTimeline(t *testing.T) {
	// An IPTV upstream's encoder restarts: its timestamps jump. ffmpeg(1)
	// re-anchors an MPEG-TS on a jump; a jump forward must not become a
	// frozen picture, nor one back (which libavformat reads as a 33-bit
	// wrap, 26.5 h on) millions of copies of one frame.
	need(t)
	for name, at := range map[string][2]int{"forward": {100, 160}, "back": {1000, 100}} {
		t.Run(name, func(t *testing.T) {
			data := append(liveTS(t, 12, at[0]), liveTS(t, 12, at[1])...)
			oracle(t, data)
			job, o := liveJob(t, data)
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
			defer cancel()
			r := &recorder{}
			require.NoError(t, pipeline.Run(ctx, job, o, r))
			sum, end := covered(r)
			assert.InDelta(t, 24, sum.Seconds(), 1.5, "24 s in, 24 s out")
			assert.InDelta(t, 24, end.Seconds(), 1.5, "and continuous")
		})
	}
}

// liveTSAt is liveTS with a fractional output_ts_offset.
func liveTSAt(t *testing.T, s int, offset string) []byte {
	t.Helper()
	out := makeClip(t, filepath.Join(t.TempDir(), "live-"+offset+".ts"),
		"-f", "lavfi", "-i", "testsrc2=size=1280x720:rate=30000/1001",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000",
		"-t", strconv.Itoa(s), "-c:v", "libx264", "-preset", "ultrafast", "-g", "60", "-pix_fmt", "yuv420p",
		"-c:a", "aac", "-b:a", "128k", "-output_ts_offset", offset, "-f", "mpegts")
	b, err := os.ReadFile(out)
	require.NoError(t, err)
	return b
}

func TestASmallStepBackAtASpliceIsDroppedNotFatal(t *testing.T) {
	// clustarr's relay reopens an IPTV upstream that ended and splices the
	// new connection in; the splice stepped the audio's decode time back
	// 47 ms, under the timeline's stepsBack, and the TS muxer refused it
	// ("non monotonically increasing dts to muxer in stream 1 ... Invalid
	// argument"), which ended the Live TV session (talos, 2026-11-05
	// 05:00Z). The packets of such a step are dropped and told to Skipped;
	// the conversion goes on.
	need(t)
	data := append(liveTSAt(t, 8, "100"), liveTSAt(t, 8, "107.95")...)
	oracle(t, data)
	job, o := liveJob(t, data)
	job.Audio.Copy = true // as on talos: the audio's packets reach the muxer with their own times
	var skipped atomic.Int32
	o.Skipped = func(error) { skipped.Add(1) }
	r := &recorder{}
	require.NoError(t, pipeline.Run(t.Context(), job, o, r), "a 50 ms step back is no longer the conversion's end")
	sum, _ := covered(r)
	assert.InDelta(t, 16, sum.Seconds(), 1, "both halves are converted")
	assert.Positive(t, skipped.Load(), "the packets of the step back were dropped and counted")
}

func TestALiveInputReportsNoProgressKnown(t *testing.T) {
	// Plex's transcoder reports a live input's progress as -1.0 and its
	// remaining time as -1 (the capture's trace); 0.0 and 0, a job at its
	// start with nothing left, kept Plex from answering a browser's
	// start.mpd for 28 s (talos, rev 116).
	need(t)
	job, o := liveJob(t, liveTS(t, 4, 0))
	r := &recorder{}
	require.NoError(t, pipeline.Run(t.Context(), job, o, r))
	require.GreaterOrEqual(t, len(r.progress), 3)
	// First, as Plex's transcoder: the input's duration, unknown, and its
	// picture's size. Plex holds a live session's start until it has the
	// duration ("timed out waiting to find duration for live session").
	assert.Equal(t, "?duration=-1.000000", r.progress[0])
	assert.Equal(t, "?width=1280&height=720", r.progress[1])
	for _, p := range r.progress[2:] {
		assert.Regexp(t, `^\?progress=-1\.0&size=-1&remaining=-1&speed=\d+\.\d&vdec_hw_status=\d$`, p)
	}
}

// steppingSubtitleTS is chunks of 4 s of Live TV shaped as Hallmark Channel
// reaches the worker (H.264, AAC in English and in Spanish, DVB subtitles),
// their pictures and sound continuous from 100 s on, whose subtitle's
// decode time steps back 0.68 s at every other join, as Hallmark Channel's
// stepped back about 0.6 s every 5 to 10 s (talos, 2026-12-08: one
// subtitle sent 1.3 s ahead of the clock, the PCR, the next 0.7 s ahead).
// FFmpeg's muxer writes no step back, so the joins make one: libavformat
// stamps a DVB subtitle that comes behind the clock with the clock, and an
// even chunk ends on a box shown at 3.9 s, 0.7 s ahead of the clock as
// FFmpeg's muxer leads it, the next begins with one shown 1.4 s before its
// start, which reads as the clock at the join.
func steppingSubtitleTS(t *testing.T, chunks int) []byte {
	t.Helper()
	var data []byte
	for k := range chunks {
		box := red
		box.x, box.y, box.w, box.h = 100, 300, 64, 32
		early := "0"
		box.start, box.end = 3900*time.Millisecond, 9*time.Second
		if k%2 == 1 {
			box.start, box.end, early = 200*time.Millisecond, 1500*time.Millisecond, "-1.6"
		}
		out := makeClip(t, filepath.Join(t.TempDir(), "chunk"+strconv.Itoa(k)+".ts"),
			"-copyts",
			"-t", "4", "-f", "lavfi", "-i", "testsrc2=size=640x360:rate=25",
			"-t", "4", "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000",
			"-t", "4", "-f", "lavfi", "-i", "sine=frequency=660:sample_rate=48000",
			"-itsoffset", early, "-i", writeSup(t, 640, 360, box),
			"-map", "0:v", "-map", "1:a", "-map", "2:a", "-map", "3:s",
			"-c:v", "libx264", "-preset", "ultrafast", "-g", "25", "-pix_fmt", "yuv420p", "-c:a", "aac", "-c:s", "dvbsub",
			"-metadata:s:a:0", "language=eng", "-metadata:s:a:1", "language=spa", "-metadata:s:s:0", "language=eng",
			"-output_ts_offset", strconv.Itoa(100+4*k), "-f", "mpegts")
		b, err := os.ReadFile(out)
		require.NoError(t, err)
		data = append(data, b...)
	}
	return data
}

// probed is one packet's times in seconds, as ffprobe reads them.
type probed struct{ pts, dts, dur float64 }

// probePackets is every packet of the streams sel selects in the file at path.
func probePackets(t *testing.T, path, sel string) []probed {
	t.Helper()
	out, err := exec.Command("ffprobe", "-v", "error", "-select_streams", sel,
		"-show_entries", "packet=pts_time,dts_time,duration_time", "-of", "csv=p=0", path).Output()
	require.NoError(t, err)
	num := func(s string) float64 {
		v, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return math.NaN()
		}
		return v
	}
	var ps []probed
	for line := range strings.FieldsSeq(string(out)) {
		f := strings.Split(line, ",")
		require.Len(t, f, 3, line)
		ps = append(ps, probed{pts: num(f[0]), dts: num(f[1]), dur: num(f[2])})
	}
	return ps
}

// biggestStepBack is the most a packet's decode time steps back from the
// last before it, and how many steps back exceed over.
func biggestStepBack(ps []probed, over time.Duration) (most time.Duration, n int) {
	for i := 1; i < len(ps); i++ {
		if back := time.Duration((ps[i-1].dts - ps[i].dts) * float64(time.Second)); back > 0 {
			most = max(most, back)
			if back > over {
				n++
			}
		}
	}
	return most, n
}

// holes is the time between one audio packet's end and the next's start,
// summed over every gap longer than 5 ms: where a player that plays the
// audio as it comes runs ahead of the picture.
func holes(ps []probed) (sum time.Duration) {
	for i := 1; i < len(ps); i++ {
		if gap := time.Duration((ps[i].pts - ps[i-1].pts - ps[i-1].dur) * float64(time.Second)); gap > 5*time.Millisecond {
			sum += gap
		}
	}
	return sum
}

func TestASubtitleSteppingBackLeavesTheSoundWithThePicture(t *testing.T) {
	// Hallmark Channel's and Hallmark Mystery's DVB subtitle steps its
	// decode time back about 0.6 s every 5 to 10 s (talos, 2026-12-08:
	// "some argon-tv stations have misaligned audio and video"). The
	// timeline re-anchored on it, moving every later packet 0.6 s on: the
	// picture's grid filled the jump with a held frame, the copied audio
	// kept a 0.6 s hole in its timestamps, and 48 s of the channel held
	// 2.33 s of them, the sound running that far ahead of the picture in a
	// player that plays it through. ffmpeg(1) re-anchors on its audio and
	// video streams alone; the subtitle's steps are the cutter's to place.
	need(t)
	data := steppingSubtitleTS(t, 6)
	in := filepath.Join(t.TempDir(), "in.ts")
	require.NoError(t, os.WriteFile(in, data, 0o644))
	_, n := biggestStepBack(probePackets(t, in, "s"), 100*time.Millisecond)
	require.Equal(t, 3, n, "the input's subtitle steps back more than the timeline's stepsBack at every other join")
	for _, sel := range []string{"v", "a:0"} {
		most, _ := biggestStepBack(probePackets(t, in, sel), 0)
		require.Less(t, most, 100*time.Millisecond, "and its %s does not", sel)
	}
	require.Less(t, holes(probePackets(t, in, "a:0")), 10*time.Millisecond, "nor has its audio a hole")

	for name, subtitle := range map[string]bool{"the subtitle copied": true, "the subtitle not mapped": false} {
		t.Run(name, func(t *testing.T) {
			job := shapeJob(t, "livetv-hls-dvbsub", "")
			job.Inputs[0] = video.Input{Streamed: true, Format: "mpegts"}
			job.Audio = &video.AudioOut{Stream: 1, Copy: true, Language: "eng"}
			job.Video.Width, job.Video.Height, job.Video.FrameRate = 640, 360, video.Rational{Num: 25, Den: 1}
			if !subtitle {
				job.Subtitle = nil
			}
			o := cpu
			o.Inputs = func(int) io.Reader { return bytes.NewReader(data) }
			r := &recorder{}
			require.NoError(t, pipeline.Run(t.Context(), job, o, r))
			var all bytes.Buffer
			for _, s := range r.segments {
				all.Write(s.Data)
			}
			out := filepath.Join(t.TempDir(), "out.ts")
			require.NoError(t, os.WriteFile(out, all.Bytes(), 0o644))

			assert.Less(t, holes(probePackets(t, out, "a:0")), 20*time.Millisecond, "the copied audio has no hole")
			sum, _ := covered(r)
			assert.InDelta(t, 24, sum.Seconds(), 0.3, "24 s in, 24 s out: no held frames")
			if subtitle {
				assert.Equal(t, subtitlePackets(t, in), subtitlePackets(t, out), "every subtitle packet copied")
			}
		})
	}
}
