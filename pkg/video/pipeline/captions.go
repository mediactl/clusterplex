package pipeline

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/obinnaokechukwu/ffgo"
	"github.com/obinnaokechukwu/ffgo/avcodec"

	"github.com/mediactl/clusterplex/pkg/video"
)

// captionFont is the face captions are drawn in: Plex's, Noto Sans Medium.
const captionFont = "NotoSans-Medium.ttf"

// maxPendingCaptions bounds the screens decoded and not yet shown: a few
// frames' worth at most, as frames are shown a frame or two after they are
// decoded.
const maxPendingCaptions = 64

// captions draws a broadcast's closed captions into the picture, as Plex's
// inlineass atsc_cc=1 does (finding I): the EIA-608 pairs each decoded
// picture carries in its A53 side data are decoded by FFmpeg's cc_dec,
// which answers every change of the screen as it happens (real_time), and
// the screen is written, as plain text, to one of two files that drawtext
// reloads at every frame: the top's or the bottom's, by where the caption
// stands. A file is replaced by a rename, never written in place, so a
// frame reads the screen before or after a change, never half of it.
type captions struct {
	sd          *ffgo.SubtitleDecoder
	refused     refusals
	top, bottom string // the files' paths
	pending     []screen
	shown       screen
}

// screen is what the captions show from at on: its lines, at the top of
// the picture or its bottom.
type screen struct {
	at   time.Duration
	text string
	top  bool
}

// ccTimeBase is the time base the captions' packets are stamped in.
var ccTimeBase = ffgo.NewRational(1, 1_000_000)

func newCaptionBurner(job video.Job, o Options) (*burner, error) {
	if ffgo.FrameSideA53CC() < 0 {
		return nil, errors.New("captions: the shim names no A53 caption side data")
	}
	if !safeName.MatchString(job.Session) || o.InputsDir == "" || o.FontsDir == "" {
		return nil, fmt.Errorf("%w: captions for session %q", video.ErrShape, job.Session)
	}
	font := filepath.Join(o.FontsDir, captionFont)
	dir := filepath.Join(o.InputsDir, job.Session)
	for _, p := range []string{font, dir} {
		if !filterSafe(p) {
			return nil, fmt.Errorf("%w: a path drawtext cannot be given: %q", video.ErrShape, p)
		}
	}
	style, err := captionStyle(job.Burn.Style, font, job.Video.Height)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	bn := &burner{dir: dir}
	cc := &captions{top: filepath.Join(dir, "captions-top.txt"), bottom: filepath.Join(dir, "captions-bottom.txt")}
	for _, p := range []string{cc.top, cc.bottom} {
		if err := replaceFile(p, ""); err != nil {
			bn.close()
			return nil, err
		}
	}
	if cc.sd, err = ffgo.NewSubtitleDecoderByName("cc_dec", ccTimeBase, map[string]string{"real_time": "1"}); err != nil {
		bn.close()
		return nil, fmt.Errorf("captions: %w", err)
	}
	bn.cc = cc
	// The top's lines from the first caption row (a tenth down), the
	// bottom's up to the last row's foot (a tenth up), as cc_dec lays its
	// 15 rows out; each line centred, as Plex's player centres captions.
	bn.filter = "drawtext=" + style + ":textfile=" + cc.top + ":y=h/10," +
		"drawtext=" + style + ":textfile=" + cc.bottom + ":y=h*9/10-text_h"
	return bn, nil
}

// filterSafe is a path that needs no escaping in a filter graph.
var filterSafe = regexp.MustCompile(`^[A-Za-z0-9_./-]+$`).MatchString

// decode reads the captions f carries, the picture at t, and keeps the
// screen they make, if they change it.
func (c *captions) decode(f ffgo.Frame, t time.Duration) error {
	data, ok := f.SideData(ffgo.FrameSideA53CC())
	if !ok || len(data) == 0 {
		return nil
	}
	p, err := ffgo.NewPacketFromData(data)
	if err != nil {
		return err
	}
	defer func() { _ = p.Free() }()
	avcodec.SetPacketPTS(p.Raw(), t.Microseconds())
	avcodec.SetPacketDTS(p.Raw(), t.Microseconds())
	s, err := c.sd.Decode(p)
	if err != nil {
		return c.refused.refused(err)
	}
	c.refused.inRow = 0
	if s == nil || (s.Type != ffgo.SubtitleTypeASS && s.Type != ffgo.SubtitleTypeText) {
		return nil
	}
	// cc_dec stamps a screen with the change before it; it stands from
	// the picture whose captions made it.
	text, top := captionText(s.Text)
	if len(c.pending) == maxPendingCaptions {
		c.pending = c.pending[1:]
	}
	c.pending = append(c.pending, screen{at: t, text: text, top: top})
	return nil
}

