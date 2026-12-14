package consoleauth

import (
	"net/http"
	"testing"
	"time"
)

func TestHostInventoryRouteDisabledByDefault(t *testing.T) {
	cfg := sessionConfig(t, time.Now)
	h, err := NewHandler(cfg, &testReader{})
	if err != nil {
		t.Fatal(err)
	}
	if got := response(h, tlsRequest("GET", consoleHostInventoryPath, "", "")).Code; got != http.StatusNotFound {
		t.Fatalf("disabled host inventory route status=%d", got)
	}
}

func TestHostInventoryMountRejectsIncompleteConfig(t *testing.T) {
	cfg := sessionConfig(t, time.Now)
	if h, err := NewHandlerWithHostInventory(cfg, &testReader{}, nil, "", HostInventoryConfig{}); err == nil || h != nil {
		t.Fatal("incomplete host inventory configuration accepted")
	}
}
