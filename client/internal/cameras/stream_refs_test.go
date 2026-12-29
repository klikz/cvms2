package cameras

import (
	"testing"

	"cvms/shared/protocol"
)

func TestKeyframeSurvivesUntilLastStreamStops(t *testing.T) {
	m := &Manager{keys: map[string]keyframe{}, streamRefs: map[string]map[uint32]struct{}{}}
	m.RegisterStream("cam", protocol.ProfileSub, 1)
	m.RegisterStream("cam", protocol.ProfileSub, 2)
	m.SetKeyframeForStream("cam", protocol.ProfileSub, 2, protocol.CodecH264, []byte{1, 2, 3})
	m.UnregisterStream("cam", protocol.ProfileSub, 1)
	if _, ok := m.freshKeyframe("cam/sub"); !ok {
		t.Fatal("first stream stop cleared the second stream's keyframe")
	}
	m.UnregisterStream("cam", protocol.ProfileSub, 2)
	if _, ok := m.freshKeyframe("cam/sub"); ok {
		t.Fatal("last stream stop did not clear the keyframe")
	}
}