// show writes the screen standing at t, the time of the frame about to be
// drawn, if it is not the one shown.
func (c *captions) show(t time.Duration) error {
	n := 0
	for n < len(c.pending) && c.pending[n].at <= t {
		n++
	}
	if n == 0 {
		return nil
	}
	next := c.pending[n-1]
	c.pending = c.pending[n:]
	prev := c.shown
	c.shown = next
	topText, bottomText := "", ""
	if next.top {
		topText = next.text
	} else {
		bottomText = next.text
	}
	prevTop, prevBottom := "", ""
	if prev.top {
		prevTop = prev.text
	} else {
		prevBottom = prev.text
	}
	if topText != prevTop {
		if err := replaceFile(c.top, topText); err != nil {
			return err
		}
	}
	if bottomText != prevBottom {
		return replaceFile(c.bottom, bottomText)
	}
	return nil
}

func (c *captions) close() { _ = c.sd.Close() }

// replaceFile gives path the content data by a rename over it.
func replaceFile(path, data string) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(data), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

var (
	assTag = regexp.MustCompile(`\{[^}]*\}`)
	assPos = regexp.MustCompile(`^\{\\an\d\}\{\\pos\((\d+),(\d+)\)\}`)
	// The glyphs of the EIA-608 character set Noto Sans lacks, and what
	// stands for each: drawtext draws one face, with no fallback.
	captionGlyphs = strings.NewReplacer("♪", "#", "┌", "+", "┐", "+", "└", "+", "┘", "+", "█", " ")
)

// ccRows is the height cc_dec lays its rows out on (ASS's default
// PlayResY); a caption whose first row stands above its middle is drawn at
// the top.
const ccRows = 288

// captionText is a screen as cc_dec writes it -- each row an ASS event
// line, "{\an7}{\pos(x,y)}" and its text with its style's tags, rows
// apart by \N, a leading space \h -- as plain lines, and whether it stands
// at the top of the picture.
func captionText(ass string) (string, bool) {
	// An ASS event as libavcodec frames it: ReadOrder, Layer, Style, Name,
	// three margins and Effect, then the text, which may hold commas.
	if parts := strings.SplitN(ass, ",", 9); len(parts) == 9 && !strings.HasPrefix(ass, "{") {
		ass = parts[8]
	}
	var lines []string
	top := false
	for i, row := range strings.Split(ass, `\N`) {
		if m := assPos.FindStringSubmatch(row); m != nil && i == 0 {
			y, _ := strconv.Atoi(m[2])
			top = y < ccRows/2
		}
		row = assTag.ReplaceAllString(row, "")
		row = strings.TrimSpace(captionGlyphs.Replace(strings.ReplaceAll(row, `\h`, " ")))
		if row != "" {
			lines = append(lines, row)
		}
	}
	return strings.Join(lines, "\n"), top && len(lines) > 0
}

// captionStyle is drawtext's options for Plex's caption style (a libass
// force_style on 288 lines, as the parser reads inlineass) on a picture
// of height lines, in font: its size, colours, outline and shadow.
func captionStyle(style, font string, height int) (string, error) {
	kv := map[string]string{}
	for _, p := range strings.Split(style, ",") {
		if k, v, ok := strings.Cut(p, "="); ok {
			kv[k] = v
		}
	}
	m, err := metricsOf(font)
	if err != nil {
		return "", fmt.Errorf("captions: %w", err)
	}
	k := float64(height) / ccRows
	size := 18.0 // libass's default Fontsize
	if v, ok := kv["Fontsize"]; ok {
		if size, err = strconv.ParseFloat(v, 64); err != nil || size <= 0 {
			return "", fmt.Errorf("%w: caption Fontsize %q", video.ErrShape, v)
		}
	}
	// libass sizes a face by its whole height, drawtext by its em; libass
	// spaces lines by that height, drawtext by the face's line height.
	px := size * k
	em := px / m.heightEm
	spacing := int(math.Round(px - em*m.lineEm))
	opts := []string{
		"fontfile=" + font, "reload=1", "expansion=none", "text_align=C", "x=(w-text_w)/2",
		fmt.Sprintf("fontsize=%d", int(math.Round(em))), fmt.Sprintf("line_spacing=%d", spacing),
	}
	colour := func(name, opt, def string) error {
		v, ok := kv[name]
		if !ok {
			v = def
		}
		c, err := assColour(v)
		if err != nil {
			return fmt.Errorf("%w: caption %s %q", video.ErrShape, name, v)
		}
		opts = append(opts, opt+"="+c)
		return nil
	}
	// libass's defaults: white text, a black outline and shadow.
	for _, c := range [][3]string{
		{"PrimaryColour", "fontcolor", "&H00FFFFFF"},
		{"OutlineColour", "bordercolor", "&H00000000"},
		{"BackColour", "shadowcolor", "&H00000000"},
	} {
		if err := colour(c[0], c[1], c[2]); err != nil {
			return "", err
		}
	}
	for _, d := range [][2]string{{"Outline", "borderw"}, {"Shadow", "shadowx"}, {"Shadow", "shadowy"}} {
		v := 2.0 // libass's default outline and shadow
		if s, ok := kv[d[0]]; ok {
			if v, err = strconv.ParseFloat(s, 64); err != nil || v < 0 {
				return "", fmt.Errorf("%w: caption %s %q", video.ErrShape, d[0], s)
			}
		}
		opts = append(opts, fmt.Sprintf("%s=%d", d[1], int(math.Round(v*k))))
	}
	return strings.Join(opts, ":"), nil
}

