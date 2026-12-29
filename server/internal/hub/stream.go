package hub

import (
	"log"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"cvms/server/internal/db"
	"cvms/shared/media"
	"cvms/shared/protocol"
	"cvms/shared/redact"
)

// Frame is one access unit delivered to viewers.
type Frame struct {
	Codec string // h264 | h265
	AU    media.AU
	TS    int64 // microseconds
	Key   bool
	VPS   []byte
	SPS   []byte
	PPS   []byte
}

// Viewer receives frames of one stream in one codec.
type Viewer struct {
	ch      chan Frame
	done    chan struct{}
	once    sync.Once
	needKey bool // guarded by stream.mu
	s       *stream
	Camera  *db.Camera
	Profile string
	// Codec is what this viewer receives: h264 or h265.
	Codec   string
	h265OK  bool // the browser can decode H.265
	queued  atomic.Int64
	dropped atomic.Int64
}

// viewerQueueBytes caps the video buffered per viewer: a stalled browser
// must not pile up megabytes of 4K keyframes. The frame count alone does not
// bound the memory, because a 4K keyframe is ~2 MB.
const viewerQueueBytes = 8 << 20

// Frames returns the frame channel.
func (v *Viewer) Frames() <-chan Frame { return v.ch }

// Release returns the memory accounting of a frame read from Frames. Every
// consumer must call it after each read, or the viewer would believe its
// buffer stays full and drop everything until the next keyframe.
func (v *Viewer) Release(f Frame) { v.queued.Add(-auBytes(f.AU)) }

// auBytes is the approximate serialized size of an access unit.
func auBytes(au media.AU) int64 {
	n := int64(len(au)) * 4 // start codes
	for _, nal := range au {
		n += int64(len(nal))
	}
	return n
}

// Done is closed when the hub drops the viewer.
func (v *Viewer) Done() <-chan struct{} { return v.done }

func (v *Viewer) close() { v.once.Do(func() { close(v.done) }) }

// push is called with stream.mu held.
func (v *Viewer) push(f Frame) {
	if v.needKey {
		if !f.Key {
			v.dropped.Add(1)
			return
		}
		v.needKey = false
	}
	n := auBytes(f.AU)
	if v.queued.Add(n) > viewerQueueBytes {
		v.queued.Add(-n)
		v.dropped.Add(1)
		v.needKey = true // too much buffered: drop until next keyframe
		return
	}
	select {
	case v.ch <- f:
	default:
		v.queued.Add(-n)
		v.dropped.Add(1)
		v.needKey = true // channel buffer full: drop until next keyframe
	}
}

// streamKey identifies one upstream from a client. Codec is "" for the
// camera's native codec or "h264" when the client transcodes.
type streamKey struct {
	cam     int64
	profile string
	codec   string
}

// run is one upstream session (stream_start .. stop).
type run struct {
	id         uint32
	owner      *conn  // connection that started this upstream
	codec      string // codec pushed by the client
	transcoded bool   // the client transcoded
	limited    bool   // the client could not transcode and pushes H.265
	tc         *transcoder
	tcStarting bool
	tcStarts   int              // transcoder starts in this run (diagnostics)
	tcRetryAt  time.Time        // no transcoder start before this (after a crash)
	inParams   media.ParamCache // H.265 input (conn goroutine only)
	out264     media.ParamCache // H.264 output (single producer)
	out265     media.ParamCache // H.265 passthrough (conn goroutine only)
}

type stream struct {
	key      streamKey
	clientID int64
	camUID   string

	mu          sync.Mutex
	viewers     map[*Viewer]struct{}
	n264        int // viewers that want H.264
	run         *run
	lastFrame   time.Time // any frame of the current run (or the run start)
	last264     time.Time // last H.264 frame delivered (native or transcoded)
	gotFirst    bool      // the current run delivered a frame
	lastAttempt time.Time
	lastErr     string
	fails       int // consecutive failed runs; drives the retry backoff
	starts      atomic.Int64
	idleTimer   *time.Timer
}

