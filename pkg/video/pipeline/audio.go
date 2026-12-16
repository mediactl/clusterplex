package pipeline

import (
	"fmt"
	"strconv"
	"time"

	"github.com/obinnaokechukwu/ffgo"
	"github.com/obinnaokechukwu/ffgo/avcodec"
	"github.com/obinnaokechukwu/ffgo/avutil"

	"github.com/mediactl/clusterplex/pkg/video"
)

// audioPath is the mapped audio: copied, or decoded, resampled to Plex's
// layout and rate (its aresample) and encoded to AAC at Plex's bit rate, or
// to MP3 at its bit rate or LAME quality.
type audioPath struct {
	job     video.Job
	in      *input
	c       segmenter
	sd      *ffgo.StreamDecoder
	refused refusals
	enc     *ffgo.AudioEncoder
	res     *ffgo.Resampler
	norm    *ffgo.FilterGraph // Boost Voices: speechnorm after the resample
	rate    int
	layout  string
	format  ffgo.SampleFormat // the encoder's: the resample's, or speechnorm's out
	shift   int64             // -start_at_zero's shift in the decoder's time base
}

func newAudioPath(job video.Job, in *input, c segmenter) (*audioPath, error) {
	a, src := job.Audio, in.audio
	ap := &audioPath{job: job, in: in, c: c}
	if a.Copy {
		c.openAudioCopy(src)
		return ap, nil
	}
	ap.rate = a.SampleRate
	if ap.rate == 0 {
		ap.rate = src.SampleRate
	}
	switch a.Channels {
	case 1:
		ap.layout = "mono"
	case 2:
		ap.layout = "stereo"
	default:
		ap.layout = src.ChannelLayout
	}
	sd, err := in.d.NewStreamDecoder(src.Index, nil)
	if err != nil {
		return nil, fmt.Errorf("audio decoder: %w", err)
	}
	ap.sd = sd
	ap.shift = int64(in.shift.Seconds() * float64(sd.TimeBase().Den) / float64(sd.TimeBase().Num))
	cfg := encoderFor(a)
	cfg.SampleRate, cfg.Layout, cfg.InputTimeBase, cfg.GlobalHeader = ap.rate, ap.layout, sd.TimeBase(), c.globalHeader()
	ap.format = ffgo.SampleFormatFLTP
	if cfg.EncoderName == "libmp3lame" {
		ap.format = ffgo.SampleFormatS32P
	}
	if ap.enc, err = ffgo.NewAudioEncoder(cfg); err != nil {
		_ = sd.Close()
		return nil, fmt.Errorf("%s: %w", cfg.EncoderName, err)
	}
	c.openAudio(ap.enc)
	return ap, nil
}

// ffQP2Lambda is FFmpeg's FF_QP2LAMBDA: -q n sets global_quality n*118.
const ffQP2Lambda = 118

// encoderFor is the encoder a converted stream asks: AAC at its bit rate,
// or LAME at its bit rate or, as ffmpeg -q gives it, its VBR quality. ffgo
// opens no encoder without a bit rate, and LAME reads none in VBR, so a VBR
// job carries LAME's ceiling. ffgo feeds an encoder its codec's first sample
// format: planar float for AAC, planar 32-bit for LAME (newAudioPath).
func encoderFor(a *video.AudioOut) ffgo.AudioEncoderConfig2 {
	if a.Codec != "mp3" {
		return ffgo.AudioEncoderConfig2{EncoderName: "aac", BitRate: a.BitRate}
	}
	cfg := ffgo.AudioEncoderConfig2{EncoderName: "libmp3lame", BitRate: a.BitRate}
	if a.VBR {
		cfg.BitRate = 320_000
		cfg.Options = map[string]string{"flags": "+qscale", "global_quality": strconv.Itoa(a.Quality * ffQP2Lambda)}
	}
	return cfg
}

func (a *audioPath) close() {
	if a.norm != nil {
		_ = a.norm.Close()
	}
	if a.res != nil {
		_ = a.res.Close()
	}
	if a.enc != nil {
		_ = a.enc.Close()
	}
	if a.sd != nil {
		_ = a.sd.Close()
	}
}

