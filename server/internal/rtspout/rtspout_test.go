package rtspout

import (
	"fmt"
	"net"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/pion/rtp"

	"cvms/server/internal/db"
	"cvms/server/internal/hub"
	"cvms/shared/loginlimit"
	"cvms/shared/media"
	"cvms/shared/protocol"
)

type fakeFeed struct {
	frames chan hub.Frame
	done   chan struct{}
	once   sync.Once
}

func (f *fakeFeed) Frames() <-chan hub.Frame { return f.frames }
func (f *fakeFeed) Release(hub.Frame)        {} // the fake has no queue accounting
func (f *fakeFeed) Done() <-chan struct{}    { return f.done }
func (f *fakeFeed) Close()                   { f.once.Do(func() { close(f.done) }) }

// fakeSource sends a keyframe every 20 ms.
type fakeSource struct {
	codec string
	mu    sync.Mutex
	feeds []*fakeFeed
}

var (
	sps264 = []byte{0x67, 0x42, 0xc0, 0x28, 0xd9, 0x00, 0x78, 0x02, 0x27, 0xe5, 0x84, 0x00, 0x00, 0x03, 0x00, 0x04, 0x00, 0x00, 0x03, 0x00, 0xf0, 0x3c, 0x60, 0xc9, 0x20}
	pps264 = []byte{0x68, 0xcb, 0x8c, 0xb2}
	vps265 = []byte{0x40, 0x01, 0x0c, 0x01, 0xff, 0xff, 0x01, 0x60, 0x00, 0x00, 0x03, 0x00, 0x90, 0x00, 0x00, 0x03, 0x00, 0x00, 0x03, 0x00, 0x78, 0x99, 0x98, 0x09}
	sps265 = []byte{0x42, 0x01, 0x01, 0x01, 0x60, 0x00, 0x00, 0x03, 0x00, 0x90, 0x00, 0x00, 0x03, 0x00, 0x00, 0x03, 0x00, 0x78, 0xa0, 0x03, 0xc0, 0x80, 0x10, 0xe5, 0x96, 0x66, 0x69, 0x24, 0xca, 0xe0, 0x10, 0x00, 0x00, 0x03, 0x00, 0x10, 0x00, 0x00, 0x03, 0x01, 0xe0, 0x80}
	pps265 = []byte{0x44, 0x01, 0xc1, 0x72, 0xb4, 0x62, 0x40}
)

func (s *fakeSource) IsOnline(int64) bool { return true }

