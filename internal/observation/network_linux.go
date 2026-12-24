package observation

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// NetworkSnapshot is a local, non-atomic Linux sysfs observation. Class
// presence and positive references are not proof of complete host inventory,
// device health, usable bandwidth, fabric role, or scheduling eligibility.
type NetworkSnapshot struct {
	Source           string              `json:"source"`
	StartedAt        time.Time           `json:"started_at"`
	FinishedAt       time.Time           `json:"finished_at"`
	PCIClassPresent  bool                `json:"pci_class_present"`
	RDMAClassPresent bool                `json:"rdma_class_present"`
	Interfaces       []NetworkInterface  `json:"interfaces"`
	RDMADevices      []NetworkRDMADevice `json:"rdma_devices"`
}

type NetworkPCI struct {
	BDF string `json:"bdf"`
	// nil means absent; -1 is the kernel's explicit unknown; 0 is valid.
	NUMANode *int `json:"numa_node,omitempty"`
}

type NetworkInterface struct {
	Name      string      `json:"name"`
	IfIndex   uint32      `json:"if_index"`
	OperState string      `json:"oper_state"`
	PCI       *NetworkPCI `json:"pci,omitempty"`
}

type NetworkRDMADevice struct {
	Name  string            `json:"name"`
	PCI   *NetworkPCI       `json:"pci,omitempty"`
	Ports []NetworkRDMAPort `json:"ports"`
}

type NetworkRDMAPort struct {
	Number        uint32 `json:"number"`
	State         string `json:"state"`
	PhysicalState string `json:"physical_state"`
	LinkLayer     string `json:"link_layer"`
	// Rate is kernel-reported text, not measured throughput.
	Rate              string             `json:"rate"`
	GIDNetdevsPresent bool               `json:"gid_netdevs_present"`
	GIDNetdevs        []NetworkGIDNetdev `json:"gid_netdevs"`
}

type NetworkGIDNetdev struct {
	Index uint32 `json:"index"`
	// A missing name records an unreadable/unpopulated GID index (EINVAL).
	// A reported name is not an authenticated binding to a netdev or GPU.
	Name string `json:"name,omitempty"`
}

var (
	networkName = regexp.MustCompile(`^[a-zA-Z0-9_.:@-]{1,128}$`)
	pciBDF      = regexp.MustCompile(`^[0-9a-f]{4}:[0-9a-f]{2}:[01][0-9a-f]\.[0-7]$`)
)

type sysfsFileID struct{ dev, ino uint64 }

func networkFileID(info os.FileInfo) sysfsFileID {
	st := info.Sys().(*syscall.Stat_t) // Linux os.FileInfo
	return sysfsFileID{uint64(st.Dev), st.Ino}
}

type networkCollector struct {
	ctx        context.Context
	root       *os.Root
	pci        map[sysfsFileID]string
	gidEntries int
	// Non-nil only for a host-bound RDMA topology observation.
	identities map[string]sysfsFileID
}

// CollectNetworkSysfs reads a trusted, operator-selected sysfs mount (normally
// /sys). It issues no device commands and follows only root-contained symlinks.
// The deadline is checked between reads; a blocked kernel read is not preempted.
// Any required read failure discards the whole frame. No host identity or
// claim of atomicity is established by this local collector.
func CollectNetworkSysfs(ctx context.Context, sysfsRoot string) (NetworkSnapshot, error) {
	out, _, err := collectNetworkSysfs(ctx, sysfsRoot, nil)
	return out, err
}

