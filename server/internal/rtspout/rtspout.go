// Package rtspout serves cameras to external services over RTSP, so that each
// one looks like an IP camera with its own login and password.
//
//	rtsp://user:pass@server:8554/cam/<id>/<main|sub>[?codec=h264]
package rtspout

import (
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"net"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/auth"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/gortsplib/v5/pkg/liberrors"
	"github.com/pion/rtp"

	"cvms/server/internal/db"
	"cvms/server/internal/hub"
	"cvms/shared/loginlimit"
	"cvms/shared/protocol"
)

// Feed is one subscription to a camera stream.
type Feed interface {
	Frames() <-chan hub.Frame
	// Release returns the memory accounting of a frame read from Frames;
	// consumers must call it after every read.
	Release(hub.Frame)
	Done() <-chan struct{}
	Close()
}

// Source provides camera streams.
type Source interface {
	IsOnline(clientID int64) bool
	Open(cam *db.Camera, profile string, h265OK bool) (Feed, error)
}

type hubSource struct{ *hub.Hub }

type hubFeed struct {
	*hub.Viewer
	h *hub.Hub
}

func (f hubFeed) Close() { f.h.Unsubscribe(f.Viewer) }

func (s hubSource) Open(cam *db.Camera, profile string, h265OK bool) (Feed, error) {
	v, err := s.Subscribe(cam, profile, h265OK)
	if err != nil {
		return nil, err
	}
	return hubFeed{v, s.Hub}, nil
}

// HubSource adapts the hub.
func HubSource(h *hub.Hub) Source { return hubSource{h} }

// AuditFunc records an audit entry.
type AuditFunc func(username, ip, action, target, details string)

// Options configure the server.
type Options struct {
	Address string
	DB      *db.DB
	Source  Source
	Audit   AuditFunc // may be nil
	Limiter *loginlimit.Limiter
}

var (
	keyframeTimeout = 15 * time.Second // first picture after DESCRIBE
	stallTimeout    = 15 * time.Second // no frames: disconnect readers
)

type mountKey struct {
	cam     int64
	profile string
	h264    bool // H.264 was requested
}

// mount is one RTSP stream shared by all readers of a camera profile.
type mount struct {
	key    mountKey
	ready  chan struct{} // closed once stream or err is set
	stop   chan struct{}
	stream *gortsplib.ServerStream
	err    error
	// holders are the connections and sessions using the mount (guarded by
	// Server.mu); the upstream is released when none are left.
	holders map[any]struct{}
	closed  bool // guarded by Server.mu
}

type reader struct {
	target, user, ip, profile string
	since                     time.Time
}

// Server is the RTSP output.
type Server struct {
	o    Options
	rtsp *gortsplib.Server

	mu      sync.Mutex
	mounts  map[mountKey]*mount
	held    map[any]map[*mount]struct{}
	readers map[*gortsplib.ServerSession]*reader
}

// New starts listening.
func New(o Options) (*Server, error) {
	s := &Server{
		o:       o,
		mounts:  map[mountKey]*mount{},
		held:    map[any]map[*mount]struct{}{},
		readers: map[*gortsplib.ServerSession]*reader{},
	}
	s.rtsp = &gortsplib.Server{
		RTSPAddress: o.Address,
		Handler:     s,
		// Digest only: the password never crosses the network.
		AuthMethods: []auth.Method{auth.MethodDigestMD5},
		// a large keyframe is several hundred packets
		WriteQueueSize: 2048,
	}
	if err := s.rtsp.Start(); err != nil {
		return nil, err
	}
	return s, nil
}

// Close stops the server and releases all streams.
func (s *Server) Close() {
	s.closeMounts(func(mountKey) bool { return true })
	s.rtsp.Close()
}

// Disconnect drops all readers of a camera (its login changed or RTSP was
// turned off).
func (s *Server) Disconnect(camID int64) {
	s.closeMounts(func(k mountKey) bool { return k.cam == camID })
}

