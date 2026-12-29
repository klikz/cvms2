// Package cameras manages camera status checks, codec probing and
// JPEG snapshots (via ffmpeg/ffprobe).
package cameras

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/url"
	"os/exec"
	"strings"
	"sync"
	"time"

	"cvms/client/internal/config"
	"cvms/client/internal/streamurl"
	"cvms/shared/ffmpegx"
	"cvms/shared/protocol"
	"cvms/shared/redact"
)

// Manager owns runtime camera state.
type Manager struct {
	store  *config.Store
	ffmpeg string
	probe  string

	mu          sync.Mutex
	online      map[string]bool
	checked     map[string]time.Time
	fails       map[string]int       // consecutive failed reachability checks
	alive       map[string]time.Time // last proof of life from a running stream
	snaps       map[string]snap
	snapFails   map[string]snap     // recent failures, served for snapErrTTL
	keys        map[string]keyframe // last keyframe of running streams
	streamRefs  map[string]map[uint32]struct{}
	inflight    map[string]*call
	generations map[string]uint64
	onChange    func(id string, online bool)
	kick        chan struct{}
	sem         chan struct{}

	availMu sync.Mutex // guards the ffmpeg availability cache
	availOK bool
	availAt time.Time
}

type snap struct {
	data []byte
	at   time.Time
	err  error
}

// keyframe is the latest key access unit (Annex-B, with parameter sets) of a
// running stream; snapshots are decoded from it without opening another
// RTSP session on the camera.
type keyframe struct {
	codec    string
	data     []byte
	at       time.Time
	streamID uint32
}

// keyframeMaxAge is how old a stream keyframe may be to serve a snapshot.
const keyframeMaxAge = 10 * time.Second

// snapErrTTL is how long a failed snapshot attempt is remembered. Without it
// every grid poll of an unreachable camera starts a new ffmpeg run (which can
// take seconds itself) and the snapshot slots stay busy with dead devices,
// delaying snapshots of working ones.
const snapErrTTL = 10 * time.Second

type call struct {
	done   chan struct{}
	data   []byte
	err    error
	refs   int
	cancel context.CancelFunc
}

const snapshotOperationTimeout = 20 * time.Second

func (m *Manager) releaseSnapshotCall(c *call) {
	var cancel context.CancelFunc
	m.mu.Lock()
	if c.refs > 0 {
		c.refs--
	}
	if c.refs == 0 {
		cancel = c.cancel
	}
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// New creates a manager.
func New(store *config.Store) *Manager {
	ff := ffmpegx.Resolve(store.Get().FFmpegPath)
	return &Manager{
		store:       store,
		ffmpeg:      ff,
		probe:       ffmpegx.Probe(ff),
		online:      map[string]bool{},
		checked:     map[string]time.Time{},
		fails:       map[string]int{},
		alive:       map[string]time.Time{},
		snaps:       map[string]snap{},
		snapFails:   map[string]snap{},
		keys:        map[string]keyframe{},
		streamRefs:  map[string]map[uint32]struct{}{},
		inflight:    map[string]*call{},
		generations: map[string]uint64{},
		kick:        make(chan struct{}, 1),
		sem:         make(chan struct{}, store.Get().SnapshotConcurrency),
	}
}

// FFmpeg returns the ffmpeg path.
func (m *Manager) FFmpeg() string { return m.ffmpeg }

// ffmpegCheckTTL bounds how often the ffmpeg availability is re-checked: the
// status endpoint asks on every UI poll, and spawning "ffmpeg -version" each
// time would keep a process running around for nothing.
const ffmpegCheckTTL = time.Minute

// FFmpegAvailable reports whether the ffmpeg binary can be executed. The
// result is cached for ffmpegCheckTTL.
func (m *Manager) FFmpegAvailable() bool {
	m.availMu.Lock()
	defer m.availMu.Unlock()
	if !m.availAt.IsZero() && time.Since(m.availAt) < ffmpegCheckTTL {
		return m.availOK
	}
	m.availOK = ffmpegx.Available(m.ffmpeg)
	m.availAt = time.Now()
	return m.availOK
}

// OnStatusChange registers a callback for camera online changes.
func (m *Manager) OnStatusChange(f func(id string, online bool)) { m.onChange = f }

// Online reports the last known status of a camera.
func (m *Manager) Online(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.online[id]
}

// Kick triggers an immediate status check.
func (m *Manager) Kick() {
	select {
	case m.kick <- struct{}{}:
	default:
	}
}

// Run checks camera reachability periodically.
func (m *Manager) Run(ctx context.Context) {
	if !m.FFmpegAvailable() {
		log.Printf("WARNING: ffmpeg not found (%s). Install ffmpeg or set ffmpeg_path in config.yaml", m.ffmpeg)
	} else {
		go func() { log.Printf("video pipeline: %s", m.Pipeline().Name) }()
	}
	for {
		m.checkAll(ctx)
		interval := time.Duration(m.store.Get().StatusInterval) * time.Second
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		case <-m.kick:
		}
	}
}

