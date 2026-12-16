package video

import (
	"errors"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mediactl/clusterplex/pkg/remux"
)

// valueOptions take one argument, the per-stream ones (-codec:0, -b:1,
// -metadata:s:1) named without their stream specifier; flagOptions take
// none. Both are what captured conversions carry (testdata): anything else
// is refused, so a Plex release that adds an option is refused by name
// rather than run on a guess.
var valueOptions = map[string]bool{
	"-codec": true, "-analyzeduration": true, "-probesize": true, "-eae_prefix": true,
	"-ss": true, "-i": true, "-fps_mode": true, "-loglevel": true, "-loglevel_plex": true,
	"-progressurl": true, "-filter_complex": true, "-map": true, "-live_start_index": true, "-copypriorss": true,
	"-crf": true, "-maxrate": true, "-bufsize": true, "-r": true, "-preset": true, "-x264opts": true,
	"-force_key_frames": true, "-metadata": true, "-b": true, "-q": true,
	"-segment_format": true, "-f": true, "-individual_header_trailer": true,
	"-segment_time": true, "-segment_start_number": true, "-segment_time_delta": true,
	"-segment_list": true, "-segment_list_type": true, "-segment_list_size": true,
	"-segment_list_separate_stream_times": true, "-segment_list_unfinished": true,
	"-max_delay": true, "-avoid_negative_ts": true, "-map_metadata": true, "-map_chapters": true,
	"-map_inlineass": true,
	// Plex Web's DASH muxer (dash-encode), as the remux pool reads it.
	"-seg_duration": true, "-dash_segment_type": true, "-init_seg_name": true, "-media_seg_name": true,
	"-window_size": true, "-delete_removed": true, "-skip_to_segment": true, "-manifest_name": true,
}

var flagOptions = map[string]bool{
	"-start_at_zero": true, "-copyts": true, "-y": true, "-nostats": true,
	// Live TV's: stop on an input's I/O error, which the pool's inputs do.
	"-xioerror": true,
}

// perOutput are the options whose specifier is an output stream's index.
var perOutput = map[string]bool{
	"-codec": true, "-crf": true, "-maxrate": true, "-bufsize": true, "-r": true,
	"-preset": true, "-x264opts": true, "-force_key_frames": true, "-b": true, "-copypriorss": true,
	"-q": true,
}

// fixed are options whose one captured value Plex's segmenting relies on:
// another is a job the pool cannot reproduce.
var fixed = map[string]string{
	"-fps_mode": "cfr", "-individual_header_trailer": "0", "-segment_list_type": "csv",
	"-segment_list_separate_stream_times": "1", "-segment_list_unfinished": "1",
	"-avoid_negative_ts": "disabled", "-map_metadata": "-1", "-map_chapters": "-1",
	"-dash_segment_type": "mp4", "-delete_removed": "false",
	"-init_seg_name": remux.InitName, "-media_seg_name": remux.MediaName,
}

// segmentOptions and dashOptions belong to one muxer each: either beside
// the other muxer is a job no capture carries.
var (
	segmentOptions = []string{
		"-segment_format", "-individual_header_trailer", "-segment_time", "-segment_start_number",
		"-segment_time_delta", "-segment_list", "-segment_list_type", "-segment_list_size",
		"-segment_list_separate_stream_times", "-segment_list_unfinished",
	}
	dashOptions = []string{
		"-seg_duration", "-dash_segment_type", "-init_seg_name", "-media_seg_name",
		"-window_size", "-delete_removed", "-skip_to_segment", "-manifest_name",
	}
)

// videoEncoders are the encoders whose output the pool makes: H.264, which
// every captured conversion asks for (the spec's non-goal: no HEVC or AV1).
var videoEncoders = map[string]bool{"libx264": true}

var (
	streamRef     = regexp.MustCompile(`^0:(\d+)$`)
	inlineRef     = regexp.MustCompile(`^(\d+):(s:)?(\d+)$`)
	keyframeExpr  = regexp.MustCompile(`^expr:gte\(t,n_forced\*([0-9]+(?:\.[0-9]+)?)\)$`)
	segmentPatten = regexp.MustCompile(`^media-%05d\.ts$`)
)

