//go:build linux

package server

import (
	"io"
	"log"
	"os"
	"path/filepath"
	"testing"

	"github.com/Danondso/palaver/internal/config"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// writeInstalledFixture creates the files a complete install of the pinned
// versions has.
func writeInstalledFixture(t *testing.T, srv *Server) {
	t.Helper()
	writeFile(t, srv.BinaryPath, "#!/bin/sh\n")
	writeFile(t, binaryVersionFile(srv.BinaryPath), parakeetVersion+"\n")
	for _, name := range asrModelFiles {
		writeFile(t, filepath.Join(asrModelDir(srv.ModelsDir), name), "fake")
	}
	writeFile(t, modelVersionFile(srv.ModelsDir), asrModelTag+"\n")
	writeFile(t, filepath.Join(srv.OnnxDir, "libonnxruntime.so."+onnxRuntimeVersion), "fake")
}

// TestIsInstalledRejectsPalaver1Install covers upgrading from palaver 1.x:
// its install (unversioned binary, parakeet v2 models in the flat layout,
// ONNX Runtime 1.24.2) must not count as installed, or the new server would
// start against files it cannot load.
func TestIsInstalledRejectsPalaver1Install(t *testing.T) {
	srv := New(&config.ServerConfig{DataDir: t.TempDir(), Port: 5092}, log.New(io.Discard, "", 0))
	writeFile(t, srv.BinaryPath, "#!/bin/sh\n")
	for _, name := range supersededParakeetModels {
		writeFile(t, filepath.Join(srv.ModelsDir, name), "fake")
	}
	writeFile(t, filepath.Join(srv.OnnxDir, "libonnxruntime.so.1.24.2"), "fake")
	if err := os.Symlink("libonnxruntime.so.1.24.2", filepath.Join(srv.OnnxDir, "libonnxruntime.so")); err != nil {
		t.Fatal(err)
	}

	if srv.IsInstalled() {
		t.Error("IsInstalled() = true for a palaver 1.x install")
	}
}

// TestIsInstalledRejectsEachStalePart checks every pinned part is checked on
// its own: an otherwise complete install with one stale part is not installed.
func TestIsInstalledRejectsEachStalePart(t *testing.T) {
	cases := map[string]func(t *testing.T, srv *Server){
		"old binary version": func(t *testing.T, srv *Server) {
			writeFile(t, binaryVersionFile(srv.BinaryPath), "v0.10.0\n")
		},
		"old model version": func(t *testing.T, srv *Server) {
			writeFile(t, modelVersionFile(srv.ModelsDir), "v0.11.0\n")
		},
		"missing model file": func(t *testing.T, srv *Server) {
			if err := os.Remove(filepath.Join(asrModelDir(srv.ModelsDir), "encoder-local.int8.onnx")); err != nil {
				t.Fatal(err)
			}
		},
		"old onnx runtime": func(t *testing.T, srv *Server) {
			if err := os.RemoveAll(srv.OnnxDir); err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(srv.OnnxDir, "libonnxruntime.so.1.24.2"), "fake")
		},
	}
	for name, makeStale := range cases {
		t.Run(name, func(t *testing.T) {
			srv := New(&config.ServerConfig{DataDir: t.TempDir(), Port: 5092}, log.New(io.Discard, "", 0))
			writeInstalledFixture(t, srv)
			if !srv.IsInstalled() {
				t.Fatal("fixture is not installed before making it stale")
			}
			makeStale(t, srv)
			if srv.IsInstalled() {
				t.Error("IsInstalled() = true")
			}
		})
	}
}

func TestServerArgsUseOneWorker(t *testing.T) {
	args := serverArgs(5092, "/m")
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "-workers" {
			if args[i+1] != "1" {
				t.Errorf("-workers %s, want 1", args[i+1])
			}
			return
		}
	}
	t.Errorf("serverArgs %v has no -workers", args)
}
