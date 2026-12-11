package tunnel

import (
	"context"
	"testing"
)

func TestReserveForced(t *testing.T) {
	tn := &Tunnel{}
	ctx, cancel := context.WithCancel(context.Background())
	release, ok := tn.reserveForced(context.Background(), 2)
	if _, ok2 := tn.reserveForced(ctx, 2); !ok || !ok2 {
		t.Fatal("two slots expected")
	}
	if _, ok := tn.reserveForced(context.Background(), 2); ok {
		t.Fatal("limit not applied")
	}
	release()
	release()
	cancel()
	for tn.forced.Load() != 0 {
	}
	if _, ok := tn.reserveForced(context.Background(), 0); !ok {
		t.Fatal("0 means no limit")
	}
}

func TestEncoderBusy(t *testing.T) {
	if !encoderBusy("[h264_nvenc @ 0x1] OpenEncodeSessionEx failed: out of memory (10)\nConversion failed!") {
		t.Fatal("session limit not detected")
	}
	if encoderBusy("rtsp://cam: Connection refused") {
		t.Fatal("camera error is not an encoder error")
	}
}
