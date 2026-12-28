package panel

import (
	"io/fs"
	"testing"
	"testing/fstest"
)

func TestAssetFingerprintFollowsEveryAsset(t *testing.T) {
	shared := func() fstest.MapFS {
		return fstest.MapFS{"panel.css": {Data: []byte("a{}")}, "panel.html": {Data: []byte("<p>")}}
	}
	own := func() fstest.MapFS {
		return fstest.MapFS{"page.js": {Data: []byte("run();")}}
	}
	original := AssetFingerprint(shared(), own())
	if original == "" || AssetFingerprint(shared(), own()) != original {
		t.Fatalf("equal assets give unstable fingerprint %q", original)
	}
	for name, changed := range map[string][]fs.FS{
		"shared style":    {fstest.MapFS{"panel.css": {Data: []byte("b{}")}, "panel.html": {Data: []byte("<p>")}}, own()},
		"shared template": {fstest.MapFS{"panel.css": {Data: []byte("a{}")}, "panel.html": {Data: []byte("<i>")}}, own()},
		"own script":      {shared(), fstest.MapFS{"page.js": {Data: []byte("stop();")}}},
		"renamed asset":   {shared(), fstest.MapFS{"other.js": {Data: []byte("run();")}}},
		"added asset":     {shared(), own(), fstest.MapFS{"new.css": {}}},
		"moved boundary":  {shared(), fstest.MapFS{"page.j": {Data: []byte("srun();")}}},
	} {
		if AssetFingerprint(changed...) == original {
			t.Errorf("%s keeps the fingerprint", name)
		}
	}
}
