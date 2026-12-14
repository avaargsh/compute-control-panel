package consoleauth

import (
	"strings"
	"testing"
)

const grantReaderStatus = "Uid:\t61003\t61003\t61003\t61003\nGid:\t61002\t61002\t61002\t61002\nCapInh:\t0000000000000000\nCapPrm:\t0000000000000000\nCapEff:\t0000000000000000\nCapBnd:\t0000000000000000\nCapAmb:\t0000000000000000\nNoNewPrivs:\t1\n"

func TestHostInventoryGrantProcessPolicy(t *testing.T) {
	for _, tc := range []struct {
		name, status           string
		uid, gid, owner, group uint32
		groups                 []int
		want                   bool
	}{
		{"independent", grantReaderStatus, 61003, 61002, 61001, 61002, nil, true},
		{"supplementary", grantReaderStatus, 61003, 61002, 61001, 61004, []int{61004}, true},
		{"root", grantReaderStatus, 0, 61002, 61001, 61002, nil, false},
		{"publisher", grantReaderStatus, 61003, 61002, 61003, 61002, nil, false},
		{"root-group", grantReaderStatus, 61003, 61002, 61001, 0, []int{0}, false},
		{"wrong-group", grantReaderStatus, 61003, 61002, 61001, 61004, nil, false},
		{"saved-root", strings.Replace(grantReaderStatus, "Uid:\t61003\t61003\t61003", "Uid:\t61003\t61003\t0", 1), 61003, 61002, 61001, 61002, nil, false},
		{"filesystem-root-group", strings.Replace(grantReaderStatus, "Gid:\t61002\t61002\t61002\t61002", "Gid:\t61002\t61002\t61002\t0", 1), 61003, 61002, 61001, 61002, nil, false},
		{"effective-capability", strings.Replace(grantReaderStatus, "CapEff:\t0000000000000000", "CapEff:\t0000000000000001", 1), 61003, 61002, 61001, 61002, nil, false},
		{"bounding-capability", strings.Replace(grantReaderStatus, "CapBnd:\t0000000000000000", "CapBnd:\t0000000000000001", 1), 61003, 61002, 61001, 61002, nil, false},
		{"new-privileges", strings.Replace(grantReaderStatus, "NoNewPrivs:\t1", "NoNewPrivs:\t0", 1), 61003, 61002, 61001, 61002, nil, false},
		{"missing-status", "", 61003, 61002, 61001, 61002, nil, false},
		{"duplicate-status", grantReaderStatus + "NoNewPrivs:\t1\n", 61003, 61002, 61001, 61002, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := hostInventoryGrantReaderProcessPolicy(tc.uid, tc.gid, tc.owner, tc.group, tc.groups, tc.status); got != tc.want {
				t.Fatalf("allowed=%v want=%v", got, tc.want)
			}
		})
	}
}
