package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// referenceConfig describes an operator-bound, optional local GPU reference
// source. Validation is offline: it does not dial the socket, contact the API,
// or attest that either credential has the intended Kubernetes RBAC.
type referenceConfig struct {
	Enabled                                bool
	NodeName, NodeUID, Namespace, Resource string
	TokenFile, Socket                      string
}

func (c referenceConfig) validate(inventoryToken string, resources []string) error {
	if !c.Enabled {
		if c != (referenceConfig{}) {
			return errors.New("GPU reference configuration requires explicit opt-in")
		}
		return nil
	}
	for _, value := range []string{c.NodeName, c.NodeUID, c.Namespace, c.Resource, c.TokenFile, c.Socket} {
		if value == "" || strings.TrimSpace(value) != value {
			return errors.New("GPU reference configuration requires complete fixed scope and local source")
		}
	}
	if !slices.Contains(resources, c.Resource) {
		return errors.New("GPU reference resource must be in the inventory allowlist")
	}
	if !filepath.IsAbs(c.Socket) || filepath.Clean(c.Socket) != c.Socket {
		return errors.New("GPU reference socket requires a clean absolute path")
	}
	socket, err := os.Lstat(c.Socket)
	if err != nil || socket.Mode()&os.ModeSocket == 0 {
		return errors.New("GPU reference endpoint must be a filesystem socket")
	}
	inventory, err := os.Stat(inventoryToken)
	if err != nil || !inventory.Mode().IsRegular() {
		return errors.New("inventory credential file unavailable")
	}
	reference, err := os.Stat(c.TokenFile)
	if err != nil || !reference.Mode().IsRegular() || os.SameFile(inventory, reference) {
		return errors.New("GPU reference requires a separate regular credential file")
	}
	return nil
}
