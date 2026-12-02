package main

import "flag"

// registerReferenceFlags does not enable the route or read any credentials.
func registerReferenceFlags(fs *flag.FlagSet) *referenceConfig {
	c := new(referenceConfig)
	fs.BoolVar(&c.Enabled, "gpu-reference-enable", false, "explicitly enable local read-only GPU references (Linux only)")
	fs.StringVar(&c.NodeName, "gpu-reference-node", "", "operator-pinned local Node name")
	fs.StringVar(&c.NodeUID, "gpu-reference-node-uid", "", "operator-pinned local Node UID")
	fs.StringVar(&c.Namespace, "gpu-reference-namespace", "", "operator-bound Pod namespace")
	fs.StringVar(&c.Resource, "gpu-reference-resource", "", "one allowlisted GPU resource name")
	fs.StringVar(&c.TokenFile, "gpu-reference-token-file", "", "separate scoped ServiceAccount token file")
	fs.StringVar(&c.Socket, "gpu-reference-socket", "", "local kubelet PodResources Unix socket")
	return c
}