func refuse(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrShape, fmt.Sprintf(format, a...))
}

// output is one -map and what the argv says of it.
type output struct {
	src     int      // the input stream it is made from
	filters []filter // the -filter_complex chain it went through, in order
	overlay *overlay // what was overlaid on it, if anything
	opts    map[string]string
}

// Parse reads a Plex Transcoder argv (without argv[0]) and the job's
// environment. It accepts the shapes captured conversions take, and wraps
// ErrShape, naming what it refused, for anything else.
func Parse(args []string, env map[string]string) (Job, error) {
	j := Job{Token: env["X_PLEX_TOKEN"]}
	if len(args) < 2 || strings.HasPrefix(args[len(args)-1], "-") {
		return j, refuse("no output")
	}
	// A text burn-in ends with Plex's second output, its subtitle rendered
	// to nothing (-map 1:s:0 -f null -codec ass nullfile): dropped, and held
	// to the burned subtitle once the job is read.
	nullMap := ""
	if n := len(args); n >= 8 && args[n-7] == "-map" && slices.Equal(args[n-5:], []string{"-f", "null", "-codec", "ass", "nullfile"}) {
		nullMap = args[n-6]
		args = args[:n-7]
	}
	target := args[len(args)-1]
	args = args[:len(args)-1]
	last := lastInput(args)
	var maps []string
	var chains []chain
	opts := map[string]string{}
	perOut := map[int]map[string]string{}
	live := false // -live_start_index 0, for the next -i
	for i := 0; i < len(args); i++ {
		a := args[i]
		if flagOptions[a] {
			continue
		}
		base, spec, _ := strings.Cut(a, ":")
		if !valueOptions[base] || i+1 >= len(args) {
			return j, refuse("option %q", a)
		}
		v := args[i+1]
		i++
		input := i < last // an option before the last -i is an input option
		switch {
		case base == "-i":
			in, err := inputOf(v)
			if err != nil {
				return j, err
			}
			if live {
				if in, err = liveInput(in); err != nil {
					return j, err
				}
				live = false
			}
			j.Inputs = append(j.Inputs, in)
		case base == "-live_start_index":
			// Live TV reads its session's playlist from its first segment
			// (finding I); the manager follows it.
			if !input || v != "0" {
				return j, refuse("-live_start_index %q", v)
			}
			live = true
		case base == "-ss":
			if !input {
				return j, refuse("-ss after the input")
			}
			s, err := strconv.ParseFloat(v, 64)
			if err != nil || s < 0 {
				return j, refuse("-ss %q", v)
			}
			j.Start = time.Duration(s * float64(time.Second))
		case input && (base == "-codec" || base == "-eae_prefix"):
			// Before -i they name Plex's decoders (eac3_eae is its
			// EasyAudioEncoder); the pool decodes with FFmpeg's own.
		case base == "-analyzeduration" || base == "-probesize" || base == "-loglevel" ||
			base == "-loglevel_plex" || base == "-max_delay" || base == "-preset" || base == "-x264opts":
			// Read and ignored: probing and logging are the pool's own, and
			// x264's tuning has no QSV meaning.
		case base == "-metadata":
			n, ok := strings.CutPrefix(spec, "s:")
			idx, err := strconv.Atoi(n)
			if !ok || err != nil {
				return j, refuse("option %q", a)
			}
			lang, ok := strings.CutPrefix(v, "language=")
			if !ok {
				return j, refuse("metadata %q", v)
			}
			perOutOf(perOut, idx)["language"] = lang
		case perOutput[base]:
			idx, err := strconv.Atoi(spec)
			if err != nil {
				return j, refuse("option %q", a)
			}
			perOutOf(perOut, idx)[base] = v
		case base == "-map":
			maps = append(maps, v)
		case base == "-filter_complex":
			cs, err := parseFilterComplex(v)
			if err != nil {
				return j, err
			}
			chains = append(chains, cs...)
		default:
			if spec != "" {
				return j, refuse("option %q", a)
			}
			if want, ok := fixed[base]; ok && v != want {
				return j, refuse("%s %q", base, v)
			}
			opts[base] = v
		}
	}
	if len(j.Inputs) == 0 {
		return j, refuse("no input")
	}
	if live {
		return j, refuse("-live_start_index without an input")
	}
	j.ProgressURL, j.SegmentListURL, j.ManifestURL = opts["-progressurl"], opts["-segment_list"], opts["-manifest_name"]
	j.Session = sessionOf(j.ProgressURL)
	if j.ProgressURL == "" || j.Session == "" {
		return j, refuse("no progress URL naming a session")
	}
	if err := j.outputs(maps, chains, perOut); err != nil {
		return j, err
	}
	if err := j.textBurn(opts["-map_inlineass"], nullMap); err != nil {
		return j, err
	}
	return j, j.muxer(opts, target)
}

