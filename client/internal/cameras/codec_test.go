package cameras

import (
	"testing"

	"cvms/client/internal/config"
)

func TestPushedCodec(t *testing.T) {
	cfg := config.Config{ForceH264Sub: true}
	both := config.Camera{Sub: config.Stream{URL: "rtsp://x/sub"}}
	cases := []struct {
		cam                  config.Camera
		profile, codec, want string
	}{
		{both, "sub", "h265", "h264"},
		{both, "main", "h265", "h265"},
		{config.Camera{}, "sub", "h265", "h265"}, // no sub: main setting
		{both, "sub", "", ""},
	}
	for _, c := range cases {
		if got := pushedCodec(cfg, c.cam, c.profile, c.codec); got != c.want {
			t.Errorf("%s %q: got %q want %q", c.profile, c.codec, got, c.want)
		}
	}
}
