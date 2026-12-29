package stream

import (
	"bytes"
	"testing"
)

func TestMarshalAVCC(t *testing.T) {
	au := [][]byte{{1, 2}, {3}}
	got := marshalAVCC(au)
	defer putAVCCBuffer(got)
	want := []byte{0, 0, 0, 2, 1, 2, 0, 0, 0, 1, 3}
	if !bytes.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func BenchmarkMarshalAVCC(b *testing.B) {
	au := make([][]byte, 100)
	for i := range au {
		au[i] = make([]byte, 1024)
	}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		buf := marshalAVCC(au)
		putAVCCBuffer(buf)
	}
}