// offlineAfter is how many consecutive failed checks mark a camera offline.
// A single failed dial is common (busy camera, NVR refusing parallel
// connections, packet loss) and must not flap the camera in the UI.
const offlineAfter = 3

func (m *Manager) checkAll(ctx context.Context) {
	cams := m.store.Get().Cameras
	interval := time.Duration(m.store.Get().StatusInterval) * time.Second

	// Cameras behind one NVR share host:port: dial each address once and
	// apply the result to all of them, instead of hitting the NVR with many
	// parallel connections that it may refuse.
	var list []string
	seen := map[string]bool{}
	for _, c := range cams {
		if c.Enabled {
			if a := rtspAddr(c); a != "" && !seen[a] {
				seen[a] = true
				list = append(list, a)
			}
		}
	}
	addrs := map[string]error{} // written by the dials, read after Wait
	var (
		wg  sync.WaitGroup
		rmu sync.Mutex
		sem = make(chan struct{}, 16)
	)
	for _, a := range list {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			err := reachable(ctx, a)
			rmu.Lock()
			addrs[a] = err
			rmu.Unlock()
		}()
	}
	wg.Wait()
	if ctx.Err() != nil {
		return
	}

	for _, c := range cams {
		switch a := rtspAddr(c); {
		case !c.Enabled:
			m.applyCheck(c, false, errors.New("disabled"), true, interval)
		case a == "":
			// not final: if ffmpeg still plays the URL the camera stays online
			m.applyCheck(c, false, errors.New("invalid stream url"), false, interval)
		default:
			err := addrs[a]
			m.applyCheck(c, err == nil, err, false, interval)
		}
	}
	// forget removed cameras and retire their generation tombstones when safe
	m.mu.Lock()
	if m.generations == nil {
		m.generations = map[string]uint64{}
	}
	ids := map[string]bool{}
	for _, c := range cams {
		ids[c.ID] = true
		if _, ok := m.generations[c.ID]; !ok {
			m.generations[c.ID] = 0
		}
	}
	for id := range m.generations {
		if !ids[id] {
			m.forgetLocked(id)
			if !m.hasInflightLocked(id) {
				delete(m.generations, id)
			}
		}
	}
	m.mu.Unlock()
}

// applyCheck records one reachability result. A camera goes online on the
// first success but offline only after offlineAfter consecutive failures
// (or at once when final, e.g. disabled). A camera whose stream delivered
// frames recently is kept online.
func (m *Manager) applyCheck(c config.Camera, ok bool, err error, final bool, interval time.Duration) {
	if ok {
		m.setOnline(c.ID, true)
		return
	}
	m.mu.Lock()
	prev, known := m.online[c.ID]
	if !final && time.Since(m.alive[c.ID]) < 2*interval {
		// the stream is pushing frames: the dial failure is not real
		m.fails[c.ID] = 0
		m.checked[c.ID] = time.Now()
		m.mu.Unlock()
		return
	}
	m.fails[c.ID]++
	n := m.fails[c.ID]
	m.mu.Unlock()
	if !final && known && prev && n < offlineAfter {
		return
	}
	if known && prev && err != nil {
		log.Printf("camera %s offline: %v", c.Name, err)
	}
	m.setOnline(c.ID, false)
}

