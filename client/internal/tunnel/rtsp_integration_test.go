package tunnel

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/pion/rtp"

	"cvms/client/internal/cameras"
	"cvms/client/internal/config"
	"cvms/client/internal/secret"
	"cvms/shared/media"
	"cvms/shared/protocol"
)

type fakeRTSPHandler struct {
	stream *gortsplib.ServerStream
}

func (h *fakeRTSPHandler) OnDescribe(*gortsplib.ServerHandlerOnDescribeCtx) (*base.Response, *gortsplib.ServerStream, error) {
	return &base.Response{StatusCode: base.StatusOK}, h.stream, nil
}

func (h *fakeRTSPHandler) OnSetup(*gortsplib.ServerHandlerOnSetupCtx) (*base.Response, *gortsplib.ServerStream, error) {
	return &base.Response{StatusCode: base.StatusOK}, h.stream, nil
}

func (h *fakeRTSPHandler) OnPlay(*gortsplib.ServerHandlerOnPlayCtx) (*base.Response, error) {
	return &base.Response{StatusCode: base.StatusOK}, nil
}

func testRTSPAUs(t *testing.T, codec string) []media.AU {
	t.Helper()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	encoder, ext := "libx264", "h264"
	if codec == protocol.CodecH265 {
		encoder, ext = "libx265", "hevc"
	}
	out, err := exec.Command(ffmpeg, "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc=s=320x240:r=10", "-frames:v", "3",
		"-pix_fmt", "yuv420p", "-c:v", encoder, "-f", ext, "pipe:1").Output()
	if err != nil {
		t.Skipf("cannot generate %s test stream: %v", codec, err)
	}
	r := media.NewAUReader(bytes.NewReader(out), codec)
	var aus []media.AU
	for {
		au, err := r.Next()
		if err != nil {
			break
		}
		aus = append(aus, au)
	}
	if len(aus) == 0 {
		t.Fatalf("no %s access units generated", codec)
	}
	return aus
}

func startFakeRTSP(t *testing.T, codec string, malformed bool) (string, func()) {
	t.Helper()
	aus := testRTSPAUs(t, codec)
	var frm format.Format
	if codec == protocol.CodecH265 {
		h265 := &format.H265{PayloadTyp: 96}
		for _, nal := range aus[0] {
			switch media.NALType(codec, nal) {
			case 32:
				h265.VPS = nal
			case 33:
				h265.SPS = nal
			case 34:
				h265.PPS = nal
			}
		}
		frm = h265
	} else {
		h264 := &format.H264{PayloadTyp: 96, PacketizationMode: 1}
		for _, nal := range aus[0] {
			switch media.NALType(codec, nal) {
			case 7:
				h264.SPS = nal
			case 8:
				h264.PPS = nal
			}
		}
		frm = h264
	}
	desc := &description.Session{Medias: []*description.Media{{
		Type: description.MediaTypeVideo, Formats: []format.Format{frm},
	}}}
	handler := &fakeRTSPHandler{}
	server := &gortsplib.Server{RTSPAddress: "127.0.0.1:0", Handler: handler}
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	stream := &gortsplib.ServerStream{Server: server, Desc: desc}
	if err := stream.Initialize(); err != nil {
		server.Close()
		t.Fatal(err)
	}
	handler.stream = stream
	var encoder interface {
		Encode([][]byte) ([]*rtp.Packet, error)
	}
	var err error
	switch f := frm.(type) {
	case *format.H264:
		encoder, err = f.CreateEncoder()
	case *format.H265:
		encoder, err = f.CreateEncoder()
	default:
		err = errors.New("unsupported RTSP codec")
	}
	if err != nil {
		stream.Close()
		server.Close()
		t.Fatal(err)
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(40 * time.Millisecond)
		defer ticker.Stop()
		var timestamp uint32 = 1000
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				au := aus[0]
				if malformed {
					au = media.AU{[]byte("not-a-video-nal")}
				}
				packets, err := encoder.Encode(au)
				if err != nil {
					return
				}
				for _, packet := range packets {
					packet.Timestamp = timestamp
					_ = stream.WritePacketRTP(desc.Medias[0], packet)
				}
				timestamp += 3600
			}
		}
	}()
	cleanup := func() {
		close(stop)
		<-done
		stream.Close()
		server.Close()
	}
	return "rtsp://" + server.NetListener().Addr().String() + "/test", cleanup
}

