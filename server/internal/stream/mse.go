package stream

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/fmp4"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/fmp4/seekablebuffer"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/mp4/codecs"
	"github.com/gorilla/websocket"

	"cvms/server/internal/hub"
)

const mseFrameTimeout = 20 * time.Second

var mseUpgrader = websocket.Upgrader{
	ReadBufferSize:  1024,
	WriteBufferSize: 64 * 1024,
	// same-origin is enforced by the session cookie (SameSite) and the
	// Origin check below.
	CheckOrigin: sameOrigin,
}

// hevcCodecString builds the RFC 6381 codec string, e.g. hvc1.1.6.L93.B0.
func hevcCodecString(s *h265.SPS) string {
	p := s.ProfileTierLevel
	var flags uint32
	for i, f := range p.GeneralProfileCompatibilityFlag {
		if f {
			flags |= 1 << uint(i) // bit order reversed as required by RFC 6381
		}
	}
	tier := "L"
	if p.GeneralTierFlag == 1 {
		tier = "H"
	}
	space := ""
	if p.GeneralProfileSpace > 0 {
		space = string(rune('A' + p.GeneralProfileSpace - 1))
	}
	cons := "B0"
	if !p.GeneralProgressiveSourceFlag {
		cons = "0"
	}
	return fmt.Sprintf("hvc1.%s%d.%X.%s%d.%s", space, p.GeneralProfileIdc, flags, tier, p.GeneralLevelIdc, cons)
}

func sameOrigin(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" {
		return true
	}
	return o == "http://"+r.Host || o == "https://"+r.Host
}

var avccBuffers = sync.Pool{New: func() any { return make([]byte, 0, 64*1024) }}

func marshalAVCC(au [][]byte) []byte {
	n := 0
	for _, nal := range au {
		n += 4 + len(nal)
	}
	b := avccBuffers.Get().([]byte)
	if cap(b) < n {
		b = make([]byte, 0, max(n, 64*1024))
	} else {
		b = b[:0]
	}
	for _, nal := range au {
		b = binary.BigEndian.AppendUint32(b, uint32(len(nal)))
		b = append(b, nal...)
	}
	return b
}

func putAVCCBuffer(b []byte) {
	if cap(b) <= 8<<20 {
		avccBuffers.Put(b)
	}
}

// ServeMSE upgrades to WebSocket and streams fragmented MP4: first a JSON
// text message {codec,width,height}, then the init segment, then one
// fragment per frame.
func ServeMSE(w http.ResponseWriter, r *http.Request, h *hub.Hub, v *hub.Viewer, onEnd func()) {
	ws, err := mseUpgrader.Upgrade(w, r, nil)
	if err != nil {
		h.Unsubscribe(v)
		if onEnd != nil {
			onEnd()
		}
		return
	}
	defer func() {
		ws.Close()
		h.Unsubscribe(v)
		if onEnd != nil {
			onEnd()
		}
	}()
	// browsers send nothing but control frames on this socket; cap data
	// messages so a confused client cannot make the read loop allocate
	ws.SetReadLimit(64 << 10)
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		for {
			if _, _, err := ws.ReadMessage(); err != nil {
				return
			}
		}
	}()

	const timescale = 90000
	var (
		inited   bool
		sps      []byte
		prev     *hub.Frame
		baseTime uint64
		seq      uint32
	)
	write := func(t int, b []byte) error {
		_ = ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
		return ws.WriteMessage(t, b)
	}
	emit := func(f *hub.Frame, dur uint32) error {
		avcc := marshalAVCC(f.AU)
		defer putAVCCBuffer(avcc)
		seq++
		part := fmp4.Part{
			SequenceNumber: seq,
			Tracks: []*fmp4.PartTrack{{
				ID:       1,
				BaseTime: baseTime,
				Samples:  []*fmp4.Sample{{Duration: dur, IsNonSyncSample: !f.Key, Payload: avcc}},
			}},
		}
		baseTime += uint64(dur)
		var buf seekablebuffer.Buffer
		if err := part.Marshal(&buf); err != nil {
			return err
		}
		return write(websocket.BinaryMessage, buf.Bytes())
	}
	frameTimer := time.NewTimer(mseFrameTimeout)
	defer frameTimer.Stop()
	ping := time.NewTicker(20 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-closed:
			return
		case <-v.Done():
			return
		case <-frameTimer.C:
			return
		case <-ping.C:
			_ = ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := ws.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		case fr := <-v.Frames():
			if !frameTimer.Stop() {
				select {
				case <-frameTimer.C:
				default:
				}
			}
			frameTimer.Reset(mseFrameTimeout)
			v.Release(fr)
			f := fr
			if !inited {
				if !f.Key || f.SPS == nil || f.PPS == nil || (f.Codec == "h265" && f.VPS == nil) {
					continue
				}
				var codecStr string
				var width, height int
				var trackCodec codecs.Codec
				if f.Codec == "h265" {
					var s h265.SPS
					if err := s.Unmarshal(f.SPS); err != nil {
						continue
					}
					codecStr = hevcCodecString(&s)
					width, height = s.Width(), s.Height()
					trackCodec = &codecs.H265{VPS: f.VPS, SPS: f.SPS, PPS: f.PPS}
				} else {
					var s h264.SPS
					if err := s.Unmarshal(f.SPS); err != nil {
						continue
					}
					sps = f.SPS
					codecStr = fmt.Sprintf("avc1.%02x%02x%02x", sps[1], sps[2], sps[3])
					width, height = s.Width(), s.Height()
					trackCodec = &codecs.H264{SPS: f.SPS, PPS: f.PPS}
				}
				meta, _ := json.Marshal(map[string]any{"codec": codecStr, "width": width, "height": height})
				if write(websocket.TextMessage, meta) != nil {
					return
				}
				init := fmp4.Init{Tracks: []*fmp4.InitTrack{{ID: 1, TimeScale: timescale, Codec: trackCodec}}}
				var buf seekablebuffer.Buffer
				if err := init.Marshal(&buf); err != nil {
					return
				}
				if write(websocket.BinaryMessage, buf.Bytes()) != nil {
					return
				}
				inited = true
			}
			if prev != nil {
				dur := uint32(3600)
				if d := f.TS - prev.TS; d > 0 && d < 1_000_000 {
					dur = uint32(d * timescale / 1_000_000)
					if dur == 0 {
						dur = 1
					}
				}
				if emit(prev, dur) != nil {
					return
				}
			}
			prev = &f
		}
	}
}
