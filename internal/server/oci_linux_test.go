//go:build linux

package server

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeRegistry serves one image, repo:tag, as an image index whose
// linux/amd64 manifest has the given gzipped tar layers. It returns the blobs
// it serves by digest, so a test can swap in bytes that no longer match.
func fakeRegistry(t *testing.T, repo, tag string, layers [][]byte) (*httptest.Server, map[string][]byte) {
	t.Helper()
	blobs := map[string][]byte{}
	var layerDescs []map[string]any
	for _, l := range layers {
		sum := sha256.Sum256(l)
		d := "sha256:" + hex.EncodeToString(sum[:])
		blobs[d] = l
		layerDescs = append(layerDescs, map[string]any{"mediaType": "application/vnd.oci.image.layer.v1.tar+gzip", "digest": d, "size": len(l)})
	}
	manifest, _ := json.Marshal(map[string]any{"mediaType": mediaOCIManifest, "layers": layerDescs})
	msum := sha256.Sum256(manifest)
	mdigest := "sha256:" + hex.EncodeToString(msum[:])
	index, _ := json.Marshal(map[string]any{"mediaType": mediaOCIIndex, "manifests": []map[string]any{
		{"mediaType": mediaOCIManifest, "digest": "sha256:attestation", "platform": map[string]string{"architecture": "unknown", "os": "unknown"}},
		{"mediaType": mediaOCIManifest, "digest": mdigest, "platform": map[string]string{"architecture": "amd64", "os": "linux"}},
	}})

	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			if got := r.URL.Query().Get("scope"); got != "repository:"+repo+":pull" {
				t.Errorf("token scope = %q", got)
			}
			_, _ = w.Write([]byte(`{"token":"tok"}`))
			return
		}
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/v2/" + repo + "/manifests/" + tag:
			_, _ = w.Write(index)
		case "/v2/" + repo + "/manifests/" + mdigest:
			_, _ = w.Write(manifest)
		default:
			if d, ok := strings.CutPrefix(r.URL.Path, "/v2/"+repo+"/blobs/"); ok && blobs[d] != nil {
				_, _ = w.Write(blobs[d])
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}
	})), blobs
}

// tarGz builds a gzipped tar of regular files, path → content.
func tarGz(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(content)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func readDir(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(dir, e.Name())) //nolint:gosec // test reads files it extracted into a temp dir
		if err != nil {
			t.Fatal(err)
		}
		got[e.Name()] = string(b)
	}
	return got
}

func TestOCIExtractFilesTakesOnlyWantedFiles(t *testing.T) {
	base := tarGz(t, map[string]string{"etc/os-release": "alpine"})
	models := tarGz(t, map[string]string{
		"models/config.json":          "{}",
		"models/encoder-local.onnx":   "local",
		"models/encoder-full.onnx":    "full, not loaded by the server",
		"other/config.json":           "wrong prefix",
		"models/../escape/vocab.txt":  "traversal attempt",
		"models/nested/encoder.onnx":  "not a wanted name",
		"models/encoder-local.onnx.x": "not a wanted name",
	})
	srv, _ := fakeRegistry(t, "org/models", "v1", [][]byte{base, models})
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "asr", "int8")
	c := &ociClient{base: srv.URL, http: srv.Client()}
	if err := c.extractFiles("org/models", "v1", "models", []string{"config.json", "encoder-local.onnx"}, dest, nil, "models"); err != nil {
		t.Fatal(err)
	}

	got := readDir(t, dest)
	want := map[string]string{"config.json": "{}", "encoder-local.onnx": "local"}
	if len(got) != len(want) || got["config.json"] != want["config.json"] || got["encoder-local.onnx"] != want["encoder-local.onnx"] {
		t.Errorf("extracted %v, want %v", got, want)
	}
}

func TestOCIExtractFilesRejectsCorruptLayer(t *testing.T) {
	srv, blobs := fakeRegistry(t, "org/models", "v1", [][]byte{tarGz(t, map[string]string{"models/config.json": "{}"})})
	defer srv.Close()
	// Serve a well-formed layer whose bytes do not match the manifest's digest.
	for d := range blobs {
		blobs[d] = tarGz(t, map[string]string{"models/config.json": "tampered"})
	}

	dest := t.TempDir()
	c := &ociClient{base: srv.URL, http: srv.Client()}
	err := c.extractFiles("org/models", "v1", "models", []string{"config.json"}, dest, nil, "models")
	if err == nil {
		t.Fatal("extractFiles succeeded on a layer that does not match its digest")
	}
	if got := readDir(t, dest); len(got) != 0 {
		t.Errorf("files left behind after a failed download: %v", got)
	}
}

func TestOCIExtractFilesFailsWhenFileMissing(t *testing.T) {
	srv, _ := fakeRegistry(t, "org/models", "v1", [][]byte{tarGz(t, map[string]string{"models/config.json": "{}"})})
	defer srv.Close()

	c := &ociClient{base: srv.URL, http: srv.Client()}
	err := c.extractFiles("org/models", "v1", "models", []string{"config.json", "vocab.txt"}, t.TempDir(), nil, "models")
	if err == nil || !strings.Contains(err.Error(), "vocab.txt") {
		t.Errorf("err = %v, want one naming the missing vocab.txt", err)
	}
}