func perOutOf(m map[int]map[string]string, idx int) map[string]string {
	if m[idx] == nil {
		m[idx] = map[string]string{}
	}
	return m[idx]
}

// lastInput is the index of the last -i: the options before it are input
// options, the rest output options.
func lastInput(args []string) int {
	for i := len(args) - 1; i >= 0; i-- {
		if args[i] == "-i" {
			return i
		}
	}
	return -1
}

// inputOf is a library file under /media, read by the worker itself, or
// anything else (Plex's live session, a subtitle in Plex's own files),
// which the manager streams.
func inputOf(v string) (Input, error) {
	if v == "" {
		return Input{}, refuse("an empty input")
	}
	if strings.HasPrefix(v, "/media/") && !strings.Contains(v, "/../") {
		return Input{Path: v}, nil
	}
	name := ""
	if !strings.Contains(v, "://") {
		name = v[strings.LastIndex(v, "/")+1:]
	}
	return Input{Streamed: true, Source: v, Name: name}, nil
}

// liveInput is a Live TV session's playlist on Plex, an HLS playlist of
// MPEG-TS segments (finding I), which the manager follows.
func liveInput(in Input) (Input, error) {
	u, err := url.Parse(in.Source)
	if err != nil || !in.Streamed || (u.Scheme != "http" && u.Scheme != "https") || !strings.HasSuffix(u.Path, ".m3u8") {
		return in, refuse("a live input that is no playlist on Plex")
	}
	in.Live, in.Format, in.Name = true, "mpegts", ""
	return in, nil
}

// outputs reads each -map: one video stream encoded to H.264 through
// Plex's scale and format filters, at most one audio stream, copied or
// encoded to AAC through its resampler, and after it at most one subtitle
// stream copied.
func (j *Job) outputs(maps []string, chains []chain, perOut map[int]map[string]string) error {
	outs := make([]output, len(maps))
	for i, m := range maps {
		src, filters, over, err := resolve(m, chains)
		if err != nil {
			return err
		}
		outs[i] = output{src: src, filters: filters, overlay: over, opts: perOut[i]}
		if outs[i].opts == nil {
			outs[i].opts = map[string]string{}
		}
	}
	for idx := range perOut {
		if idx < 0 || idx >= len(outs) {
			return refuse("options for output %d of %d", idx, len(outs))
		}
	}
	video := -1
	for i, o := range outs {
		codec := o.opts["-codec"]
		switch {
		case codec == "":
			return refuse("output %d has no codec", i)
		case videoEncoders[codec]:
			if video >= 0 {
				return refuse("a second video output")
			}
			video = i
			if err := j.videoOut(o); err != nil {
				return err
			}
		case (audioCodecs[codec] != "" || codec == "copy") && j.Audio == nil:
			a, err := audioOut(o)
			if err != nil {
				return err
			}
			j.Audio = &a
		case codec == "copy":
			// After the audio, a copy is a subtitle stream Plex keeps in
			// the segments (a Live TV channel's DVB subtitles, finding I);
			// the worker holds it to a subtitle at open.
			if j.Subtitle != nil {
				return refuse("a second subtitle copy")
			}
			s, err := subtitleOut(o)
			if err != nil {
				return err
			}
			j.Subtitle = &s
		case audioCodecs[codec] != "":
			return refuse("a second audio output")
		default:
			return refuse("codec %q for output %d", codec, i)
		}
	}
	if video < 0 {
		return refuse("no H.264 video output")
	}
	return nil
}

