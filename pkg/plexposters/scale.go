package plexposters

import (
	"bytes"
	"errors"
	"image"
	"image/jpeg"

	"golang.org/x/image/draw"
)

// jpegQuality is the quality an answer is encoded at.
const jpegQuality = 88

var errNoBox = errors.New("plexposters: the box asked for has no size")

// OutSize is the size Plex's photo transcoder answers with for an image of
// srcW x srcH asked for in a box of boxW x boxH: the image's shape kept,
// covering the box (minSize=1) or fitting inside it, and never larger than
// the image. A box or an image with no size is 0, 0.
func OutSize(srcW, srcH, boxW, boxH int, cover bool) (w, h int) {
	w, h = boxSize(srcW, srcH, boxW, boxH, cover)
	if w >= srcW || h >= srcH {
		return srcW, srcH
	}
	return w, h
}

// boxSize is the size the box asks of the image, its shape kept, whether or
// not that is larger than the image.
func boxSize(srcW, srcH, boxW, boxH int, cover bool) (w, h int) {
	if srcW <= 0 || srcH <= 0 || boxW <= 0 || boxH <= 0 {
		return 0, 0
	}
	// The width decides when scaling to the box's width gives the larger
	// image and the box is to be covered, or the smaller and it is to be
	// fitted: boxW/srcW against boxH/srcH, cross-multiplied.
	byWidth := boxW*srcH >= boxH*srcW
	if !cover {
		byWidth = boxW*srcH <= boxH*srcW
	}
	if byWidth {
		w, h = boxW, (srcH*boxW+srcW/2)/srcW
	} else {
		w, h = (srcW*boxH+srcH/2)/srcH, boxH
	}
	return max(w, 1), max(h, 1)
}

// Scaled is src as a JPEG at the size Plex would answer with for that box.
func Scaled(src image.Image, boxW, boxH int, cover bool) ([]byte, error) {
	b := src.Bounds()
	w, h := OutSize(b.Dx(), b.Dy(), boxW, boxH, cover)
	if w == 0 {
		return nil, errNoBox
	}
	out := src
	if w != b.Dx() || h != b.Dy() {
		dst := image.NewRGBA(image.Rect(0, 0, w, h))
		draw.CatmullRom.Scale(dst, dst.Bounds(), src, b, draw.Src, nil)
		out = dst
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, out, &jpeg.Options{Quality: jpegQuality}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
