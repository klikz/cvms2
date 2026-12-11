package redact

import "testing"

func TestURLs(t *testing.T) {
	for in, want := range map[string]string{
		"rtsp://admin:p%40ss@10.0.0.5:554/v: Invalid data": "rtsp://***@10.0.0.5:554/v: Invalid data",
		"rtsp://admin:p@ss@10.0.0.5/v":                     "rtsp://***@10.0.0.5/v",
		"a rtsp://u:p@h/1\nb RTSPS://u:p@h/2":              "a rtsp://***@h/1\nb RTSPS://***@h/2",
		"http://h/snap?user=a&password=secret&ch=1":        "http://h/snap?user=a&password=***&ch=1",
		"rtsp://10.0.0.5/stream@1: camera not reachable":   "rtsp://10.0.0.5/stream@1: camera not reachable",
		"authentication failed (401)":                      "authentication failed (401)",
	} {
		if got := URLs(in); got != want {
			t.Errorf("URLs(%q) = %q, want %q", in, got, want)
		}
	}
}
