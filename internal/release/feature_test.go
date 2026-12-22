package release

import "testing"

func TestFeatureCloseComment(t *testing.T) {
	got := featureCloseComment([]string{"#7", "owner/repo#8"})
	const want = "All child tasks of this Feature are closed:\n\n- #7\n- owner/repo#8\n\nClosed automatically by dumb-factory."
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