// Both the network and optional independently provisioned accelerator
// functions are collected under the same open sysfs root and time window.
func collectNetworkSysfs(ctx context.Context, sysfsRoot string, gpuRoutes []GPUDeviceRoute) (NetworkSnapshot, []ObservedGPUDevice, error) {
	if ctx == nil || sysfsRoot == "" {
		return NetworkSnapshot{}, nil, errors.New("invalid network observation configuration")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return NetworkSnapshot{}, nil, err
	}
	started := time.Now().UTC()
	root, err := os.OpenRoot(sysfsRoot)
	if err != nil {
		return NetworkSnapshot{}, nil, err
	}
	defer root.Close()
	out, gpus, err := collectNetworkSysfsRoot(ctx, root, gpuRoutes, nil)
	if err != nil {
		return NetworkSnapshot{}, nil, err
	}
	if out.FinishedAt.Before(started) || out.StartedAt.Before(started) {
		return NetworkSnapshot{}, nil, errors.New("network observation clock reversed")
	}
	out.StartedAt = started
	return out, gpus, nil
}

func collectNetworkSysfsRoot(ctx context.Context, root *os.Root, gpuRoutes []GPUDeviceRoute, identities map[string]sysfsFileID) (NetworkSnapshot, []ObservedGPUDevice, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return NetworkSnapshot{}, nil, err
	}
	started := time.Now().UTC()
	c := networkCollector{ctx: ctx, root: root, pci: make(map[sysfsFileID]string), identities: identities}
	out, err := c.collect()
	if err != nil {
		return NetworkSnapshot{}, nil, err
	}
	gpus := make([]ObservedGPUDevice, 0, len(gpuRoutes))
	for _, route := range gpuRoutes {
		gpu, err := c.readGPUDevice(route)
		if err != nil {
			return NetworkSnapshot{}, nil, err
		}
		gpus = append(gpus, gpu)
	}
	for name := range identities {
		if _, err := c.directory(name); err != nil {
			return NetworkSnapshot{}, nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		return NetworkSnapshot{}, nil, err
	}
	finished := time.Now().UTC()
	if finished.Before(started) {
		return NetworkSnapshot{}, nil, errors.New("network observation clock reversed")
	}
	out.Source = "linux-sysfs"
	out.StartedAt, out.FinishedAt = started, finished
	return out, gpus, nil
}

func (c *networkCollector) collect() (NetworkSnapshot, error) {
	out := NetworkSnapshot{Interfaces: []NetworkInterface{}, RDMADevices: []NetworkRDMADevice{}}
	names, present, err := c.entries("bus/pci/devices", 4096, true)
	if err != nil {
		return NetworkSnapshot{}, err
	}
	out.PCIClassPresent = present
	for _, name := range names {
		if !pciBDF.MatchString(name) {
			return NetworkSnapshot{}, errors.New("invalid PCI directory entry")
		}
		info, err := c.directory("bus/pci/devices/" + name)
		if err != nil {
			return NetworkSnapshot{}, err
		}
		id := networkFileID(info)
		if _, exists := c.pci[id]; exists {
			return NetworkSnapshot{}, errors.New("duplicate PCI device directory identity")
		}
		c.pci[id] = name
	}
	names, _, err = c.entries("class/net", 512, false)
	if err != nil {
		return NetworkSnapshot{}, err
	}
	indices := make(map[uint32]bool)
	for _, name := range names {
		p := "class/net/" + name
		if c.identities != nil {
			if _, err := c.directory(p); err != nil {
				return NetworkSnapshot{}, err
			}
		}
		indexText, err := c.read(p + "/ifindex")
		if err != nil {
			return NetworkSnapshot{}, err
		}
		index, err := networkNumber(indexText, false)
		if err != nil || indices[index] {
			return NetworkSnapshot{}, errors.New("invalid or duplicate interface index")
		}
		indices[index] = true
		state, err := c.read(p + "/operstate")
		if err != nil {
			return NetworkSnapshot{}, err
		}
		pci, err := c.devicePCI(p)
		if err != nil {
			return NetworkSnapshot{}, err
		}
		out.Interfaces = append(out.Interfaces, NetworkInterface{Name: name, IfIndex: index, OperState: state, PCI: pci})
	}
	names, present, err = c.entries("class/infiniband", 128, true)
	if err != nil {
		return NetworkSnapshot{}, err
	}
	out.RDMAClassPresent = present
	for _, name := range names {
		p := "class/infiniband/" + name
		if c.identities != nil {
			if _, err := c.directory(p); err != nil {
				return NetworkSnapshot{}, err
			}
		}
		pci, err := c.devicePCI(p)
		if err != nil {
			return NetworkSnapshot{}, err
		}
		ports, _, err := c.entries(p+"/ports", 32, false)
		if err != nil {
			return NetworkSnapshot{}, err
		}
		hca := NetworkRDMADevice{Name: name, PCI: pci, Ports: []NetworkRDMAPort{}}
		for _, port := range ports {
			number, err := networkNumber(port, false)
			if err != nil {
				return NetworkSnapshot{}, err
			}
			if c.identities != nil {
				if _, err := c.directory(p + "/ports/" + port); err != nil {
					return NetworkSnapshot{}, err
				}
			}
			record, err := c.port(p+"/ports/"+port, number)
			if err != nil {
				return NetworkSnapshot{}, err
			}
			hca.Ports = append(hca.Ports, record)
		}
		slices.SortFunc(hca.Ports, func(a, b NetworkRDMAPort) int { return cmp.Compare(a.Number, b.Number) })
		out.RDMADevices = append(out.RDMADevices, hca)
	}
	return out, nil
}

