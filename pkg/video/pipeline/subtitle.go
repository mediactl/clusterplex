package pipeline

import (
	"fmt"
	"strings"
	"time"

	"github.com/obinnaokechukwu/ffgo"
	"github.com/obinnaokechukwu/ffgo/avcodec"
	"github.com/obinnaokechukwu/ffgo/avutil"

	"github.com/mediactl/clusterplex/pkg/video"
)

// copiedSubtitles are the subtitle codecs MPEG-TS carries as they are, so
// the segments keep them copied: a broadcast's DVB subtitles and teletext.
var copiedSubtitles = map[string]bool{"dvb_subtitle": true, "dvb_teletext": true}

// subtitleStream is the input stream a job's copied subtitle is. Plex
// names it by its own stream index, which counts a stream Plex makes of
// the video's closed captions (eia_608) and FFmpeg does not: Live TV's
// Hallmark Channel is h264, aac, aac, dvb_subtitle to FFmpeg, and Plex
// copies the subtitle as 0:4 (talos, 2026-12-08). So it is the stream at
// Plex's index or the one before it, whichever is a subtitle MPEG-TS
// carries in the job's language; failing both, the input's only such
// subtitle. A subtitle with no language matches any: Plex's grabber
// writes the session's segments with no stream metadata, so FFmpeg's TS
// muxer tags a DVB subtitle "und" (talos, 2026-12-08: 0:4 refused on
// Hallmark though the channel's subtitle is English).
func subtitleStream(streams []*ffgo.StreamInfo, want video.SubtitleOut) (*ffgo.StreamInfo, error) {
	ok := func(s *ffgo.StreamInfo) bool {
		return s.Type == ffgo.MediaTypeSubtitle && copiedSubtitles[s.Codec] &&
			(want.Language == "" || unknownLanguage(s.Language) || strings.EqualFold(s.Language, want.Language))
	}
	for _, n := range []int{want.Stream, want.Stream - 1} {
		for _, s := range streams {
			if s.Index == n && ok(s) {
				return s, nil
			}
		}
	}
	var only *ffgo.StreamInfo
	for _, s := range streams {
		if ok(s) {
			if only != nil {
				only = nil
				break
			}
			only = s
		}
	}
	if only != nil {
		return only, nil
	}
	return nil, fmt.Errorf("%w: neither stream %d nor %d is a subtitle in %q MPEG-TS carries, nor is one alone (the input: %s)",
		video.ErrShape, want.Stream, want.Stream-1, want.Language, describeStreams(streams))
}

// unknownLanguage is a stream language that names none: missing, or
// ISO 639-2's "und", which FFmpeg's TS muxer writes for a subtitle without one.
func unknownLanguage(l string) bool { return l == "" || strings.EqualFold(l, "und") }

// describeStreams names an input's streams for a refusal, so the log says
// what the worker saw: "0 video h264, 1 audio aac eng, 3 subtitle dvb_subtitle und".
func describeStreams(streams []*ffgo.StreamInfo) string {
	if len(streams) == 0 {
		return "no streams"
	}
	parts := make([]string, 0, len(streams))
	for _, s := range streams {
		p := fmt.Sprintf("%d %s %s", s.Index, mediaTypeName(s.Type), s.Codec)
		if s.Language != "" {
			p += " " + s.Language
		}
		parts = append(parts, p)
	}
	return strings.Join(parts, ", ")
}

func mediaTypeName(t ffgo.MediaType) string {
	switch t {
	case ffgo.MediaTypeVideo:
		return "video"
	case ffgo.MediaTypeAudio:
		return "audio"
	case ffgo.MediaTypeSubtitle:
		return "subtitle"
	default:
		return "other"
	}
}

// openSubtitleCopy adds the copied subtitle to the muxer the video opens.
func (c *cutter) openSubtitleCopy(si *ffgo.StreamInfo) { c.scopy = si }

// subtitle takes a packet of the copied subtitle (valid only during the
// call), taken back by -start_at_zero's shift. A display set from before
// the output's start (before -ss, or ahead of the first picture) stands
// from the start: before it, MPEG-TS would carry its time wrapped, 26.5 h
// on. A broadcast's DVB
// subtitles also step back in decode time (Hallmark's by about 0.6 s every
// few seconds, talos, 2026-12-08), which the TS muxer refuses; such a
// packet is moved to just past the last, as ffmpeg(1) moves a
// non-monotonic one, rather than lose the display it carries.
func (c *cutter) subtitle(p *ffgo.Packet, shiftBy, start time.Duration) error {
	tb := c.scopy.TimeBase
	if p.PTS() == avutil.AV_NOPTS_VALUE {
		return nil // nowhere to place it
	}
	cl, err := p.Clone()
	if err != nil {
		return err
	}
	if shiftBy > 0 {
		shift(cl, -ticks(shiftBy, tb))
	}
	pts, dts := cl.PTS(), cl.DTS()
	if dts == avutil.AV_NOPTS_VALUE {
		dts = pts
	}
	floor := ticks(start, tb)
	pts, dts = max(pts, floor), max(dts, floor)
	if c.sQueuedSet && dts <= c.sQueued {
		dts = c.sQueued + 1
		pts = max(pts, dts)
	}
	avcodec.SetPacketPTS(cl.Raw(), pts)
	avcodec.SetPacketDTS(cl.Raw(), dts)
	c.sQueued, c.sQueuedSet = dts, true
	c.sq = append(c.sq, queued{p: cl, dts: toTime(dts, tb), pts: toTime(pts, tb), end: packetEnd(cl, tb, 0)})
	return c.pump(false)
}