func (j *Job) videoOut(o output) error {
	v := VideoOut{Stream: o.src}
	for _, f := range o.filters {
		switch f.name {
		case "scale":
			for _, kv := range f.args {
				switch kv.k {
				case "w", "h":
					n, err := strconv.Atoi(kv.v)
					if err != nil || n <= 0 {
						return refuse("scale %s=%q", kv.k, kv.v)
					}
					if kv.k == "w" {
						v.Width = n
					} else {
						v.Height = n
					}
				case "force_divisible_by":
				default:
					return refuse("scale option %q", kv.k)
				}
			}
		case "inlineass":
			style, captions, err := inlineStyle(f.args)
			if err != nil {
				return err
			}
			if j.Burn != nil {
				return refuse("a second burn-in")
			}
			// Its input and stream are -map_inlineass's, or the video's
			// own for captions (textBurn).
			j.Burn = &BurnIn{Style: style, Captions: captions}
		case "format":
			fmts := ""
			for _, kv := range f.args {
				if kv.k != "pix_fmts" {
					return refuse("format option %q", kv.k)
				}
				fmts = kv.v
			}
			pf, err := pixFmt(fmts)
			if err != nil {
				return err
			}
			v.PixFmt = pf
		case "yadif", "bwdif":
			// An interlaced channel (talos, 2026-12-16: channel 1009 on plex-1
			// was refused "video filter yadif"): the pool deinterlaces as the
			// pipeline does for a source whose field order says so, with its
			// own bwdif or vpp_qsv, so only the ask is kept; its options are
			// FFmpeg's own and none changes that.
			if err := deinterlaceArgs(f); err != nil {
				return err
			}
			v.Deinterlace = true
		default:
			return refuse("video filter %q", f.name)
		}
	}
	if v.Width == 0 || v.Height == 0 || v.PixFmt == "" {
		return refuse("a video output without Plex's scale and format")
	}
	if o.overlay != nil {
		if err := j.imageBurn(o.src, v, *o.overlay); err != nil {
			return err
		}
	}
	for k, val := range o.opts {
		var err error
		switch k {
		case "-codec", "-preset", "-x264opts":
		case "language":
			v.Language = val
		case "-crf":
			v.CRF, err = strconv.Atoi(val)
		case "-maxrate":
			v.MaxRate, err = bitRate(val)
		case "-bufsize":
			v.BufSize, err = bitRate(val)
		case "-r":
			v.FrameRate, err = frameRate(val)
		case "-force_key_frames":
			m := keyframeExpr.FindStringSubmatch(val)
			if m == nil {
				return refuse("-force_key_frames %q", val)
			}
			s, _ := strconv.ParseFloat(m[1], 64)
			v.KeyframeEvery = time.Duration(s * float64(time.Second))
		default:
			return refuse("video option %s", k)
		}
		if err != nil {
			return refuse("%s %q", k, val)
		}
	}
	if v.FrameRate.Den == 0 || v.KeyframeEvery <= 0 || v.MaxRate <= 0 || v.BufSize <= 0 {
		return refuse("a video output without a frame rate, forced keyframes, maxrate and bufsize")
	}
	j.Video = v
	return nil
}

// imageBurn reads Plex's image burn-in: an input stream (a PGS or VobSub
// track), scaled to the output's size, overlaid on the scaled video
// (finding B).
func (j *Job) imageBurn(video int, v VideoOut, o overlay) error {
	if o.src == video {
		return refuse("an overlay of the video stream on itself")
	}
	if len(o.filters) != 1 || o.filters[0].name != "scale" || len(o.filters[0].args) != 2 {
		return refuse("an overlay not scaled as Plex scales a subtitle")
	}
	w, errW := strconv.Atoi(o.filters[0].args[0].v)
	h, errH := strconv.Atoi(o.filters[0].args[1].v)
	if o.filters[0].args[0].k != "" || o.filters[0].args[1].k != "" || errW != nil || errH != nil {
		return refuse("overlay scale %v", o.filters[0].args)
	}
	if w != v.Width || h != v.Height {
		return refuse("a subtitle scaled to %dx%d, the video to %dx%d", w, h, v.Width, v.Height)
	}
	if j.Burn != nil {
		return refuse("a second burn-in")
	}
	j.Burn = &BurnIn{Input: 0, Stream: o.src, Image: true}
	return nil
}

