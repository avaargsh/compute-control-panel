package main

import (
	"flag"
	"io"
	"testing"
)

func TestReferenceFlags(t *testing.T) {
	fs := flag.NewFlagSet("console", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	cfg := registerReferenceFlags(fs)
	if *cfg != (referenceConfig{}) {
		t.Fatal("GPU references must default off")
	}
	if err := fs.Parse([]string{"-gpu-reference-enable", "-gpu-reference-node", "node-a", "-gpu-reference-node-uid", "uid-a", "-gpu-reference-namespace", "ns-a", "-gpu-reference-resource", "nvidia.com/gpu", "-gpu-reference-token-file", "/secure/reference.token", "-gpu-reference-socket", "/var/lib/kubelet/pod-resources/kubelet.sock"}); err != nil {
		t.Fatal(err)
	}
	want := referenceConfig{Enabled: true, NodeName: "node-a", NodeUID: "uid-a", Namespace: "ns-a", Resource: "nvidia.com/gpu", TokenFile: "/secure/reference.token", Socket: "/var/lib/kubelet/pod-resources/kubelet.sock"}
	if *cfg != want {
		t.Fatalf("unexpected config: %+v", *cfg)
	}
}
