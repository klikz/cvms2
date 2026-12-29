package media

import (
	"bytes"
	"testing"
)

func BenchmarkAUReader(b *testing.B) {
	data := h264Stream(100)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		r := NewAUReader(bytes.NewReader(data), "h264")
		for {
			_, err := r.Next()
			if err != nil {
				break
			}
		}
	}
}