// retryAfterLocked is how long to wait before restarting a failed run: 5 s,
// doubling per consecutive failure up to a minute. A camera that keeps dying
// must not be probed every 5 s forever — each attempt costs the client an
// ffprobe plus an RTSP session. Requires stream.mu.
func (s *stream) retryAfterLocked() time.Duration {
	d := 5 * time.Second << min(s.fails, 4)
	if d > time.Minute {
		d = time.Minute
	}
	return d
}

// Subscribe adds a viewer. h265OK tells whether the browser can decode
// H.265; if the camera sends H.265 and the browser cannot, the viewer gets
// H.264 transcoded on the server or on the client (h265_fallback).
func (h *Hub) Subscribe(cam *db.Camera, profile string, h265OK bool) (*Viewer, error) {
	if profile != protocol.ProfileMain {
		profile = protocol.ProfileSub
	}
	if !h.cfg.H265Passthrough {
		h265OK = false
	}
	native := cam.Main.Codec
	if profile == protocol.ProfileSub && cam.Sub.Available {
		native = cam.Sub.Codec
	}
	want := protocol.CodecH264
	key := streamKey{cam: cam.ID, profile: profile}
	if native == protocol.CodecH265 {
		if h265OK {
			want = protocol.CodecH265
		} else if h.cfg.H265Fallback == "client" {
			key.codec = protocol.CodecH264
		}
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	s := h.streams[key]
	if s == nil {
		s = &stream{key: key, clientID: cam.ClientID, camUID: cam.CamUID, viewers: map[*Viewer]struct{}{}}
		h.streams[key] = s
	}
	v := &Viewer{ch: make(chan Frame, 90), done: make(chan struct{}), needKey: true, s: s, Camera: cam, Profile: profile, Codec: want, h265OK: h265OK}
	s.mu.Lock()
	if s.run != nil && s.run.limited && h265OK {
		v.Codec = protocol.CodecH265 // no transcode needed for this browser
	}
	if s.idleTimer != nil {
		s.idleTimer.Stop()
		s.idleTimer = nil
	}
	s.viewers[v] = struct{}{}
	if v.Codec == protocol.CodecH264 {
		s.n264++
	}
	running := s.run != nil
	h.ensureTranscoderLocked(s)
	s.mu.Unlock()
	if !running {
		h.startLocked(s)
	}
	return v, nil
}

// Unsubscribe removes a viewer. The upstream stops after the idle delay.
func (h *Hub) Unsubscribe(v *Viewer) {
	h.mu.Lock()
	defer h.mu.Unlock()
	v.close()
	s := v.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.viewers[v]; !ok {
		return
	}
	delete(s.viewers, v)
	if v.Codec == protocol.CodecH264 {
		s.n264--
	}
	h.ensureTranscoderLocked(s)
	if len(s.viewers) > 0 {
		return
	}
	idle := time.Duration(h.cfg.StreamIdleSeconds) * time.Second
	s.idleTimer = time.AfterFunc(idle, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		s.mu.Lock()
		empty := len(s.viewers) == 0
		s.mu.Unlock()
		if empty && h.streams[s.key] == s {
			h.stopLocked(s, true)
			delete(h.streams, s.key)
		}
	})
}

// StreamInfo returns the pushed codec, whether H.264 is produced by
// transcoding for this viewer, and the last error.
func (h *Hub) StreamInfo(v *Viewer) (codec string, transcoded bool, lastErr string) {
	s := v.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.run; r != nil {
		return r.codec, r.transcoded || (r.codec == protocol.CodecH265 && v.Codec == protocol.CodecH264), s.lastErr
	}
	return "", false, s.lastErr
}

// dropStreamsLocked stops matching streams and closes their viewers.
func (h *Hub) dropStreamsLocked(match func(*stream) bool) {
	for k, s := range h.streams {
		if !match(s) {
			continue
		}
		h.stopLocked(s, true)
		s.mu.Lock()
		for v := range s.viewers {
			v.close()
		}
		if s.idleTimer != nil {
			s.idleTimer.Stop()
		}
		s.mu.Unlock()
		delete(h.streams, k)
	}
}

