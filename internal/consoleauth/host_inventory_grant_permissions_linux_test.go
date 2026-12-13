package consoleauth

import (
	"os"
	"path/filepath"
	"testing"
)

func TestGrantFilePermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "grant")
	if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	uid, gid := uint32(os.Geteuid()), uint32(os.Getegid())
	for _, tc := range []struct {
		name         string
		mode         os.FileMode
		owner, group uint32
		want         bool
	}{
		{"dedicated-reader-group", 0640, uid, gid, true},
		{"owner-only", 0600, uid, gid, false},
		{"group-write", 0660, uid, gid, false},
		{"world-readable", 0644, uid, gid, false},
		{"wrong-owner", 0640, uid ^ 1, gid, false},
		{"wrong-group", 0640, uid, gid ^ 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.Chmod(path, tc.mode); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if got := hostInventoryGrantFilePermissions(info, tc.owner, tc.group); got != tc.want {
				t.Fatalf("accepted=%v want=%v", got, tc.want)
			}
		})
	}
}

func TestGrantReaderIdentity(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		reader, publisher, group uint32
		groups                   []int
		want                     bool
	}{
		{"independent", 1001, 1002, 1003, []int{1003}, true},
		{"same-owner", 1002, 1002, 1003, []int{1003}, false},
		{"root-reader", 0, 1002, 1003, []int{1003}, false},
		{"missing-group", 1001, 1002, 1003, []int{1004}, false},
		{"root-group", 1001, 1002, 0, []int{0}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := hostInventoryGrantReaderAllowed(tc.reader, tc.publisher, tc.group, tc.groups); got != tc.want {
				t.Fatalf("allowed=%v want=%v", got, tc.want)
			}
		})
	}
}
