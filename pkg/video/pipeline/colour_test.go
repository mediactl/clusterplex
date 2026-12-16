package pipeline_test

import (
	"encoding/json"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mediactl/clusterplex/pkg/video"
)

// colourOf is ffprobe's reading of path's first video stream's colour:
// range, matrix, primaries and transfer, empty where it states none.
func colourOf(t *testing.T, path string) [4]string {
	t.Helper()
	b, err := exec.Command("ffprobe", "-v", "error", "-select_streams", "v:0", "-show_entries",
		"stream=color_range,color_space,color_primaries,color_transfer", "-of", "json", path).Output()
	require.NoError(t, err)
	var p struct {
		Streams []struct {
			Range     string `json:"color_range"`
			Space     string `json:"color_space"`
			Primaries string `json:"color_primaries"`
			Transfer  string `json:"color_transfer"`
		} `json:"streams"`
	}
	require.NoError(t, json.Unmarshal(b, &p))
	require.Len(t, p.Streams, 1)
	s := p.Streams[0]
	return [4]string{s.Range, s.Space, s.Primaries, s.Transfer}
}

// known is c with ffprobe's "unknown" read as unstated: some builds name
// an unstated field so and others leave it out.
func known(c [4]string) [4]string {
	for i, v := range c {
		if v == "unknown" {
			c[i] = ""
		}
	}
	return c
}

func TestAnSDROutputSaysTheColourItsSourceSaid(t *testing.T) {
	// talos, 2026-12-16: a Live TV channel tagged BT.709 TV range came out
	// of the pool with no colour stated at all, and the Apple TV's guide
	// preview played its audio over no picture. Plex's own transcoder
	// keeps the source's tags; so does the pool, and states nothing the
	// source did not.
	need(t)
	for _, tc := range []struct {
		name string
		tags []string
		want [4]string
	}{
		{
			"bt709 tv",
			[]string{"-vf", "setparams=range=tv:colorspace=bt709:color_primaries=bt709:color_trc=bt709"},
			[4]string{"tv", "bt709", "bt709", "bt709"},
		},
		{
			"bt601 tv",
			[]string{"-vf", "setparams=range=tv:colorspace=smpte170m:color_primaries=smpte170m:color_trc=smpte170m"},
			[4]string{"tv", "smpte170m", "smpte170m", "smpte170m"},
		},
		{"untagged", nil, [4]string{"", "", "", ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := []string{
				"-f", "lavfi", "-i", "testsrc2=size=1280x720:rate=30000/1001", "-t", "2",
				"-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", "-an",
			}
			in := makeClip(t, filepath.Join(t.TempDir(), "in.ts"), append(args, tc.tags...)...)
			require.Equal(t, tc.want, known(colourOf(t, in)), "the clip states what the output should")
			out := convert(t, videoJob(t, in, 640, 360, video.Rational{Num: 30000, Den: 1001}), cpu)
			assert.Equal(t, tc.want, known(colourOf(t, out)))
		})
	}
}