func (m *Manager) setOnline(id string, ok bool) {
	m.mu.Lock()
	prev, known := m.online[id]
	m.online[id] = ok
	m.checked[id] = time.Now()
	if ok {
		m.fails[id] = 0
	}
	m.mu.Unlock()
	if (!known || prev != ok) && m.onChange != nil {
		m.onChange(id, ok)
	}
}

func (m *Manager) setOnlineGeneration(id string, generation uint64, ok bool) {
	m.mu.Lock()
	if m.generations[id] != generation {
		m.mu.Unlock()
		return
	}
	prev, known := m.online[id]
	m.online[id] = ok
	m.checked[id] = time.Now()
	if ok {
		m.fails[id] = 0
	}
	m.mu.Unlock()
	if (!known || prev != ok) && m.onChange != nil {
		m.onChange(id, ok)
	}
}

// MarkAlive records that the camera is delivering video right now.
func (m *Manager) MarkAlive(id string) {
	m.mu.Lock()
	m.alive[id] = time.Now()
	m.mu.Unlock()
	m.setOnline(id, true)
}

// rtspAddr returns host:port of the main stream, or "".
func rtspAddr(c config.Camera) string {
	raw, _ := streamurl.Normalize(c.Main.URL)
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	port := u.Port()
	if port == "" {
		port = "554"
	}
	return net.JoinHostPort(u.Hostname(), port)
}

// reachable dials the RTSP port, retrying once after a short pause.
func reachable(ctx context.Context, addr string) error {
	d := net.Dialer{Timeout: 5 * time.Second}
	var err error
	for i := 0; i < 2; i++ {
		if i > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Second):
			}
		}
		var conn net.Conn
		if conn, err = d.DialContext(ctx, "tcp", addr); err == nil {
			conn.Close()
			return nil
		}
	}
	return err
}

// Info converts the config into protocol camera info for the server.
func (m *Manager) Info() []protocol.CameraInfo {
	cfg := m.store.Get()
	cams := cfg.Cameras
	out := make([]protocol.CameraInfo, 0, len(cams))
	for _, c := range cams {
		if !c.Enabled {
			continue
		}
		sub := protocol.StreamInfo{Available: c.Sub.URL != "", Codec: pushedCodec(cfg, c, protocol.ProfileSub, c.Sub.Codec), Width: c.Sub.Width, Height: c.Sub.Height}
		if c.VirtualSub(cfg.SubFromMain) {
			sub = protocol.StreamInfo{Available: true, Codec: protocol.CodecH264, Width: config.VirtualSubWidth, Height: config.VirtualSubHeight, Virtual: true}
		}
		out = append(out, protocol.CameraInfo{
			ID:     c.ID,
			Name:   c.Name,
			Host:   c.Host,
			Model:  strings.TrimSpace(c.Manufacturer + " " + c.Model),
			Online: m.Online(c.ID),
			Main:   protocol.StreamInfo{Available: c.Main.URL != "", Codec: pushedCodec(cfg, c, protocol.ProfileMain, c.Main.Codec), Width: c.Main.Width, Height: c.Main.Height},
			Sub:    sub,
		})
	}
	return out
}

// pushedCodec is the codec the server is told about: a stream that is forced
// to H.264 must be announced as H.264, so viewers ask for that.
func pushedCodec(cfg config.Config, c config.Camera, profile, codec string) string {
	if codec == protocol.CodecH265 && cfg.ForceH264(c, profile) {
		return protocol.CodecH264
	}
	return codec
}

// ---------------------------------------------------------------- probing