// libassLines is the height libass draws a SubRip on (FFmpeg's SRT-to-ASS
// PlayResY); plexLines the picture Plex's inlineass sizes are for: its
// font_size 54 is a 5% subtitle on 1080 lines, a fifth of the picture on 288.
const libassLines, plexLines = 288.0, 1080.0

// inlineStyle reads Plex's inlineass filter into the ASS style libass is
// given: its overrides, then its font size (scaled by font_scale), outline
// and shadow, each from Plex's 1080 lines to libass's 288. Plex's font
// paths and the subtitle's language are its own: the worker draws with its
// own Noto Sans. captions is atsc_cc=1: the filter draws the video's own
// closed captions, not a subtitle stream (finding I).
func inlineStyle(args []kv) (style string, captions bool, err error) {
	var overrides string
	var outline, shadow float64 = -1, -1
	size, scale := 0, 1.0
	for _, a := range args {
		v := unescape(unescape(a.v)) // the graph's escaping, then the option string's
		var err error
		switch a.k {
		case "font_path", "fontconfig_file", "language":
		case "overrides":
			overrides = v
		case "font_size":
			size, err = strconv.Atoi(v)
		case "font_scale":
			scale, err = strconv.ParseFloat(v, 64)
		case "outline":
			outline, err = strconv.ParseFloat(v, 64)
		case "shadow":
			shadow, err = strconv.ParseFloat(v, 64)
		case "atsc_cc":
			switch v {
			case "0", "1":
				captions = v == "1"
			default:
				err = errors.New("not a switch")
			}
		default:
			return "", false, refuse("inlineass option %q", a.k)
		}
		if err != nil {
			return "", false, refuse("inlineass %s %q", a.k, v)
		}
	}
	var parts []string
	if overrides != "" {
		parts = append(parts, overrides)
	}
	k := libassLines / plexLines
	if size > 0 {
		parts = append(parts, fmt.Sprintf("Fontsize=%d", int(math.Round(float64(size)*scale*k))))
	}
	if outline >= 0 {
		parts = append(parts, "Outline="+strconv.FormatFloat(math.Round(outline*k*100)/100, 'f', -1, 64))
	}
	if shadow >= 0 {
		parts = append(parts, "Shadow="+strconv.FormatFloat(math.Round(shadow*k*100)/100, 'f', -1, 64))
	}
	return strings.Join(parts, ","), captions, nil
}

// textBurn ties an inlineass filter to -map_inlineass, which names the
// subtitle it burns, and to Plex's null output of the same: an embedded
// track by its index (0:9), a sidecar Plex copied into the session as its
// one subtitle (1:s:0).
//
// Captions name no subtitle: Plex's inlineass reads them off the video it
// filters, with neither -map_inlineass nor a null output (finding I).
func (j *Job) textBurn(mapped, nullMap string) error {
	text := j.Burn != nil && !j.Burn.Image
	if text && j.Burn.Captions {
		if mapped != "" || nullMap != "" {
			return refuse("captions burned in beside a subtitle %q", mapped+nullMap)
		}
		j.Burn.Input, j.Burn.Stream = 0, j.Video.Stream
		return nil
	}
	switch {
	case !text && mapped == "" && nullMap == "":
		return nil
	case !text && mapped != "":
		return refuse("-map_inlineass without an inlineass filter")
	case text && mapped == "":
		return refuse("an inlineass filter without -map_inlineass")
	case nullMap != mapped:
		return refuse("a null output of %s, the burn-in %s", nullMap, mapped)
	}
	m := inlineRef.FindStringSubmatch(mapped)
	if m == nil {
		return refuse("-map_inlineass %q", mapped)
	}
	in, _ := strconv.Atoi(m[1])
	n, _ := strconv.Atoi(m[3])
	if in >= len(j.Inputs) {
		return refuse("-map_inlineass names input %d of %d", in, len(j.Inputs))
	}
	if m[2] != "" && (!j.Inputs[in].Streamed || n != 0) {
		return refuse("-map_inlineass %q: by subtitle number only a sidecar's one subtitle", mapped)
	}
	j.Burn.Input, j.Burn.Stream = in, n
	return nil
}