func networkNumber(s string, zeroAllowed bool) (uint32, error) {
	v, err := strconv.ParseUint(s, 10, 32)
	if err != nil || strconv.FormatUint(v, 10) != s || (!zeroAllowed && v == 0) {
		return 0, errors.New("invalid network index")
	}
	return uint32(v), nil
}

// Resolve by directory identity, not by a guessed BDF in a symlink target.
// For auxiliary or virtual devices with no direct PCI parent, omit PCI.
func (c *networkCollector) devicePCI(p string) (*NetworkPCI, error) {
	link := p + "/device"
	if _, err := c.root.Lstat(link); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	info, err := c.directory(link)
	if err != nil {
		return nil, err
	}
	bdf, ok := c.pci[networkFileID(info)]
	if !ok {
		return nil, nil
	}
	current, err := c.directory("bus/pci/devices/" + bdf)
	if err != nil {
		return nil, err
	}
	if !os.SameFile(info, current) {
		return nil, errors.New("PCI directory identity changed during collection")
	}
	root, err := c.root.OpenRoot(link)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	pinned, err := root.Stat(".")
	if err != nil || !os.SameFile(info, pinned) {
		return nil, errors.New("PCI directory identity changed during collection")
	}
	reader := networkCollector{ctx: c.ctx, root: root}
	numa, err := reader.readNUMANode("numa_node")
	if err != nil {
		return nil, err
	}
	// Recheck both names after the pinned read. This prevents attributing a
	// read from a replacement directory to the previously observed BDF;
	// it is still not an atomic PCI or network snapshot.
	for _, name := range []string{link, "bus/pci/devices/" + bdf} {
		current, err := c.directory(name)
		if err != nil || !os.SameFile(info, current) {
			return nil, errors.New("PCI directory identity changed during collection")
		}
	}
	return &NetworkPCI{BDF: bdf, NUMANode: numa}, nil
}

func (c *networkCollector) readNUMANode(numaPath string) (*int, error) {
	if _, err := c.root.Lstat(numaPath); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	raw, err := c.read(numaPath)
	if err != nil {
		return nil, err
	}
	n, err := strconv.ParseInt(raw, 10, 32)
	if err != nil || n < -1 || strconv.FormatInt(n, 10) != raw {
		return nil, errors.New("invalid NUMA node")
	}
	value := int(n)
	return &value, nil
}