func (s *fakeSource) Open(*db.Camera, string, bool) (Feed, error) {
	f := &fakeFeed{frames: make(chan hub.Frame, 10), done: make(chan struct{})}
	s.mu.Lock()
	s.feeds = append(s.feeds, f)
	s.mu.Unlock()
	fr := hub.Frame{Codec: s.codec, Key: true, SPS: sps264, PPS: pps264, AU: media.AU{sps264, pps264, {0x65, 0x88, 1, 2, 3}}}
	if s.codec == "h265" {
		fr = hub.Frame{Codec: s.codec, Key: true, VPS: vps265, SPS: sps265, PPS: pps265, AU: media.AU{vps265, sps265, pps265, {0x26, 0x01, 0x80, 5}}}
	}
	go func() {
		for {
			fr.TS += 20000
			select {
			case f.frames <- fr:
			case <-f.done:
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	return f, nil
}

func (s *fakeSource) allClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, f := range s.feeds {
		select {
		case <-f.done:
		default:
			return false
		}
	}
	return true
}

type env struct {
	srv  *Server
	src  *fakeSource
	db   *db.DB
	addr string
	cams []int64
}

func setup(t *testing.T, codec string) *env {
	t.Helper()
	d, err := db.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	c := &db.Client{UID: "u", Name: "c"}
	if err := d.CreateClient(c); err != nil {
		t.Fatal(err)
	}
	if err := d.SetClientStatus(c.ID, protocol.StatusApproved, "tok"); err != nil {
		t.Fatal(err)
	}
	info := protocol.StreamInfo{Available: true, Codec: codec}
	ids, err := d.SyncCameras(c.ID, []protocol.CameraInfo{{ID: "a", Name: "A", Main: info}, {ID: "b", Name: "B", Main: info}})
	if err != nil {
		t.Fatal(err)
	}
	e := &env{db: d, src: &fakeSource{codec: codec}, cams: []int64{ids["a"], ids["b"]}}
	for i, id := range e.cams {
		if err := d.SaveCameraRTSP(&db.CameraRTSP{CameraID: id, Enabled: true, Username: fmt.Sprintf("user%d", i), Password: fmt.Sprintf("secret%d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	e.addr = l.Addr().String()
	l.Close()
	e.srv, err = New(Options{Address: e.addr, DB: d, Source: e.src, Limiter: loginlimit.New(100, time.Minute, time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.srv.Close)
	return e
}

func (e *env) url(login string, cam int) string {
	return fmt.Sprintf("rtsp://%s@%s/cam/%d/main", login, e.addr, e.cams[cam])
}

func describe(t *testing.T, raw string) (*gortsplib.Client, *description.Session, error) {
	t.Helper()
	u, err := base.ParseURL(raw)
	if err != nil {
		t.Fatal(err)
	}
	tcp := gortsplib.ProtocolTCP
	c := &gortsplib.Client{Scheme: u.Scheme, Host: u.Host, Protocol: &tcp}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	desc, _, err := c.Describe(u)
	return c, desc, err
}

// play reads the camera and returns once a packet arrived.
func play(t *testing.T, raw string, codec string) *gortsplib.Client {
	t.Helper()
	c, desc, err := describe(t, raw)
	if err != nil {
		t.Fatalf("describe: %v", err)
	}
	var h264 *format.H264
	var h265 *format.H265
	if codec == "h264" && desc.FindFormat(&h264) == nil || codec == "h265" && desc.FindFormat(&h265) == nil {
		t.Fatalf("no %s in description", codec)
	}
	if err := c.SetupAll(desc.BaseURL, desc.Medias); err != nil {
		t.Fatalf("setup: %v", err)
	}
	got := make(chan struct{}, 1)
	c.OnPacketRTPAny(func(*description.Media, format.Format, *rtp.Packet) {
		select {
		case got <- struct{}{}:
		default:
		}
	})
	if _, err := c.Play(nil); err != nil {
		t.Fatalf("play: %v", err)
	}
	select {
	case <-got:
	case <-time.After(3 * time.Second):
		t.Fatal("no video")
	}
	return c
}

func waitClosed(t *testing.T, c *gortsplib.Client) {
	t.Helper()
	ch := make(chan struct{})
	go func() { _ = c.Wait(); close(ch) }()
	select {
	case <-ch:
	case <-time.After(3 * time.Second):
		t.Fatal("reader still connected")
	}
}

func TestPlay(t *testing.T) {
	for _, codec := range []string{"h264", "h265"} {
		t.Run(codec, func(t *testing.T) {
			e := setup(t, codec)
			a := play(t, e.url("user0:secret0", 0), codec)
			b := play(t, e.url("user0:secret0", 0), codec)
			if n := len(e.src.feeds); n != 1 {
				t.Fatalf("readers must share one subscription, got %d", n)
			}
			a.Close()
			b.Close()
			for i := 0; !e.src.allClosed(); i++ {
				if i > 100 {
					t.Fatal("subscription kept without readers")
				}
				time.Sleep(20 * time.Millisecond)
			}
		})
	}
}

func TestRejected(t *testing.T) {
	e := setup(t, "h264")
	if err := e.db.SaveCameraRTSP(&db.CameraRTSP{CameraID: e.cams[1], Username: "user1", Password: "secret1"}); err != nil {
		t.Fatal(err)
	}
	for name, raw := range map[string]string{
		"no login":       fmt.Sprintf("rtsp://%s/cam/%d/main", e.addr, e.cams[0]),
		"wrong password": e.url("user0:nope", 0),
		"other camera":   e.url("user1:secret1", 0),
		"disabled":       e.url("user1:secret1", 1),
		"unknown":        fmt.Sprintf("rtsp://user0:secret0@%s/cam/999/main", e.addr),
	} {
		if _, _, err := describe(t, raw); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if len(e.src.feeds) != 0 {
		t.Fatal("rejected request started a stream")
	}
}

func TestDisconnect(t *testing.T) {
	e := setup(t, "h264")
	c := play(t, e.url("user0:secret0", 0), "h264")
	other := play(t, e.url("user1:secret1", 1), "h264")
	e.srv.Disconnect(e.cams[0])
	waitClosed(t, c)
	select {
	case <-e.src.feeds[1].done:
		t.Fatal("another camera was disconnected")
	default:
	}
	other.Close()
}
