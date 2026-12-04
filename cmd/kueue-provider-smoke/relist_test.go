package main

import (
	"strings"
	"testing"
)

func TestParseRelistArgs(t *testing.T) {
	for _, phase := range []string{"record", "window", "converge", "recover-create", "accept-delete", "recover-delete", "recover-successor"} {
		got, err := parseRelistArgs([]string{"relist", phase})
		if err != nil || got != phase {
			t.Fatalf("parse %s: %q %v", phase, got, err)
		}
	}
	for _, phase := range []string{"delete", "successor"} {
		got, err := parseRelistArgs([]string{"relist", phase, "--hold"})
		if err != nil || got != phase {
			t.Fatalf("parse hold %s: %q %v", phase, got, err)
		}
	}
	if _, err := parseRelistArgs([]string{"relist", "preemption"}); err == nil {
		t.Fatal("accepted a phase owned by another smoke")
	}
	if _, err := parseRelistArgs([]string{"admission", "create"}); err == nil {
		t.Fatal("accepted an admission command")
	}
}

func TestRelistDeleteWorkerRejectsUnsafeConfiguration(t *testing.T) {
	for _, test := range []struct {
		name, optIn, journal, worker, binding, want string
	}{
		{name: "missing opt-in", want: "disposable kind opt-in"},
		{name: "acceptance credential present", optIn: "1", journal: "journal", worker: "worker", want: "must not receive"},
		{name: "missing worker credential", optIn: "1", binding: "binding", want: "separate database login"},
		{name: "binding credential reused", optIn: "1", worker: "binding", binding: "binding", want: "separate database login"},
	} {
		t.Run(test.name, func(t *testing.T) {
			env := map[string]string{
				"CCP_DISPOSABLE_KIND_SMOKE":   test.optIn,
				"POD_NAMESPACE":               smokeNamespace,
				"CCP_KUEUE_JOURNAL_DSN":       test.journal,
				"CCP_KUEUE_DELETE_WORKER_DSN": test.worker,
				"CCP_KUEUE_BINDING_DSN":       test.binding,
			}
			db, err := openRelistDeleteWorker(func(key string) string { return env[key] })
			if db != nil {
				_ = db.Close()
				t.Fatal("unexpected worker database")
			}
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("got %v, want %q", err, test.want)
			}
		})
	}
}