func (h *Hub) startClientStreamsLocked(clientID int64) {
	for _, s := range h.streams {
		if s.clientID != clientID {
			continue
		}
		s.mu.Lock()
		need := s.run == nil && len(s.viewers) > 0
		s.mu.Unlock()
		if need {
			h.startLocked(s)
		}
	}
}

// startLocked asks the client to push the stream. Requires hub.mu.
func (h *Hub) startLocked(s *stream) {
	s.mu.Lock()
	s.lastAttempt = time.Now()
	s.mu.Unlock()
	c := h.conns[s.clientID]
	if c == nil || c.status != protocol.StatusApproved {
		return
	}
	r := &run{id: h.newIDLocked(), owner: c}
	s.starts.Add(1)
	r.out264.Codec = protocol.CodecH264
	r.out265.Codec = protocol.CodecH265
	r.inParams.Codec = protocol.CodecH265
	s.mu.Lock()
	s.run = r
	s.lastFrame = time.Now()
	s.last264 = time.Now()
	s.gotFirst = false
	s.mu.Unlock()
	h.byID[r.id] = s
	c.sendJSON(protocol.TypeStreamStart, protocol.StreamStart{StreamID: r.id, CameraID: s.camUID, Profile: s.key.profile, Codec: s.key.codec})
}

// stopLocked ends the current run. Requires hub.mu.
func (h *Hub) stopLocked(s *stream, notify bool) {
	s.mu.Lock()
	r := s.run
	s.run = nil
	if r != nil && r.tc != nil {
		r.tc.Close()
		r.tc = nil
	}
	s.mu.Unlock()
	if r == nil {
		return
	}
	delete(h.byID, r.id)
	if notify {
		if c := h.conns[s.clientID]; c != nil {
			c.sendJSON(protocol.TypeStreamStop, protocol.StreamStop{StreamID: r.id})
		}
	}
}

// ensureTranscoderLocked starts the server-side H.265 -> H.264 transcoder
// only while at least one H.264 viewer watches an H.265 run, and stops it
// when the last one leaves. Requires stream.mu.
func (h *Hub) ensureTranscoderLocked(s *stream) {
	r := s.run
	if r == nil || r.codec != protocol.CodecH265 {
		return
	}
	need := s.needTranscodeLocked(r)
	switch {
	case need && r.tc == nil && !r.tcStarting:
		r.tcStarting = true
		if wait := time.Until(r.tcRetryAt); wait > 0 {
			// ffmpeg crashed a moment ago: do not restart it in a tight loop
			time.AfterFunc(wait, func() { h.startTranscoder(s, r) })
		} else {
			go h.startTranscoder(s, r)
		}
	case !need && r.tc != nil:
		r.tc.Close()
		r.tc = nil
	}
}

// needTranscodeLocked reports whether some viewer depends on the server's
// transcoder. On a limited run, browsers with H.265 are about to reconnect
// for the native stream, so they do not count.
func (s *stream) needTranscodeLocked(r *run) bool {
	if !r.limited {
		return s.n264 > 0
	}
	for v := range s.viewers {
		if v.Codec == protocol.CodecH264 && !v.h265OK {
			return true
		}
	}
	return false
}

// transcoderRetry is the pause before a crashed transcoder is restarted.
var transcoderRetry = 3 * time.Second

