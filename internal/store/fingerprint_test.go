package store

import "testing"

func TestTheFingerprintIsTheGateThisBuildEnforces(t *testing.T) {
	fp := Fingerprint()
	if fp.Generation != storeVersion {
		t.Fatalf("generation %d, the gate refuses above %d", fp.Generation, storeVersion)
	}
	if len(fp.Channels) != len(channelSchemas) {
		t.Fatalf("channels %v, the gate checks %d", fp.Channels, len(channelSchemas))
	}
	for key, s := range channelSchemas {
		if fp.Channels[key] != s.version {
			t.Fatalf("channel %q at v%d, the gate holds v%d", key, fp.Channels[key], s.version)
		}
	}
}
