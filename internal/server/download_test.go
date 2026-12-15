package server

import (
	"io"
	"log"
	"os"
	"path/filepath"
	"testing"
)

func TestRemoveSupersededDeletesOnlyListedNames(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"old.bin", "current.bin"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(dir, "olddir", "nested"), 0o750); err != nil {
		t.Fatal(err)
	}

	removeSuperseded(dir, []string{"old.bin", "olddir", "never-existed.bin"}, log.New(io.Discard, "", 0))

	for _, gone := range []string{"old.bin", "olddir"} {
		if _, err := os.Lstat(filepath.Join(dir, gone)); !os.IsNotExist(err) {
			t.Errorf("%s still exists (err=%v)", gone, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "current.bin")); err != nil {
		t.Errorf("current.bin was removed: %v", err)
	}
}
