package main

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestHostInventoryCredentialPath(t *testing.T) {
	for _, name := range []string{"regular", "leaf-symlink", "parent-symlink", "fifo", "directory", "empty", "oversize", "missing"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "credential.pem")
			const fixture = "fixture credential bytes"
			if err := os.WriteFile(path, []byte(fixture), 0600); err != nil {
				t.Fatal(err)
			}
			switch name {
			case "leaf-symlink":
				alias := filepath.Join(dir, "alias.pem")
				if err := os.Symlink(path, alias); err != nil {
					t.Fatal(err)
				}
				path = alias
			case "parent-symlink":
				alias := filepath.Join(t.TempDir(), "alias")
				if err := os.Symlink(dir, alias); err != nil {
					t.Fatal(err)
				}
				path = filepath.Join(alias, "credential.pem")
			case "fifo":
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if err := syscall.Mkfifo(path, 0600); err != nil {
					t.Fatal(err)
				}
			case "directory":
				path = dir
			case "empty":
				if err := os.Truncate(path, 0); err != nil {
					t.Fatal(err)
				}
			case "oversize":
				if err := os.Truncate(path, (256<<10)+1); err != nil {
					t.Fatal(err)
				}
			case "missing":
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			}
			got, err := readHostInventoryCredential(path)
			if name == "regular" {
				if err != nil || string(got) != fixture {
					t.Fatal("regular credential unavailable")
				}
				return
			}
			if err != errHostInventoryCredentials || got != nil {
				t.Fatal("unsafe credential path accepted")
			}
		})
	}
}
