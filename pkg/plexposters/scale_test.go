package plexposters

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The sizes Plex's photo transcoder answers with for a 500 x 735 poster
// (talos, PMS 1.43.5, 2026-11-28): minSize=1 covers the box asked for,
// anything else fits inside it, and nothing is scaled up.
func TestOutSizeIsPlexs(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		srcW, srcH, boxW, boxH int
		cover                  bool
		wantW, wantH           int
	}{
		{"the phone's grid covers its box", 500, 735, 360, 360, true, 360, 529},
		{"a season list fits its box", 500, 735, 360, 360, false, 245, 360},
		{"a wide box is covered by the width", 500, 735, 360, 200, true, 360, 529},
		{"a box larger than the poster is the poster", 500, 735, 2000, 2000, true, 500, 735},
		{"clustarr's poster in the phone's grid", 500, 750, 360, 360, true, 360, 540},
		{"clustarr's poster in a season list", 500, 750, 360, 360, false, 240, 360},
		{"a small poster is not scaled up", 200, 300, 360, 360, true, 200, 300},
		{"a box with no width", 500, 735, 0, 360, true, 0, 0},
		{"a box with no height", 500, 735, 360, 0, false, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, h := OutSize(tc.srcW, tc.srcH, tc.boxW, tc.boxH, tc.cover)
			assert.Equal(t, tc.wantW, w, "width")
			assert.Equal(t, tc.wantH, h, "height")
		})
	}
}

// gradient is a w x h image no two rows or columns of which are alike.
func gradient(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetRGBA(x, y, color.RGBA{R: uint8(x * 255 / w), G: uint8(y * 255 / h), B: 128, A: 255})
		}
	}
	return img
}

func TestScaledIsAJPEGOfThatSize(t *testing.T) {
	out, err := Scaled(gradient(500, 735), 360, 360, true)
	require.NoError(t, err)
	img, format, err := image.Decode(bytes.NewReader(out))
	require.NoError(t, err)
	assert.Equal(t, "jpeg", format)
	assert.Equal(t, image.Rect(0, 0, 360, 529), img.Bounds())
	// The picture is the source's, not a blank of the right size: the red
	// channel still runs left to right and the green top to bottom.
	left, _, _, _ := img.At(10, 264).RGBA()
	right, _, _, _ := img.At(349, 264).RGBA()
	assert.Greater(t, right, left+0x4000)
	_, top, _, _ := img.At(180, 10).RGBA()
	_, bottom, _, _ := img.At(180, 518).RGBA()
	assert.Greater(t, bottom, top+0x4000)

	// A poster already inside the box is answered at its own size.
	out, err = Scaled(gradient(200, 300), 360, 360, true)
	require.NoError(t, err)
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(out))
	require.NoError(t, err)
	assert.Equal(t, 200, cfg.Width)
	assert.Equal(t, 300, cfg.Height)

	_, err = Scaled(gradient(200, 300), 0, 360, true)
	assert.Error(t, err)
}