// send takes one audio packet; one before -ss is dropped, as Plex's
// accurate seek drops it.
func (a *audioPath) send(p *ffgo.Packet) error {
	src := a.in.audio
	if ts := p.PTS(); a.job.Start > 0 && ts != avutil.AV_NOPTS_VALUE && a.in.at(ts, src.TimeBase) < a.job.Start {
		return nil
	}
	if a.sd == nil {
		c, err := p.Clone()
		if err != nil {
			return err
		}
		defer func() { _ = c.Free() }()
		if a.in.shift > 0 {
			off := int64(a.in.shift.Seconds() * float64(src.TimeBase.Den) / float64(src.TimeBase.Num))
			for _, set := range []struct {
				get func() int64
				put func(int64)
			}{
				{c.PTS, func(v int64) { avcodec.SetPacketPTS(c.Raw(), v) }},
				{c.DTS, func(v int64) { avcodec.SetPacketDTS(c.Raw(), v) }},
			} {
				if v := set.get(); v != avutil.AV_NOPTS_VALUE {
					set.put(v - off)
				}
			}
		}
		return a.c.audio(c)
	}
	return decode(a.sd, p, a.frame, &a.refused)
}

func (a *audioPath) frame(f ffgo.Frame) error {
	var err error
	if a.res == nil {
		if a.res, err = ffgo.NewResampler(
			ffgo.AudioFormat{SampleRate: a.in.audio.SampleRate, Layout: f.ChannelLayout(), SampleFormat: ffgo.SampleFormat(f.Format())},
			ffgo.AudioFormat{SampleRate: a.rate, Layout: a.layout, SampleFormat: a.resampleFormat()}); err != nil {
			return fmt.Errorf("resampler: %w", err)
		}
	}
	r, err := a.res.Resample(f)
	if err != nil {
		return err
	}
	if r.IsNil() {
		return nil
	}
	defer func() { _ = r.Free() }()
	r.SetPTS(f.PTS() - a.shift)
	return a.encode(r)
}

// resampleFormat is what the resample makes: planar float for speechnorm,
// which takes no other, else the encoder's own.
func (a *audioPath) resampleFormat() ffgo.SampleFormat {
	if a.job.Audio.SpeechNorm != "" {
		return ffgo.SampleFormatFLTP
	}
	return a.format
}

// encode gives a resampled frame to the encoder, through Plex's speechnorm
// when the job asks it.
func (a *audioPath) encode(r ffgo.Frame) error {
	if a.job.Audio.SpeechNorm == "" {
		return a.enc.Encode(r, a.c.audio)
	}
	if a.norm == nil {
		filters := a.job.Audio.SpeechNorm
		if a.format != ffgo.SampleFormatFLTP {
			filters += ",aformat=sample_fmts=s32p"
		}
		g, err := ffgo.NewFilterGraph(ffgo.FilterGraphConfig{
			SampleRate: a.rate, Layout: a.layout, SampleFmt: ffgo.SampleFormatFLTP,
			TimeBase: a.sd.TimeBase(), Filters: filters,
		})
		if err != nil {
			return fmt.Errorf("speechnorm: %w", err)
		}
		a.norm = g
	}
	return a.encodeAll(a.norm.Filter(&r))
}

func (a *audioPath) encodeAll(fs []*ffgo.Frame, err error) error {
	for _, f := range fs {
		if err == nil {
			err = a.enc.Encode(*f, a.c.audio)
		}
		_ = f.Free()
	}
	return err
}

func (a *audioPath) flush() error {
	if a.sd == nil {
		return nil
	}
	if err := decode(a.sd, nil, a.frame, &a.refused); err != nil {
		return err
	}
	if a.res != nil {
		tail, err := a.res.Flush()
		if err == nil && !tail.IsNil() {
			err = a.encode(tail)
			_ = tail.Free()
		}
		if err != nil {
			return err
		}
	}
	if a.norm != nil {
		if err := a.encodeAll(a.norm.Flush()); err != nil {
			return err
		}
	}
	return a.enc.Flush(a.c.audio)
}

// packetEnd is a packet's end time: its pts plus its duration, or frame
// when it carries none.
func packetEnd(p *ffgo.Packet, tb ffgo.Rational, frame time.Duration) time.Duration {
	if d := avcodec.GetPacketDuration(p.Raw()); d > 0 {
		return toTime(p.PTS()+d, tb)
	}
	return toTime(p.PTS(), tb) + frame
}
