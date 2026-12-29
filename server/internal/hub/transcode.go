package hub

import (
	"bufio"
	"context"
	"io"
	"log"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"

	"cvms/shared/ffmpegx"
	"cvms/shared/media"
)

// transcoder converts an H.265 Annex-B stream into H.264 with ffmpeg,
// on the GPU when the pipeline has one.
const defaultTranscoderQueueBytes = 8 << 20

type transcoder struct {
	cancel context.CancelFunc
	in     chan []byte
	once   sync.Once
	gotKey bool // only touched by the writer of Write
	dead   atomic.Bool

	queueMu    sync.Mutex
	queued     int64
	queueLimit int64

	process     *atomic.Int64
	processOnce sync.Once
}

// newTranscoder starts ffmpeg. out is called for every H.264 access unit.
// onExit, if set, is called once when ffmpeg exits on its own (not after
// Close), with its error output.
func newTranscoder(ffmpeg string, pipe ffmpegx.Pipeline, out func(media.AU), onExit func(msg string), process *atomic.Int64) (*transcoder, error) {
	ctx, cancel := context.WithCancel(context.Background())
	args := []string{"-hide_banner", "-loglevel", "error", "-nostdin"}
	args = append(args, pipe.TranscodeInputArgs()...)
	args = append(args,
		"-fflags", "nobuffer", "-flags", "low_delay",
		"-probesize", "1000000", "-analyzeduration", "0",
		"-use_wallclock_as_timestamps", "1",
		"-f", "hevc", "-i", "pipe:0",
		"-an", "-fps_mode", "passthrough")
	args = append(args, pipe.EncodeArgs()...)
	args = append(args, "-f", "h264", "pipe:1")
	cmd := exec.CommandContext(ctx, ffmpeg, args...)
	hideWindow(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	var stderr strings.Builder
	cmd.Stderr = &limitedWriter{w: &stderr, n: 4096}
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, err
	}
	t := &transcoder{cancel: cancel, in: make(chan []byte, 120), queueLimit: defaultTranscoderQueueBytes, process: process}
	if process != nil {
		process.Add(1)
	}
	go func() {
		w := bufio.NewWriterSize(stdin, 256*1024)
		for {
			select {
			case <-ctx.Done():
				stdin.Close()
				return
			case b := <-t.in:
				t.releaseQueue(int64(len(b)))
				if _, err := w.Write(b); err != nil {
					cancel()
					return
				}
				if len(t.in) == 0 {
					if err := w.Flush(); err != nil {
						cancel()
						return
					}
				}
			}
		}
	}()
	go func() {
		defer t.releaseProcess()
		r := media.NewAUReader(stdout, "h264")
		for {
			au, err := r.Next()
			if err != nil {
				break
			}
			out(au)
		}
		werr := cmd.Wait()
		closed := ctx.Err() != nil
		t.dead.Store(true)
		cancel()
		if closed {
			return
		}
		msg := strings.TrimSpace(stderr.String())
		if msg == "" && werr != nil {
			msg = werr.Error()
		}
		if msg == "" {
			msg = "ffmpeg exited"
		}
		log.Printf("transcoder (%s) exited: %s", pipe.Name, msg)
		if onExit != nil {
			onExit(msg)
		}
	}()
	return t, nil
}

func serializedAUBytes(au media.AU) int64 {
	var n int64
	for _, nal := range au {
		n += 4 + int64(len(nal))
	}
	return n
}

func (t *transcoder) reserveQueue(n int64) bool {
	t.queueMu.Lock()
	defer t.queueMu.Unlock()
	limit := t.queueLimit
	if limit <= 0 {
		limit = defaultTranscoderQueueBytes
	}
	if t.queued+n > limit {
		return false
	}
	t.queued += n
	return true
}

func (t *transcoder) releaseQueue(n int64) {
	t.queueMu.Lock()
	t.queued -= n
	t.queueMu.Unlock()
}

// Write queues an H.265 access unit, starting at the first keyframe. It
// drops data if ffmpeg falls behind. Must be called from one goroutine.
func (t *transcoder) Write(au media.AU, key bool) {
	if !t.gotKey && !key {
		return
	}
	if len(au) == 0 {
		return
	}
	n := serializedAUBytes(au)
	limit := t.queueLimit
	if limit <= 0 {
		limit = defaultTranscoderQueueBytes
	}
	if n > limit || !t.reserveQueue(n) {
		// Do not let FFmpeg decode a partial GOP after a drop.
		t.gotKey = false
		return
	}
	data := media.JoinAnnexB(au)
	select {
	case t.in <- data:
		t.gotKey = true
	default:
		t.releaseQueue(n)
		t.gotKey = false
	}
}

func (t *transcoder) releaseProcess() {
	t.processOnce.Do(func() {
		if t.process != nil {
			t.process.Add(-1)
		}
	})
}

// Close stops ffmpeg.
func (t *transcoder) Close() {
	t.once.Do(func() {
		t.cancel()
		t.releaseProcess()
	})
}

type limitedWriter struct {
	w io.Writer
	n int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if l.n <= 0 {
		return len(p), nil
	}
	q := p
	if len(q) > l.n {
		q = q[:l.n]
	}
	l.n -= len(q)
	_, _ = l.w.Write(q)
	return len(p), nil
}