// assColour is an ASS colour, &HAABBGGRR (alpha 0 opaque), as drawtext's
// 0xRRGGBB@opacity.
func assColour(v string) (string, error) {
	h := strings.TrimSuffix(strings.TrimPrefix(strings.ToUpper(v), "&H"), "&")
	n, err := strconv.ParseUint(h, 16, 32)
	if err != nil || h == "" {
		return "", fmt.Errorf("colour %q", v)
	}
	a, b, g, r := byte(n>>24), byte(n>>16), byte(n>>8), byte(n)
	return fmt.Sprintf("0x%02X%02X%02X@%s", r, g, b, strconv.FormatFloat(float64(255-a)/255, 'f', 3, 64)), nil
}

// fontMetrics are a face's heights in ems: the one libass sizes it by
// (OS/2's usWinAscent plus usWinDescent, as GDI does), and its line height
// as FreeType gives drawtext it (OS/2's typo metrics where the face says
// to use them, else hhea's).
type fontMetrics struct{ heightEm, lineEm float64 }

var fontCache sync.Map // path -> fontMetrics

func metricsOf(path string) (fontMetrics, error) {
	if m, ok := fontCache.Load(path); ok {
		return m.(fontMetrics), nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return fontMetrics{}, err
	}
	m, err := parseMetrics(b)
	if err != nil {
		return fontMetrics{}, fmt.Errorf("%s: %w", path, err)
	}
	fontCache.Store(path, m)
	return m, nil
}

// parseMetrics reads a TrueType or OpenType face's head, hhea and OS/2.
func parseMetrics(b []byte) (fontMetrics, error) {
	if len(b) < 12 {
		return fontMetrics{}, errors.New("no font")
	}
	be16 := binary.BigEndian.Uint16
	tables := map[string][]byte{}
	for i := range int(be16(b[4:])) {
		rec := 12 + 16*i
		if rec+16 > len(b) {
			return fontMetrics{}, errors.New("a font's table directory cut short")
		}
		off, n := binary.BigEndian.Uint32(b[rec+8:]), binary.BigEndian.Uint32(b[rec+12:])
		if uint64(off)+uint64(n) > uint64(len(b)) {
			return fontMetrics{}, errors.New("a font's table past its end")
		}
		tables[string(b[rec:rec+4])] = b[off : off+n]
	}
	head, hhea, os2 := tables["head"], tables["hhea"], tables["OS/2"]
	if len(head) < 20 || len(hhea) < 10 || len(os2) < 78 {
		return fontMetrics{}, errors.New("a font without head, hhea and OS/2")
	}
	upem := float64(be16(head[18:]))
	if upem == 0 {
		return fontMetrics{}, errors.New("a font of no units per em")
	}
	s16 := func(t []byte, at int) float64 { return float64(int16(be16(t[at:]))) }
	m := fontMetrics{heightEm: (float64(be16(os2[74:])) + float64(be16(os2[76:]))) / upem}
	if be16(os2[62:])&(1<<7) != 0 { // fsSelection's USE_TYPO_METRICS
		m.lineEm = (s16(os2, 68) - s16(os2, 70) + s16(os2, 72)) / upem
	} else {
		m.lineEm = (s16(hhea, 4) - s16(hhea, 6) + s16(hhea, 8)) / upem
	}
	if m.heightEm <= 0 || m.lineEm <= 0 {
		return fontMetrics{}, errors.New("a font of no height")
	}
	return m, nil
}
