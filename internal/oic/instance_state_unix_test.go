//go:build !windows

package oic

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPrivateStateOwnerOnly(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private")
	if err := ensurePrivateDir(dir); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(dir); err != nil || info.Mode().Perm() != 0700 {
		t.Fatal("invalid private directory", err)
	}
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if ensurePrivateDir(dir) == nil {
		t.Fatal("reused publicly readable private state")
	}
}
