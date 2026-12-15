//go:build darwin

package server

import (
	"os"
	"path/filepath"
	"testing"
)

// writeInstalledFixture creates the files a complete macOS install has.
func writeInstalledFixture(t *testing.T, srv *Server) {
	t.Helper()
	// BinaryPath normally comes from PATH (whisper-server); point it at a temp file.
	srv.BinaryPath = filepath.Join(t.TempDir(), "whisper-server")
	if err := os.WriteFile(srv.BinaryPath, []byte("#!/bin/sh\n"), 0o755); err != nil { //nolint:gosec // test file, intentionally executable
		t.Fatal(err)
	}
	if err := os.MkdirAll(srv.ModelsDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srv.ModelsDir, whisperModel), []byte("fake"), 0o600); err != nil {
		t.Fatal(err)
	}
}