func (s *Server) closeMounts(match func(mountKey) bool) {
	s.mu.Lock()
	for k, m := range s.mounts {
		if match(k) {
			s.closeMountLocked(m)
		}
	}
	s.mu.Unlock()
}

func (s *Server) closeMount(m *mount) {
	s.mu.Lock()
	s.closeMountLocked(m)
	s.mu.Unlock()
}

// closeMountLocked closes a mount while holding Server.mu.
func (s *Server) closeMountLocked(m *mount) {
	if m.closed {
		return
	}
	m.closed = true
	if s.mounts[m.key] == m {
		delete(s.mounts, m.key)
	}
	for h := range m.holders {
		delete(s.held[h], m)
	}
	close(m.stop)
}

// hold keeps the mount alive on behalf of a connection or session.
func (s *Server) hold(m *mount, who any) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if m.closed {
		return false
	}
	m.holders[who] = struct{}{}
	if s.held[who] == nil {
		s.held[who] = map[*mount]struct{}{}
	}
	s.held[who][m] = struct{}{}
	return true
}

func (s *Server) release(who any) {
	s.mu.Lock()
	for m := range s.held[who] {
		delete(m.holders, who)
		if len(m.holders) == 0 {
			s.closeMountLocked(m)
		}
	}
	delete(s.held, who)
	s.mu.Unlock()
}

var pathRe = regexp.MustCompile(`^/cam/([0-9]{1,18})/(main|sub)/?$`)

var errUnauthorized = liberrors.ErrServerAuth{}

// authorize checks the login of the camera named by path. Unknown and
// disabled cameras answer exactly like a wrong password.
func (s *Server) authorize(conn *gortsplib.ServerConn, req *base.Request, path, query string) (mountKey, *db.Camera, *db.CameraRTSP, *base.Response, error) {
	var key mountKey
	var cam *db.Camera
	acc := &db.CameraRTSP{Username: "-", Password: db.RandomToken(16)}
	valid := false

	if p := pathRe.FindStringSubmatch(path); p != nil {
		id, _ := strconv.ParseInt(p[1], 10, 64)
		key = mountKey{cam: id, profile: p[2], h264: query == "codec=h264"}
		if c, a := s.lookup(id); c != nil {
			cam, acc, valid = c, a, true
		}
	}
	ip := remoteIP(conn)
	limitKey := fmt.Sprintf("rtsp|%s|%d", ip, key.cam)
	if blocked, _ := s.o.Limiter.Blocked(limitKey); blocked {
		return key, nil, nil, &base.Response{StatusCode: base.StatusForbidden}, nil
	}
	ok := conn.VerifyCredentials(req, acc.Username, acc.Password)
	if !ok || !valid {
		if len(req.Header["Authorization"]) > 0 && s.o.Limiter.Fail(limitKey) {
			s.audit("", ip, "login_blocked", "rtsp "+path, "")
		}
		return key, nil, nil, &base.Response{StatusCode: base.StatusUnauthorized}, errUnauthorized
	}
	s.o.Limiter.Success(limitKey)
	return key, cam, acc, nil, nil
}

// lookup returns the camera and its login if RTSP access is open.
func (s *Server) lookup(id int64) (*db.Camera, *db.CameraRTSP) {
	acc, err := s.o.DB.CameraRTSP(id)
	if err != nil || !acc.Enabled {
		return nil, nil
	}
	cam, err := s.o.DB.CameraByID(id)
	if err != nil || !cam.Present {
		return nil, nil
	}
	c, err := s.o.DB.ClientByID(cam.ClientID)
	if err != nil || c.Status != protocol.StatusApproved {
		return nil, nil
	}
	return cam, acc
}

// open returns the mount of key, starting it if needed, and waits until it
// has a picture. who holds it afterwards.
func (s *Server) open(key mountKey, cam *db.Camera, who any) (*mount, error) {
	for {
		s.mu.Lock()
		m := s.mounts[key]
		if m == nil {
			m = &mount{key: key, ready: make(chan struct{}), stop: make(chan struct{}), holders: map[any]struct{}{}}
			s.mounts[key] = m
			go s.pump(m, cam)
		}
		s.mu.Unlock()
		if !s.hold(m, who) {
			// The mount was closed between lookup and hold; retry with a new one.
			continue
		}
		<-m.ready
		s.mu.Lock()
		closed := m.closed
		s.mu.Unlock()
		if closed {
			s.release(who)
			continue
		}
		if m.err != nil {
			s.release(who)
			return nil, m.err
		}
		return m, nil
	}
}

