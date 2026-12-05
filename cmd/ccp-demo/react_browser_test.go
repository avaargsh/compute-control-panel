package main

import (
	"context"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/avaargsh/compute-control-panel/internal/consoleui"
)

func TestReactDemoConsoleChromium(t *testing.T) {
	if os.Getenv("CCP_TEST_REACT_BROWSER") != "1" {
		t.Skip("requires explicit built React Chromium acceptance")
	}
	chrome := os.Getenv("CCP_TEST_CHROME")
	if chrome == "" {
		t.Fatal("CCP_TEST_CHROME must identify installed Chromium")
	}
	api, err := demoHandler(time.Now)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(nil)
	defer server.Close()
	server.Config.Handler, err = consoleui.ReactHandler(server.Listener.Addr().String(), "demo", os.DirFS("../../web/dist"), api)
	if err != nil {
		t.Fatal(err)
	}
	server.Start()

	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "../../web/tests/go-handler-smoke.mjs", chrome, "demo", server.URL)
	output, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(output), "react_go_demo=PASS source=synthetic handler=actual physical_gpu=false") {
		t.Fatalf("React Demo Chromium failed: %v\n%s", err, output)
	}
	t.Log("react_go_demo=PASS source=synthetic handler=actual physical_gpu=false")
}