// ProbeResult is the codec/resolution of a stream.
type ProbeResult struct {
	Codec  string `json:"codec"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

// Probe detects codec and resolution of an RTSP URL with ffprobe.
func (m *Manager) Probe(ctx context.Context, rtspURL string) (ProbeResult, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, m.probe, "-v", "error", "-rtsp_transport", "tcp", "-timeout", "8000000",
		"-select_streams", "v:0", "-show_entries", "stream=codec_name,width,height", "-of", "json", rtspURL)
	hideWindow(cmd)
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		return ProbeResult{}, ffError(err, stderr.String())
	}
	var res struct {
		Streams []struct {
			CodecName string `json:"codec_name"`
			Width     int    `json:"width"`
			Height    int    `json:"height"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(out.Bytes(), &res); err != nil || len(res.Streams) == 0 {
		return ProbeResult{}, errors.New("no video stream found")
	}
	s := res.Streams[0]
	codec := s.CodecName
	switch codec {
	case "hevc":
		codec = protocol.CodecH265
	case "h264":
		codec = protocol.CodecH264
	}
	return ProbeResult{Codec: codec, Width: s.Width, Height: s.Height}, nil
}

func ffError(err error, stderr string) error {
	if errors.Is(err, exec.ErrNotFound) || strings.Contains(err.Error(), "executable file not found") {
		return errors.New("ffmpeg/ffprobe not found")
	}
	s := redact.URLs(strings.TrimSpace(stderr))
	low := strings.ToLower(s)
	switch {
	case strings.Contains(low, "401") || strings.Contains(low, "unauthorized"):
		return errors.New("authentication failed (401)")
	case strings.Contains(low, "404") || strings.Contains(low, "not found"):
		return errors.New("stream not found (404)")
	case strings.Contains(low, "timed out") || strings.Contains(low, "timeout") || strings.Contains(low, "connection refused"):
		return errors.New("camera not reachable")
	}
	if i := strings.LastIndex(s, "\n"); i >= 0 {
		s = s[i+1:]
	}
	if len(s) > 200 {
		s = s[:200]
	}
	if s == "" {
		return err
	}
	return errors.New(s)
}

// ---------------------------------------------------------------- snapshots

