package hub

import (
	"sync/atomic"
	"testing"
)

func TestTranscoderProcessReleaseOnce(t *testing.T) {
	var count atomic.Int64
	count.Add(1)
	tr := &transcoder{process: &count}
	tr.releaseProcess()
	tr.releaseProcess()
	if got := count.Load(); got != 0 {
		t.Fatalf("process count = %d, want 0", got)
	}
}