// unescape removes one level of FFmpeg's backslash escaping.
func unescape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// deinterlaceOption is one of yadif's and bwdif's options and the values
// it takes, by name or number.
type deinterlaceOption struct {
	name   string
	values []string
}

// deinterlaceValues are those options in the order FFmpeg reads positional
// ones.
var deinterlaceValues = []deinterlaceOption{
	{"mode", []string{"0", "1", "2", "3", "send_frame", "send_field", "send_frame_nospatial", "send_field_nospatial"}},
	{"parity", []string{"-1", "0", "1", "auto", "tff", "bff"}},
	{"deint", []string{"0", "1", "all", "interlaced"}},
}

// deinterlaceArgs refuses a yadif or bwdif option or value FFmpeg's own
// filter would not take: the job is still Plex's, read, never guessed.
func deinterlaceArgs(f filter) error {
	for i, a := range f.args {
		k := a.k
		if k == "" {
			if i >= len(deinterlaceValues) {
				return refuse("%s argument %q", f.name, a.v)
			}
			k = deinterlaceValues[i].name
		}
		j := slices.IndexFunc(deinterlaceValues, func(o deinterlaceOption) bool { return o.name == k })
		if j < 0 || !slices.Contains(deinterlaceValues[j].values, a.v) {
			return refuse("%s %s=%q", f.name, k, a.v)
		}
	}
	return nil
}

// pixFmt is the format the encoder is given from Plex's allowed list: nv12,
// which QSV encodes, or yuv420p; both are the same 8-bit 4:2:0 to a player.
func pixFmt(list string) (string, error) {
	fmts := strings.Split(list, "|")
	for _, want := range []string{"nv12", "yuv420p"} {
		if slices.Contains(fmts, want) {
			return want, nil
		}
	}
	return "", refuse("pixel formats %q", list)
}

// speechnormOption is one of speechnorm's options: its name, its short
// name and what it takes.
type speechnormOption struct {
	name, short string
	min, max    float64 // a number's range
	kind        byte    // 'f' a number, 'b' 0 or 1, 'c' a channel list
}

// speechnormOptions are FFmpeg's af_speechnorm options in the order it reads
// positional ones.
var speechnormOptions = []speechnormOption{
	{"peak", "p", 0, 1, 'f'},
	{"expansion", "e", 1, 50, 'f'},
	{"compression", "c", 1, 50, 'f'},
	{"threshold", "t", 0, 1, 'f'},
	{"raise", "r", 0, 1, 'f'},
	{"fall", "f", 0, 1, 'f'},
	{"channels", "h", 0, 0, 'c'},
	{"invert", "i", 0, 1, 'b'},
	{"link", "l", 0, 1, 'b'},
	{"rms", "m", 0, 1, 'f'},
}

var speechnormChannels = regexp.MustCompile(`^[A-Za-z0-9+|.-]+$`)

// speechnormFilter reads Plex's "Boost Voices" filter: only options FFmpeg's
// own speechnorm takes, at values it takes, and returns the filter as the
// pool's graph is given it (options by their full names, in the order read).
func speechnormFilter(f filter) (string, error) {
	var out []string
	seen := map[string]bool{}
	for i, a := range f.args {
		j := i
		if a.k != "" {
			j = slices.IndexFunc(speechnormOptions, func(o speechnormOption) bool { return o.name == a.k || o.short == a.k })
		}
		if j < 0 || j >= len(speechnormOptions) {
			return "", refuse("speechnorm option %q", a.k+"="+a.v)
		}
		o := speechnormOptions[j]
		if seen[o.name] {
			return "", refuse("speechnorm option %s twice", o.name)
		}
		seen[o.name] = true
		switch o.kind {
		case 'f':
			n, err := strconv.ParseFloat(a.v, 64)
			if err != nil || math.IsNaN(n) || n < o.min || n > o.max {
				return "", refuse("speechnorm %s=%q", o.name, a.v)
			}
		case 'b':
			if a.v != "0" && a.v != "1" {
				return "", refuse("speechnorm %s=%q", o.name, a.v)
			}
		case 'c':
			if !speechnormChannels.MatchString(a.v) {
				return "", refuse("speechnorm %s=%q", o.name, a.v)
			}
		}
		out = append(out, o.name+"="+a.v)
	}
	if len(out) == 0 {
		return "speechnorm", nil
	}
	return "speechnorm=" + strings.Join(out, ":"), nil
}

