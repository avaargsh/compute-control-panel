package consoleauth

import (
	"os"
	"strconv"
	"strings"
)

// Require a separate unprivileged reader before accepting the deployed grant
// input. Linux process status is a startup observation, not a substitute for
// trusted procfs, immutable process credentials, ACL and mount verification.
func hostInventoryGrantReaderProcessAllowed(owner, group uint32) bool {
	groups, err := os.Getgroups()
	if err != nil || os.Getuid() != os.Geteuid() || os.Getgid() != os.Getegid() {
		return false
	}
	status, err := os.ReadFile("/proc/self/status")
	return err == nil && hostInventoryGrantReaderProcessPolicy(uint32(os.Geteuid()), uint32(os.Getegid()), owner, group, groups, string(status))
}

func hostInventoryGrantReaderProcessPolicy(uid, gid, owner, group uint32, groups []int, status string) bool {
	if uid == 0 || uid == owner || gid == 0 || group == 0 {
		return false
	}
	member := gid == group
	for _, g := range groups {
		if g >= 0 && uint32(g) == group {
			member = true
		}
	}
	if !member {
		return false
	}
	seen := map[string]bool{}
	for _, line := range strings.Split(status, "\n") {
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		fields := strings.Fields(value)
		switch key {
		case "Uid", "Gid":
			if len(fields) != 4 {
				return false
			}
			expected := uid
			if key == "Gid" {
				expected = gid
			}
			for _, field := range fields {
				id, err := strconv.ParseUint(field, 10, 32)
				if err != nil || uint32(id) != expected {
					return false
				}
			}
		case "CapInh", "CapPrm", "CapEff", "CapBnd", "CapAmb":
			if len(fields) != 1 || strings.Trim(fields[0], "0") != "" {
				return false
			}
		case "NoNewPrivs":
			if len(fields) != 1 || fields[0] != "1" {
				return false
			}
		default:
			continue
		}
		if seen[key] {
			return false
		}
		seen[key] = true
	}
	return len(seen) == 8
}
