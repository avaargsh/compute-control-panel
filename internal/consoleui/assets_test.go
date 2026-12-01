package consoleui

import (
	"io/fs"
	"strings"
	"testing"
)

func TestAssetsPreserveDemoBoundary(t *testing.T) {
	assets, err := Assets()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"index.html", "app.js", "styles.css"} {
		content, err := fs.ReadFile(assets, name)
		if err != nil || len(content) == 0 {
			t.Fatalf("missing embedded asset %s: %v", name, err)
		}
	}
	index, err := fs.ReadFile(assets, "index.html")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(index), "模拟数据 · 非真实 GPU 监控") {
		t.Fatal("missing permanent synthetic data warning")
	}
	script, err := fs.ReadFile(assets, "app.js")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(script), `readObservationSnapshot("demo")`) {
		t.Fatal("Demo entry point must select synthetic mode explicitly")
	}
}