func (c *networkCollector) port(p string, number uint32) (NetworkRDMAPort, error) {
	out := NetworkRDMAPort{Number: number, GIDNetdevs: []NetworkGIDNetdev{}}
	for _, attr := range []struct {
		name string
		dest *string
	}{
		{"state", &out.State}, {"phys_state", &out.PhysicalState}, {"link_layer", &out.LinkLayer}, {"rate", &out.Rate},
	} {
		s, err := c.read(p + "/" + attr.name)
		if err != nil {
			return NetworkRDMAPort{}, err
		}
		*attr.dest = s
	}
	base := p + "/gid_attrs/ndevs"
	names, present, err := c.entries(base, 1024, true)
	if err != nil {
		return NetworkRDMAPort{}, err
	}
	c.gidEntries += len(names)
	if c.gidEntries > 8192 {
		return NetworkRDMAPort{}, errors.New("total GID entry limit exceeded")
	}
	out.GIDNetdevsPresent = present
	for _, name := range names {
		index, err := networkNumber(name, true)
		if err != nil {
			return NetworkRDMAPort{}, err
		}
		device, err := c.read(base + "/" + name)
		// Linux returns EINVAL for an unpopulated or unassociated GID.
		if errors.Is(err, syscall.EINVAL) {
			device = ""
		} else if err != nil {
			return NetworkRDMAPort{}, err
		} else if !networkName.MatchString(device) || device == "." || device == ".." {
			return NetworkRDMAPort{}, errors.New("invalid GID netdev name")
		}
		out.GIDNetdevs = append(out.GIDNetdevs, NetworkGIDNetdev{Index: index, Name: device})
	}
	slices.SortFunc(out.GIDNetdevs, func(a, b NetworkGIDNetdev) int { return cmp.Compare(a.Index, b.Index) })
	return out, nil
}

func (c *networkCollector) directory(p string) (os.FileInfo, error) {
	if err := c.ctx.Err(); err != nil {
		return nil, err
	}
	info, err := c.root.Stat(p)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("expected sysfs directory: %s", p)
	}
	if err := c.recordTopologyIdentity(p, info); err != nil {
		return nil, err
	}
	return info, nil
}

func (c *networkCollector) recordTopologyIdentity(p string, info os.FileInfo) error {
	if c.identities != nil {
		id := networkFileID(info)
		if previous, ok := c.identities[p]; ok && previous != id {
			return errors.New("topology directory identity changed")
		}
		c.identities[p] = id
	}
	return nil
}

func (c *networkCollector) entries(p string, limit int, optional bool) ([]string, bool, error) {
	if err := c.ctx.Err(); err != nil {
		return nil, false, err
	}
	if optional {
		if _, err := c.root.Lstat(p); errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		} else if err != nil {
			return nil, false, err
		}
	}
	f, err := c.root.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, false, err
	}
	if !info.IsDir() {
		return nil, false, fmt.Errorf("expected sysfs directory: %s", p)
	}
	if err := c.recordTopologyIdentity(p, info); err != nil {
		return nil, false, err
	}
	entries, err := f.ReadDir(limit + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, false, err
	}
	if len(entries) > limit {
		return nil, false, fmt.Errorf("sysfs directory limit exceeded: %s", p)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if !networkName.MatchString(name) || name == "." || name == ".." {
			return nil, false, errors.New("invalid sysfs entry name")
		}
		names = append(names, name)
	}
	slices.Sort(names)
	return names, true, nil
}

func (c *networkCollector) read(p string) (string, error) {
	if err := c.ctx.Err(); err != nil {
		return "", err
	}
	f, err := c.root.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("expected regular sysfs attribute: %s", p)
	}
	b, err := io.ReadAll(io.LimitReader(f, 257))
	if err != nil {
		return "", err
	}
	if len(b) > 256 {
		return "", fmt.Errorf("sysfs attribute limit exceeded: %s", p)
	}
	s := strings.TrimSuffix(string(b), "\n")
	if s == "" || s != strings.TrimSpace(s) {
		return "", fmt.Errorf("invalid sysfs attribute: %s", p)
	}
	for _, ch := range s {
		if ch < 32 || ch > 126 {
			return "", fmt.Errorf("invalid sysfs attribute: %s", path.Base(p))
		}
	}
	return s, nil
}
