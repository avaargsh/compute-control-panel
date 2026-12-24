package consoleui

import (
	"io/fs"
	"testing"
)

func TestEmbeddedReactAssets(t *testing.T) {
	assets, err := ReactAssets()
	if !reactBuildEnabled {
		if err == nil || assets != nil {
			t.Fatal("untagged build must fail closed")
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range []string{"index.html", "live.html"} {
		if body, err := fs.ReadFile(assets, entry); err != nil || len(body) == 0 {
			t.Fatalf("embedded entry %s: %v", entry, err)
		}
	}
	if _, err := fs.Stat(assets, "src"); err == nil {
		t.Fatal("embedded assets expose source tree")
	}
}