func newRTSPIntegrationTunnel(t *testing.T, url, codec, ffmpegPath string) *Tunnel {
	t.Helper()
	dir := t.TempDir()
	box, err := secret.Open(filepath.Join(dir, "client.key"))
	if err != nil {
		t.Fatal(err)
	}
	store, _, err := config.Load(filepath.Join(dir, "config.yaml"), box)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(func(cfg *config.Config) error {
		cfg.FFmpegPath = ffmpegPath
		cfg.Cameras = append(cfg.Cameras, config.Camera{ID: "cam", Enabled: true, Main: config.Stream{URL: url, Codec: codec}})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return New(store, cameras.New(store), "integration")
}

func TestRTSPIntegrationMatrix(t *testing.T) {
	for _, codec := range []string{protocol.CodecH264, protocol.CodecH265} {
		t.Run(codec, func(t *testing.T) {
			url, cleanup := startFakeRTSP(t, codec, false)
			defer cleanup()
			tun := newRTSPIntegrationTunnel(t, url, codec, "")
			defer tun.Close()
			c := &conn{ctrl: make(chan []byte, 16), media: make(chan []byte, 16), done: make(chan struct{})}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			errCh := make(chan error, 1)
			go func() {
				errCh <- tun.pushStream(ctx, c, protocol.StreamStart{StreamID: 1, CameraID: "cam", Profile: protocol.ProfileMain})
			}()
			select {
			case frame := <-c.media:
				decoded, err := protocol.DecodeBin(frame)
				if err != nil || decoded.Type != protocol.BinVideo || decoded.ID != 1 {
					t.Fatalf("invalid media frame: %+v, %v", decoded, err)
				}
				cancel()
				select {
				case <-errCh:
				case <-time.After(2 * time.Second):
					t.Fatal("stream did not stop after cancellation")
				}
			case err := <-errCh:
				t.Fatalf("stream ended before delivering a frame: %v", err)
			case <-time.After(12 * time.Second):
				t.Fatal("timed out waiting for RTSP video")
			}
		})
	}
}

func TestRTSPIntegrationStartFailure(t *testing.T) {
	url, cleanup := startFakeRTSP(t, protocol.CodecH264, false)
	defer cleanup()
	dir := t.TempDir()
	notExecutable := filepath.Join(dir, "ffmpeg")
	if err := os.WriteFile(notExecutable, []byte("not executable"), 0o600); err != nil {
		t.Fatal(err)
	}
	tun := newRTSPIntegrationTunnel(t, url, protocol.CodecH264, notExecutable)
	defer tun.Close()
	c := &conn{ctrl: make(chan []byte, 16), media: make(chan []byte, 16), done: make(chan struct{})}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := tun.pushStream(ctx, c, protocol.StreamStart{StreamID: 2, CameraID: "cam", Profile: protocol.ProfileMain})
	if err == nil {
		t.Fatal("expected FFmpeg start failure")
	}
}

func TestRTSPIntegrationMalformedInput(t *testing.T) {
	url, cleanup := startFakeRTSP(t, protocol.CodecH264, true)
	defer cleanup()
	tun := newRTSPIntegrationTunnel(t, url, protocol.CodecH264, "")
	defer tun.Close()
	c := &conn{ctrl: make(chan []byte, 16), media: make(chan []byte, 16), done: make(chan struct{})}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := tun.pushStream(ctx, c, protocol.StreamStart{StreamID: 3, CameraID: "cam", Profile: protocol.ProfileMain})
	if err == nil {
		t.Fatal("malformed input unexpectedly completed without error")
	}
	if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
		t.Logf("malformed input returned FFmpeg error: %v", err)
	}
}
