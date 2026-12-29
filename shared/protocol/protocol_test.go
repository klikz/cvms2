package protocol

import (
	"testing"
)

func TestDecodeBin(t *testing.T) {
	payload := []byte{1, 2, 3}
	frame := DecodeBinMust(t, EncodeBin(BinVideo, 42, 1234, payload))
	if frame.Type != BinVideo || frame.ID != 42 || frame.TS != 1234 || len(frame.Payload) != len(payload) {
		t.Fatalf("unexpected frame: %+v", frame)
	}
}

func DecodeBinMust(t *testing.T, b []byte) BinFrame {
	t.Helper()
	frame, err := DecodeBin(b)
	if err != nil {
		t.Fatalf("DecodeBin: %v", err)
	}
	return frame
}

func TestDecodeBinRejectsOversizedFrame(t *testing.T) {
	_, err := DecodeBin(make([]byte, MaxMessageSize+1))
	if err == nil {
		t.Fatal("expected oversized frame to be rejected")
	}
}

func TestDecodeBinRejectsShortFrame(t *testing.T) {
	if _, err := DecodeBin(make([]byte, BinHeaderSize-1)); err == nil {
		t.Fatal("expected short frame to be rejected")
	}
}
