package main

import (
	"errors"
	"flag"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
)

type hostInventoryConfig struct {
	Enabled                                  bool
	Pool, Provider, ClusterUID, ClusterScope string
	Model, GPU, Shape, Fabric                string
	GrantFile, PublisherUID, ReaderGID       string
	Origin, CAFile, CertFile, KeyFile        string
}

func registerHostInventoryFlags(fs *flag.FlagSet) *hostInventoryConfig {
	c := new(hostInventoryConfig)
	fs.BoolVar(&c.Enabled, "host-inventory-enable", false, "explicitly enable the Linux Host Inventory API")
	fs.StringVar(&c.Pool, "host-inventory-pool", "", "trusted pool ID")
	fs.StringVar(&c.Provider, "host-inventory-provider", "", "trusted provider ID")
	fs.StringVar(&c.ClusterUID, "host-inventory-cluster-uid", "", "trusted physical cluster UID")
	fs.StringVar(&c.ClusterScope, "host-inventory-cluster-scope", "", "authorized cluster scope")
	fs.StringVar(&c.Model, "host-inventory-model", "", "trusted model ID")
	fs.StringVar(&c.GPU, "host-inventory-gpu", "", "trusted GPU ID")
	fs.StringVar(&c.Shape, "host-inventory-shape", "", "trusted shape ID")
	fs.StringVar(&c.Fabric, "host-inventory-fabric", "", "trusted fabric ID")
	fs.StringVar(&c.GrantFile, "host-inventory-grant-file", "", "independently published user grant file")
	fs.StringVar(&c.PublisherUID, "host-inventory-publisher-uid", "", "trusted grant publisher UID")
	fs.StringVar(&c.ReaderGID, "host-inventory-reader-gid", "", "dedicated read-only grant GID")
	fs.StringVar(&c.Origin, "host-inventory-origin", "", "trusted service HTTPS origin")
	fs.StringVar(&c.CAFile, "host-inventory-ca", "", "dedicated service CA file")
	fs.StringVar(&c.CertFile, "host-inventory-cert", "", "dedicated mTLS client certificate file")
	fs.StringVar(&c.KeyFile, "host-inventory-key", "", "dedicated mTLS client key file")
	return c
}

func hostInventoryNumericID(s string) (uint32, error) {
	n, err := strconv.ParseUint(s, 10, 32)
	if err != nil || strconv.FormatUint(n, 10) != s {
		return 0, errors.New("invalid host inventory numeric identity")
	}
	return uint32(n), nil
}

// Offline validation does not read credentials or establish source authority.
func (c hostInventoryConfig) validate(legacy, react bool) error {
	if !c.Enabled {
		if c != (hostInventoryConfig{}) {
			return errors.New("Host Inventory requires explicit opt-in")
		}
		return nil
	}
	// The API can be selected before the UI allowlist and view are integrated.
	if legacy || react {
		return errors.New("Host Inventory currently requires API-only console mode")
	}
	for _, v := range []string{c.Pool, c.Provider, c.ClusterUID, c.ClusterScope, c.Model, c.GPU, c.Shape, c.Fabric} {
		if v == "" || strings.TrimSpace(v) != v {
			return errors.New("Host Inventory requires complete fixed scope")
		}
	}
	seen := map[string]bool{}
	for _, p := range []string{c.GrantFile, c.CAFile, c.CertFile, c.KeyFile} {
		if !filepath.IsAbs(p) || filepath.Clean(p) != p || seen[p] {
			return errors.New("Host Inventory requires distinct clean absolute file paths")
		}
		seen[p] = true
	}
	if _, err := hostInventoryNumericID(c.PublisherUID); err != nil {
		return err
	}
	gid, err := hostInventoryNumericID(c.ReaderGID)
	if err != nil || gid == 0 {
		return errors.New("Host Inventory requires a non-root reader group")
	}
	u, err := url.Parse(c.Origin)
	if err != nil || u == nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || c.Origin != "https://"+u.Host {
		return errors.New("Host Inventory requires an exact HTTPS origin")
	}
	return nil
}