// Snapshot returns a JPEG of the camera. maxAge allows serving a cached
// image; concurrent requests for the same stream share one ffmpeg run. A
// recent failure is served from a short-lived error cache instead of starting
// another ffmpeg run.
func (m *Manager) Snapshot(ctx context.Context, id, profile string, maxAge time.Duration) ([]byte, error) {
	cam, ok := m.store.Camera(id)
	if !ok {
		return nil, errors.New("camera not found")
	}
	if profile != protocol.ProfileMain {
		profile = protocol.ProfileSub
	}
	key := id + "/" + profile
	m.mu.Lock()
	generation := m.generations[id]
	if s, ok := m.snaps[key]; ok && time.Since(s.at) < maxAge && s.err == nil {
		m.mu.Unlock()
		return s.data, nil
	}
	if c := m.inflight[key]; c != nil {
		c.refs++
		m.mu.Unlock()
		var once sync.Once
		release := func() { once.Do(func() { m.releaseSnapshotCall(c) }) }
		stop := context.AfterFunc(ctx, release)
		defer stop()
		defer release()
		select {
		case <-c.done:
			return c.data, c.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if f, ok := m.snapFails[key]; ok && time.Since(f.at) < snapErrTTL {
		m.mu.Unlock()
		return nil, f.err
	}
	// The shared operation has its own bounded lifetime. Individual callers
	// release their reference without cancelling the operation for others.
	opCtx, opCancel := context.WithTimeout(context.WithoutCancel(ctx), snapshotOperationTimeout)
	c := &call{done: make(chan struct{}), refs: 1, cancel: opCancel}
	m.inflight[key] = c
	m.mu.Unlock()
	var once sync.Once
	release := func() { once.Do(func() { m.releaseSnapshotCall(c) }) }
	stop := context.AfterFunc(ctx, release)
	defer stop()
	defer release()
	defer opCancel()

	u, st := cam.StreamURL(profile)
	maxW := 0 // sub: as is
	switch {
	case profile == protocol.ProfileMain:
		maxW = 1920
	case cam.VirtualSub(m.store.Get().SubFromMain):
		maxW = config.VirtualSubWidth // sub made from main: keep it small
	}
	c.err = errors.New("no snapshot source")
	// 1. a stream of this camera is running: decode its last keyframe, no
	// extra connection to the camera (many allow only a few RTSP sessions)
	if kf, ok := m.freshKeyframe(key); ok {
		c.data, c.err = m.decodeKeyframe(opCtx, kf, maxW)
	}
	// 2. the camera's HTTP snapshot URL
	if c.err != nil && st.SnapshotURL != "" {
		hctx, cancel := context.WithTimeout(opCtx, 6*time.Second)
		c.data, c.err = httpSnapshot(hctx, st.SnapshotURL, cam.Username, cam.Password)
		cancel()
	}
	// 3. grab one frame over RTSP
	if c.err != nil {
		c.data, c.err = m.grab(opCtx, u, maxW, st.Codec)
	}

	_, exists := m.store.Camera(id)
	m.mu.Lock()
	delete(m.inflight, key)
	current := exists && m.generations[id] == generation
	if current {
		if c.err == nil {
			m.snaps[key] = snap{data: c.data, at: time.Now()}
			delete(m.snapFails, key)
		} else {
			m.snapFails[key] = snap{at: time.Now(), err: c.err}
		}
	}
	if !exists && !m.hasInflightLocked(id) {
		delete(m.generations, id)
	}
	m.mu.Unlock()
	opCancel()
	close(c.done)
	if c.err == nil && current {
		m.setOnlineGeneration(id, generation, true)
	}
	return c.data, c.err
}

// SetKeyframe records the latest keyframe of a running stream (Annex-B, with
// parameter sets). It is copied at most every 2 seconds.
func (m *Manager) SetKeyframe(id, profile, codec string, data []byte) {
	m.setKeyframe(id, profile, 0, codec, data)
}

// SetKeyframeForStream records a keyframe with its stream ownership.
func (m *Manager) SetKeyframeForStream(id, profile string, streamID uint32, codec string, data []byte) {
	m.setKeyframe(id, profile, streamID, codec, data)
}

func (m *Manager) setKeyframe(id, profile string, streamID uint32, codec string, data []byte) {
	key := id + "/" + profile
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.keys == nil {
		m.keys = map[string]keyframe{}
	}
	if k, ok := m.keys[key]; ok && time.Since(k.at) < 2*time.Second {
		return
	}
	m.keys[key] = keyframe{codec: codec, data: append([]byte(nil), data...), at: time.Now(), streamID: streamID}
}

// RegisterStream tracks an active upstream for a camera/profile pair.
func (m *Manager) RegisterStream(id, profile string, streamID uint32) {
	key := id + "/" + profile
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.streamRefs == nil {
		m.streamRefs = map[string]map[uint32]struct{}{}
	}
	refs := m.streamRefs[key]
	if refs == nil {
		refs = map[uint32]struct{}{}
		m.streamRefs[key] = refs
	}
	refs[streamID] = struct{}{}
}

// UnregisterStream clears a keyframe only after the last owning stream ends.
func (m *Manager) UnregisterStream(id, profile string, streamID uint32) {
	key := id + "/" + profile
	m.mu.Lock()
	defer m.mu.Unlock()
	refs := m.streamRefs[key]
	if len(refs) > 0 {
		delete(refs, streamID)
		if len(refs) > 0 {
			return
		}
		delete(m.streamRefs, key)
	}
	if k, ok := m.keys[key]; ok && k.streamID != 0 && k.streamID != streamID {
		return
	}
	delete(m.keys, key)
}

// ClearKeyframe forgets the keyframe when the stream stops.
func (m *Manager) ClearKeyframe(id, profile string) {
	m.mu.Lock()
	delete(m.keys, id+"/"+profile)
	m.mu.Unlock()
}

func (m *Manager) freshKeyframe(key string) (keyframe, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k, ok := m.keys[key]
	if !ok || time.Since(k.at) > keyframeMaxAge {
		return keyframe{}, false
	}
	return k, true
}

func (m *Manager) acquireSem(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case m.sem <- struct{}{}:
		// Cancellation and a ready send can be selectable together. Do not
		// start a process after the caller has already been cancelled.
		if err := ctx.Err(); err != nil {
			<-m.sem
			return err
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// decodeKeyframe turns one keyframe into a JPEG with a local ffmpeg.
func (m *Manager) decodeKeyframe(ctx context.Context, k keyframe, maxW int) ([]byte, error) {
	format := "h264"
	if k.codec == protocol.CodecH265 {
		format = "hevc"
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := m.acquireSem(ctx); err != nil {
		return nil, err
	}
	defer func() { <-m.sem }()
	args := []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-f", format, "-i", "pipe:0", "-frames:v", "1", "-an"}
	if maxW > 0 {
		args = append(args, "-vf", fmt.Sprintf("scale='min(%d,iw)':-2", maxW))
	}
	args = append(args, "-q:v", "4", "-f", "image2", "-c:v", "mjpeg", "pipe:1")
	cmd := exec.CommandContext(ctx, m.ffmpeg, args...)
	hideWindow(cmd)
	var out, stderr bytes.Buffer
	cmd.Stdin = bytes.NewReader(k.data)
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		return nil, ffError(err, stderr.String())
	}
	if out.Len() < 100 {
		return nil, errors.New("empty snapshot")
	}
	return out.Bytes(), nil
}

// Pipeline returns the GPU/CPU pipeline used for decoding and transcoding.
func (m *Manager) Pipeline() ffmpegx.Pipeline {
	c := m.store.Get()
	return ffmpegx.PickPipeline(m.ffmpeg, c.HWAccel, c.H264Encoder, c.GPUDevice)
}

// grab runs ffmpeg to capture one frame as JPEG, scaled down to maxW
// (0 = source size). At most snapshot_concurrency grabs run at once. Large
// (main) H.265 frames are decoded on the GPU when one is available. The
// outer timeout stays close to ffmpeg's own 8 s socket timeout so an
// unreachable camera releases its snapshot slot quickly.
func (m *Manager) grab(ctx context.Context, rtspURL string, maxW int, codec string) ([]byte, error) {
	if rtspURL == "" {
		return nil, errors.New("no stream url")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := m.acquireSem(ctx); err != nil {
		return nil, err
	}
	defer func() { <-m.sem }()
	args := []string{"-hide_banner", "-loglevel", "error", "-nostdin"}
	if maxW > 0 && codec == protocol.CodecH265 {
		args = append(args, m.Pipeline().DecodeInputArgs()...)
	}
	args = append(args, "-rtsp_transport", "tcp", "-timeout", "8000000", "-i", rtspURL, "-frames:v", "1", "-an")
	if maxW > 0 {
		args = append(args, "-vf", fmt.Sprintf("scale='min(%d,iw)':-2", maxW))
	}
	args = append(args, "-q:v", "4", "-f", "image2", "-c:v", "mjpeg", "pipe:1")
	cmd := exec.CommandContext(ctx, m.ffmpeg, args...)
	hideWindow(cmd)
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		return nil, ffError(err, stderr.String())
	}
	if out.Len() < 100 {
		return nil, fmt.Errorf("empty snapshot")
	}
	return out.Bytes(), nil
}

func (m *Manager) hasInflightLocked(id string) bool {
	prefix := id + "/"
	for key := range m.inflight {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}

// forgetLocked invalidates old operations and drops all per-camera state.
// The generation tombstone is removed later when no old operation can finish.
func (m *Manager) forgetLocked(id string) {
	if m.generations == nil {
		m.generations = map[string]uint64{}
	}
	m.generations[id]++
	delete(m.online, id)
	delete(m.checked, id)
	delete(m.fails, id)
	delete(m.alive, id)
	for k := range m.snaps {
		if strings.HasPrefix(k, id+"/") {
			delete(m.snaps, k)
		}
	}
	for k := range m.snapFails {
		if strings.HasPrefix(k, id+"/") {
			delete(m.snapFails, k)
		}
	}
	for k := range m.keys {
		if strings.HasPrefix(k, id+"/") {
			delete(m.keys, k)
		}
	}
	for k := range m.streamRefs {
		if strings.HasPrefix(k, id+"/") {
			delete(m.streamRefs, k)
		}
	}
}

// Forget drops cached snapshots of a camera.
func (m *Manager) Forget(id string) {
	_, exists := m.store.Camera(id)
	m.mu.Lock()
	m.forgetLocked(id)
	if !exists && !m.hasInflightLocked(id) {
		delete(m.generations, id)
	}
	m.mu.Unlock()
}