// audioCodecs are the encoders Plex names for a converted audio stream and
// what the job calls them: AAC, and MP3, which it asks of LAME when Boost
// Voices is on for a Live TV channel (talos, 2026-12-16: "-codec:1
// libmp3lame -q:1 0").
var audioCodecs = map[string]string{"aac": "aac", "libmp3lame": "mp3"}

func audioOut(o output) (AudioOut, error) {
	a := AudioOut{Stream: o.src, Copy: o.opts["-codec"] == "copy", Language: o.opts["language"]}
	if !a.Copy {
		c, ok := audioCodecs[o.opts["-codec"]]
		if !ok {
			return a, refuse("audio codec %q", o.opts["-codec"])
		}
		a.Codec = c
	}
	for _, f := range o.filters {
		if a.Copy || (f.name != "aresample" && f.name != "speechnorm") {
			return a, refuse("audio filter %q", f.name)
		}
		if f.name == "speechnorm" {
			s, err := speechnormFilter(f)
			if err != nil {
				return a, err
			}
			a.SpeechNorm = s
			continue
		}
		for _, kv := range f.args {
			switch kv.k {
			case "async", "rematrix_maxval":
			case "ochl":
				switch kv.v {
				case "stereo":
					a.Channels = 2
				case "mono":
					a.Channels = 1
				default:
					return a, refuse("channel layout %q", kv.v)
				}
			case "osr":
				n, err := strconv.Atoi(kv.v)
				if err != nil || n <= 0 {
					return a, refuse("osr %q", kv.v)
				}
				a.SampleRate = n
			default:
				return a, refuse("aresample option %q", kv.k)
			}
		}
	}
	for k, val := range o.opts {
		switch k {
		case "-codec", "language":
		case "-copypriorss":
			// 0: no audio before -ss, which the pool drops anyway.
			if val != "0" {
				return a, refuse("-copypriorss %q", val)
			}
		case "-b":
			n, err := bitRate(val)
			if err != nil {
				return a, refuse("-b %q", val)
			}
			a.BitRate = n
		case "-q":
			// LAME's VBR quality, as FFmpeg's -q gives it: 0 the best to 9.
			n, err := strconv.Atoi(val)
			if a.Codec != "mp3" || err != nil || n < 0 || n > 9 {
				return a, refuse("-q %q for %s", val, o.opts["-codec"])
			}
			a.VBR, a.Quality = true, n
		default:
			return a, refuse("audio option %s", k)
		}
	}
	switch {
	case a.Copy:
	case a.VBR && a.BitRate != 0:
		return a, refuse("an MP3 output with both a bit rate and a quality")
	case !a.VBR && a.BitRate == 0:
		return a, refuse("an %s output with no bit rate", o.opts["-codec"])
	}
	return a, nil
}

// subtitleOut reads a subtitle stream copied as it is: an input stream,
// through no filter, its language Plex's.
func subtitleOut(o output) (SubtitleOut, error) {
	if len(o.filters) > 0 || o.overlay != nil {
		return SubtitleOut{}, refuse("a copied subtitle through a filter")
	}
	for k := range o.opts {
		if k != "-codec" && k != "language" {
			return SubtitleOut{}, refuse("subtitle option %s", k)
		}
	}
	return SubtitleOut{Stream: o.src, Language: o.opts["language"]}, nil
}

