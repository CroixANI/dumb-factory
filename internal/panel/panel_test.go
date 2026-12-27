package panel

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"
)

func TestFaviconMatchesRepositoryIcon(t *testing.T) {
	icon, err := os.ReadFile(filepath.Join("..", "..", "favicon.svg"))
	if err != nil {
		t.Fatal(err)
	}
	if want := "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString(icon); string(FaviconURL) != want {
		t.Fatal("embedded favicon differs from the repository favicon")
	}
}
