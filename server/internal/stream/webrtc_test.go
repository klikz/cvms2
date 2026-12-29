package stream

import (
	"bytes"
	"testing"

	"github.com/pion/rtp/codecs"

	"cvms/shared/media"
)

func TestWebRTCSampleBufferSplitParameterSets(t *testing.T) {
	sps := []byte{0x67, 0x42, 0x00, 0x1f}
	pps := []byte{0x68, 0xce, 0x3c, 0x80}
	idr := []byte{0x65, 0x88, 0x80}

	first := newWebRTCSampleBuffer(0, media.AU{sps})
	firstCopy := append([]byte(nil), first...)
	payloader := &codecs.H264Payloader{}
	if packets := payloader.Payload(1500, first); len(packets) != 0 {
		t.Fatalf("SPS-only sample produced packets: %d", len(packets))
	}

	second := newWebRTCSampleBuffer(0, media.AU{pps, idr})
	if !bytes.Equal(first, firstCopy) {
		t.Fatal("second sample overwrote the first sample's retained SPS buffer")
	}
	packets := payloader.Payload(1500, second)
	if len(packets) == 0 || packets[0][0]&0x1f != 24 {
		t.Fatalf("missing STAP-A packet: %v", packets)
	}
	if !bytes.Contains(packets[0], sps) || !bytes.Contains(packets[0], pps) {
		t.Fatalf("STAP-A does not contain both parameter sets: %v", packets[0])
	}
}