// muxer reads the output's format: Plex's stream segmenter writing
// MPEG-TS segments named media-%05d.ts and listing them in CSV, or Plex
// Web's DASH muxer, as the remux pool reads it.
func (j *Job) muxer(opts map[string]string, target string) error {
	f := opts["-f"]
	other := dashOptions
	if f == "dash" {
		other = segmentOptions
	}
	for _, o := range other {
		if _, ok := opts[o]; ok {
			return refuse("%s with the %s muxer", o, f)
		}
	}
	if f != "ssegment" && j.Subtitle != nil {
		return refuse("a subtitle copied into the %s muxer", f)
	}
	switch f {
	case "dash":
		if target != "dash" {
			return refuse("dash output %q", target)
		}
		for _, o := range []string{"-init_seg_name", "-media_seg_name", "-manifest_name"} {
			if opts[o] == "" {
				return refuse("dash without %s", o)
			}
		}
		j.Output = OutputDASH
		s := Segmenting{Pattern: remux.MediaName, StartNumber: 1}
		var err error
		if s.Duration, err = seconds(opts["-seg_duration"]); err != nil || s.Duration <= 0 {
			return refuse("-seg_duration %q", opts["-seg_duration"])
		}
		if v, ok := opts["-skip_to_segment"]; ok {
			if s.StartNumber, err = strconv.Atoi(v); err != nil || s.StartNumber < 1 {
				return refuse("-skip_to_segment %q", v)
			}
		}
		if v, ok := opts["-window_size"]; ok {
			if s.ListSize, err = strconv.Atoi(v); err != nil || s.ListSize < 0 {
				return refuse("-window_size %q", v)
			}
		}
		j.Segments = s
		return nil
	case "ssegment":
		if sf := opts["-segment_format"]; sf != "mpegts" {
			return refuse("segment format %q", sf)
		}
		if !segmentPatten.MatchString(target) {
			return refuse("segment pattern %q", target)
		}
		j.Output = OutputHLS
		s := Segmenting{Pattern: target}
		var err error
		if s.Duration, err = seconds(opts["-segment_time"]); err != nil || s.Duration <= 0 {
			return refuse("-segment_time %q", opts["-segment_time"])
		}
		if v, ok := opts["-segment_time_delta"]; ok {
			if s.TimeDelta, err = seconds(v); err != nil || s.TimeDelta < 0 {
				return refuse("-segment_time_delta %q", v)
			}
		}
		if v, ok := opts["-segment_start_number"]; ok {
			if s.StartNumber, err = strconv.Atoi(v); err != nil || s.StartNumber < 0 {
				return refuse("-segment_start_number %q", v)
			}
		}
		if v, ok := opts["-segment_list_size"]; ok {
			if s.ListSize, err = strconv.Atoi(v); err != nil || s.ListSize < 0 {
				return refuse("-segment_list_size %q", v)
			}
		}
		if j.SegmentListURL == "" {
			return refuse("no segment list")
		}
		j.Segments = s
		return nil
	default:
		return refuse("muxer %q", f)
	}
}

func seconds(v string) (time.Duration, error) {
	s, err := strconv.ParseFloat(v, 64)
	return time.Duration(math.Round(s * float64(time.Second))), err
}

// frameRate is -r as the encoder takes it. Plex prints a rational rate as
// a float (23.975999999999999), and Intel's runtime refuses an irregular
// fraction (clustarr, 2026-10-20: hevc_qsv failed -38), so a rate within
// 1e-4 of an NTSC rate is that rate, and any other is read to the
// millihertz.
func frameRate(v string) (Rational, error) {
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || f <= 0 || f > 1000 {
		return Rational{}, fmt.Errorf("frame rate %q", v)
	}
	for _, n := range []int{24, 30, 48, 60, 120} {
		ntsc := float64(n) * 1000 / 1001
		if math.Abs(f-ntsc)/ntsc < 1e-4 {
			return Rational{Num: n * 1000, Den: 1001}, nil
		}
	}
	m := int(math.Round(f * 1000))
	g := gcd(m, 1000)
	return Rational{Num: m / g, Den: 1000 / g}, nil
}

func gcd(a, b int) int {
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

// bitRate reads ffmpeg's "256k", "1M" or a plain number.
func bitRate(v string) (int64, error) {
	mult := int64(1)
	switch {
	case strings.HasSuffix(v, "k"):
		mult, v = 1000, strings.TrimSuffix(v, "k")
	case strings.HasSuffix(v, "M"):
		mult, v = 1000000, strings.TrimSuffix(v, "M")
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err == nil && n <= 0 {
		err = fmt.Errorf("bit rate %q", v)
	}
	return n * mult, err
}