func (h *Hub) startTranscoder(s *stream, r *run) {
	s.mu.Lock()
	if s.run != r || !s.needTranscodeLocked(r) {
		r.tcStarting = false
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	pipe := h.Pipeline()
	var tc *transcoder
	var tcMu sync.Mutex // tc is assigned after onExit may already run
	tcMu.Lock()
	tc, err := newTranscoder(h.ffmpeg, pipe, func(au media.AU) {
		h.deliver(s, r, protocol.CodecH264, au, time.Now().UnixMicro())
	}, func(msg string) {
		tcMu.Lock()
		dead := tc
		tcMu.Unlock()
		h.transcoderExited(s, r, dead, msg)
	}, &h.ffmpegProcesses)
	tcMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	r.tcStarting = false
	if err != nil {
		h.transcoderStartFailures.Add(1)
		log.Printf("transcoder start: %v", err)
		s.lastErr = "transcoder: " + err.Error()
		r.tcRetryAt = time.Now().Add(transcoderRetry)
		if s.run == r && s.needTranscodeLocked(r) {
			h.ensureTranscoderLocked(s)
		}
		return
	}
	if s.run != r || !s.needTranscodeLocked(r) {
		tc.Close()
		return
	}
	r.tcStarts++
	if tc.dead.Load() { // exited before we got here
		r.tcRetryAt = time.Now().Add(transcoderRetry)
		h.ensureTranscoderLocked(s)
		return
	}
	r.tc = tc
	s.last264 = time.Now() // give the new transcoder time to produce output
}

// transcoderExited forgets a transcoder whose ffmpeg died, so the next
// check starts a new one; without this the H.264 viewers would wait
// forever while the H.265 run looks healthy.
func (h *Hub) transcoderExited(s *stream, r *run, tc *transcoder, msg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if tc != nil && r.tc == tc {
		r.tc = nil
	}
	if s.run != r {
		return
	}
	s.lastErr = "transcoder: " + redact.URLs(msg)
	r.tcRetryAt = time.Now().Add(transcoderRetry)
	h.ensureTranscoderLocked(s)
}

// restartTranscoderLocked replaces a transcoder that produces nothing.
// Requires stream.mu.
func (h *Hub) restartTranscoderLocked(s *stream) {
	r := s.run
	if r == nil || r.tc == nil {
		return
	}
	r.tc.Close()
	r.tc = nil
	s.last264 = time.Now()
	h.ensureTranscoderLocked(s)
}

func (h *Hub) lookup(c *conn, id uint32) (*stream, *run) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.conns[c.clientID] != c {
		return nil, nil
	}
	s := h.byID[id]
	if s == nil || s.clientID != c.clientID {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.run == nil || s.run.id != id || s.run.owner != c {
		return nil, nil
	}
	return s, s.run
}

// onStreamInfo is called when the client reports the codec it pushes.
func (h *Hub) onStreamInfo(c *conn, m protocol.StreamInfoMsg) {
	s, r := h.lookup(c, m.StreamID)
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.run != r || r.owner != c {
		return
	}
	r.codec = m.Codec
	r.transcoded = m.Transcoded
	r.limited = m.Limited && m.Codec == protocol.CodecH265
	if r.limited {
		// browsers with H.265 reconnect and get the stream as it is
		for v := range s.viewers {
			if v.h265OK && v.Codec == protocol.CodecH264 {
				v.close()
			}
		}
	}
	s.lastErr = ""
	h.ensureTranscoderLocked(s)
}

func (h *Hub) onStreamError(c *conn, m protocol.StreamError) {
	s, r := h.lookup(c, m.StreamID)
	if s == nil {
		return
	}
	// ffmpeg errors quote the camera URL, password included.
	m.Error = redact.URLs(m.Error)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.conns[c.clientID] != c {
		return
	}
	s.mu.Lock()
	if s.run != r || r.owner != c {
		s.mu.Unlock()
		return
	}
	s.lastErr = m.Error
	s.fails++ // drives the watchdog's retry backoff
	s.mu.Unlock()
	log.Printf("stream cam=%d %s error: %s", s.key.cam, s.key.profile, m.Error)
	h.stopLocked(s, false)
}

// onVideo handles an access unit pushed by a client.
func (h *Hub) onVideo(c *conn, f protocol.BinFrame) {
	s, r := h.lookup(c, f.ID)
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.run != r || r.owner != c {
		s.mu.Unlock()
		return
	}
	codec, tc := r.codec, r.tc
	s.mu.Unlock()

	au := media.AU(media.SplitNALUs(f.Payload))
	if len(au) == 0 {
		return
	}
	switch codec {
	case protocol.CodecH264:
		h.deliver(s, r, protocol.CodecH264, au, f.TS)
	case protocol.CodecH265:
		au = r.inParams.Fix(au)
		h.deliver(s, r, protocol.CodecH265, au, f.TS)
		if tc != nil {
			tc.Write(au, media.IsKeyframe(protocol.CodecH265, au))
		}
	}
}

// deliver sends an access unit to every viewer that wants this codec.
func (h *Hub) deliver(s *stream, r *run, codec string, au media.AU, ts int64) {
	pc := &r.out264
	if codec == protocol.CodecH265 {
		pc = &r.out265
	}
	au = pc.Fix(au)
	f := Frame{Codec: codec, AU: au, TS: ts, Key: media.IsKeyframe(codec, au), VPS: pc.VPS, SPS: pc.SPS, PPS: pc.PPS}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.run != r {
		return
	}
	s.lastFrame = time.Now()
	if !s.gotFirst {
		s.gotFirst = true
		s.fails = 0 // the run is healthy again: reset the retry backoff
	}
	if codec == protocol.CodecH264 {
		s.last264 = s.lastFrame
	}
	for v := range s.viewers {
		switch {
		case v.Codec == codec:
			v.push(f)
		case codec == protocol.CodecH264 && r.codec == protocol.CodecH264 && v.Codec == protocol.CodecH265:
			// metadata said H.265 but the camera sends H.264: let the
			// player reconnect asking for H.264
			v.close()
		}
	}
}

// StreamDebug describes one upstream for the admin diagnostics endpoint.
type StreamDebug struct {
	CameraID     int64          `json:"camera_id"`
	ClientID     int64          `json:"client_id"`
	Profile      string         `json:"profile"`
	Requested    string         `json:"requested_codec,omitempty"`
	Running      bool           `json:"running"`
	Codec        string         `json:"codec,omitempty"`
	Transcoded   bool           `json:"client_transcoded,omitempty"`
	Limited      bool           `json:"limited,omitempty"`
	Viewers      map[string]int `json:"viewers"`
	GotFirst     bool           `json:"got_first_frame"`
	LastFrameAge float64        `json:"last_frame_age_s"`
	Last264Age   float64        `json:"last_h264_age_s,omitempty"`
	Transcoder   string         `json:"server_transcoder,omitempty"` // running | starting
	TCStarts     int            `json:"server_transcoder_starts,omitempty"`
	LastErr      string         `json:"last_error,omitempty"`
}

// StreamsDebug returns the state of every upstream.
func (h *Hub) StreamsDebug() []StreamDebug {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now()
	out := make([]StreamDebug, 0, len(h.streams))
	for _, s := range h.streams {
		s.mu.Lock()
		d := StreamDebug{CameraID: s.key.cam, ClientID: s.clientID, Profile: s.key.profile, Requested: s.key.codec,
			Viewers: map[string]int{}, GotFirst: s.gotFirst, LastErr: s.lastErr}
		for v := range s.viewers {
			d.Viewers[v.Codec]++
		}
		if r := s.run; r != nil {
			d.Running, d.Codec, d.Transcoded, d.Limited = true, r.codec, r.transcoded, r.limited
			d.LastFrameAge = now.Sub(s.lastFrame).Round(100 * time.Millisecond).Seconds()
			if r.codec == protocol.CodecH265 && d.Viewers[protocol.CodecH264] > 0 {
				d.Last264Age = now.Sub(s.last264).Round(100 * time.Millisecond).Seconds()
			}
			switch {
			case r.tc != nil:
				d.Transcoder = "running"
			case r.tcStarting:
				d.Transcoder = "starting"
			}
			d.TCStarts = r.tcStarts
		}
		s.mu.Unlock()
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CameraID != out[j].CameraID {
			return out[i].CameraID < out[j].CameraID
		}
		return out[i].Profile < out[j].Profile
	})
	return out
}