type encoder interface {
	Encode(au [][]byte) ([]*rtp.Packet, error)
}

var errNoVideo = errors.New("no video from camera")

// firstFrame subscribes and waits for the first keyframe.
func (s *Server) firstFrame(m *mount, cam *db.Camera) (Feed, hub.Frame, error) {
	timeout := time.NewTimer(keyframeTimeout)
	defer timeout.Stop()
	for _, h265OK := range []bool{!m.key.h264, false} {
		feed, err := s.o.Source.Open(cam, m.key.profile, h265OK)
		if err != nil {
			return nil, hub.Frame{}, err
		}
		for {
			select {
			case f := <-feed.Frames():
				feed.Release(f)
				if !f.Key || f.SPS == nil || f.PPS == nil || (f.Codec == protocol.CodecH265 && f.VPS == nil) {
					continue
				}
				return feed, f, nil
			case <-feed.Done():
				// the camera metadata said H.265 but it sends H.264:
				// the second round asks for H.264
			case <-timeout.C:
				feed.Close()
				return nil, hub.Frame{}, errNoVideo
			case <-m.stop:
				feed.Close()
				return nil, hub.Frame{}, errNoVideo
			}
			break
		}
		feed.Close()
	}
	return nil, hub.Frame{}, errNoVideo
}

func (s *Server) start(f hub.Frame) (*gortsplib.ServerStream, *description.Media, encoder, error) {
	var forma format.Format
	var enc encoder
	var err error
	if f.Codec == protocol.CodecH265 {
		h := &format.H265{PayloadTyp: 96, VPS: f.VPS, SPS: f.SPS, PPS: f.PPS}
		forma = h
		enc, err = h.CreateEncoder()
	} else {
		h := &format.H264{PayloadTyp: 96, SPS: f.SPS, PPS: f.PPS, PacketizationMode: 1}
		forma = h
		enc, err = h.CreateEncoder()
	}
	if err != nil {
		return nil, nil, nil, err
	}
	media := &description.Media{Type: description.MediaTypeVideo, Formats: []format.Format{forma}}
	st := &gortsplib.ServerStream{Server: s.rtsp, Desc: &description.Session{Medias: []*description.Media{media}}}
	if err := st.Initialize(); err != nil {
		return nil, nil, nil, err
	}
	return st, media, enc, nil
}

// pump feeds one mount from the hub until it is closed or the video stops.
func (s *Server) pump(m *mount, cam *db.Camera) {
	feed, f, err := s.firstFrame(m, cam)
	var media *description.Media
	var enc encoder
	if err == nil {
		defer feed.Close()
		m.stream, media, enc, err = s.start(f)
	}
	if err != nil {
		m.err = err
		close(m.ready)
		s.closeMount(m)
		return
	}
	defer m.stream.Close()
	defer s.closeMount(m)
	close(m.ready)

	codec := f.Codec
	ts := rand.Uint32()
	last := f.TS
	stall := time.NewTimer(stallTimeout)
	defer stall.Stop()
	for {
		if d := f.TS - last; d > 0 && d < 1_000_000 {
			ts += uint32(d * 9 / 100) // µs -> 90 kHz
		} else if d != 0 {
			ts += 3600
		}
		last = f.TS
		pkts, err := enc.Encode(f.AU)
		if err != nil {
			log.Printf("rtsp cam=%d %s: %v", m.key.cam, m.key.profile, err)
		}
		for _, p := range pkts {
			p.Timestamp = ts
			if err := m.stream.WritePacketRTP(media, p); err != nil {
				return
			}
		}
		stall.Reset(stallTimeout)
		select {
		case f = <-feed.Frames():
			feed.Release(f)
			if f.Codec != codec {
				return // readers reconnect and get a new description
			}
		case <-feed.Done():
			return
		case <-m.stop:
			return
		case <-stall.C:
			return
		}
	}
}

// ---------------------------------------------------------------- handlers

// OnDescribe implements gortsplib.ServerHandlerOnDescribe.
func (s *Server) OnDescribe(ctx *gortsplib.ServerHandlerOnDescribeCtx) (*base.Response, *gortsplib.ServerStream, error) {
	key, cam, _, res, err := s.authorize(ctx.Conn, ctx.Request, ctx.Path, ctx.Query)
	if res != nil {
		return res, nil, err
	}
	m := s.available(key, cam, ctx.Conn)
	if m == nil {
		return &base.Response{StatusCode: base.StatusServiceUnavailable}, nil, nil
	}
	return &base.Response{StatusCode: base.StatusOK}, m.stream, nil
}

func (s *Server) available(key mountKey, cam *db.Camera, who any) *mount {
	if !s.o.Source.IsOnline(cam.ClientID) {
		return nil
	}
	m, err := s.open(key, cam, who)
	if err != nil {
		log.Printf("rtsp cam=%d %s: %v", key.cam, key.profile, err)
		return nil
	}
	return m
}

// OnSetup implements gortsplib.ServerHandlerOnSetup.
func (s *Server) OnSetup(ctx *gortsplib.ServerHandlerOnSetupCtx) (*base.Response, *gortsplib.ServerStream, error) {
	key, cam, acc, res, err := s.authorize(ctx.Conn, ctx.Request, ctx.Path, ctx.Query)
	if res != nil {
		return res, nil, err
	}
	if ctx.Transport.Protocol != gortsplib.ProtocolTCP {
		return &base.Response{StatusCode: base.StatusUnsupportedTransport}, nil, nil
	}
	m := s.available(key, cam, ctx.Session)
	if m == nil {
		return &base.Response{StatusCode: base.StatusServiceUnavailable}, nil, nil
	}
	s.mu.Lock()
	s.readers[ctx.Session] = &reader{target: cam.Name, user: "rtsp:" + acc.Username, ip: remoteIP(ctx.Conn), profile: key.profile}
	s.mu.Unlock()
	return &base.Response{StatusCode: base.StatusOK}, m.stream, nil
}

// OnPlay implements gortsplib.ServerHandlerOnPlay.
func (s *Server) OnPlay(ctx *gortsplib.ServerHandlerOnPlayCtx) (*base.Response, error) {
	s.mu.Lock()
	r := s.readers[ctx.Session]
	first := r != nil && r.since.IsZero()
	if first {
		r.since = time.Now()
	}
	s.mu.Unlock()
	if first {
		s.audit(r.user, r.ip, "view_start", r.target, r.profile)
	}
	return &base.Response{StatusCode: base.StatusOK}, nil
}

// OnSessionClose implements gortsplib.ServerHandlerOnSessionClose.
func (s *Server) OnSessionClose(ctx *gortsplib.ServerHandlerOnSessionCloseCtx) {
	s.mu.Lock()
	r := s.readers[ctx.Session]
	delete(s.readers, ctx.Session)
	s.mu.Unlock()
	if r != nil && !r.since.IsZero() {
		s.audit(r.user, r.ip, "view_stop", r.target, r.profile+" "+time.Since(r.since).Round(time.Second).String())
	}
	s.release(ctx.Session)
}

// OnConnClose implements gortsplib.ServerHandlerOnConnClose.
func (s *Server) OnConnClose(ctx *gortsplib.ServerHandlerOnConnCloseCtx) { s.release(ctx.Conn) }

func (s *Server) audit(user, ip, action, target, details string) {
	if s.o.Audit != nil {
		s.o.Audit(user, ip, action, target, details)
	}
}

func remoteIP(c *gortsplib.ServerConn) string {
	addr := c.NetConn().RemoteAddr().String()
	if host, _, err := net.SplitHostPort(addr); err == nil {
		return host
	}
	return addr
}
