//go:build linux

package server

import (
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// parakeetVersion pins the Parakeet server release. Pinned, not "latest": the
// server changed its ONNX Runtime requirement (v0.5.0) and model layout
// (v0.11.0) under palaver while palaver downloaded whatever was latest.
const parakeetVersion = "v0.12.0"

// The ASR models ship as an OCI image on GHCR, built by the Parakeet project
// from NVIDIA's parakeet-tdt-0.6b-v3 checkpoint. asrModelTag is the image tag;
// it only needs to change when the server needs different model files.
const (
	asrModelRepo = "achetronic/parakeet-models-asr-int8"
	asrModelTag  = "v0.12.0"
)

// asrModelFiles are the files the server loads from <models>/asr/int8. The
// image also holds encoder-full.int8.onnx (652 MB), which the server does not
// load, so palaver skips it.
var asrModelFiles = []string{"config.json", "vocab.txt", "encoder-local.int8.onnx", "decoder_joint-model.int8.onnx"}

// supersededParakeetModels are files palaver 1.x downloaded into the models
// directory (parakeet-tdt-0.6b-v2, flat layout). Setup deletes them.
var supersededParakeetModels = []string{"config.json", "vocab.txt", "encoder-model.int8.onnx", "decoder_joint-model.int8.onnx"}

func asrModelDir(modelsDir string) string {
	return filepath.Join(modelsDir, "asr", "int8")
}

// Version markers record which pinned version is installed, so a palaver
// upgrade that pins a newer binary or model replaces the old one instead of
// treating any existing file as current.
func binaryVersionFile(binaryPath string) string { return binaryPath + ".version" }
func modelVersionFile(modelsDir string) string {
	return filepath.Join(asrModelDir(modelsDir), ".version")
}

// hasVersion reports whether the marker file holds exactly version.
func hasVersion(markerPath, version string) bool {
	b, err := os.ReadFile(markerPath) //nolint:gosec // path built from the data directory
	return err == nil && strings.TrimSpace(string(b)) == version
}

func writeVersion(markerPath, version string) error {
	return os.WriteFile(markerPath, []byte(version+"\n"), 0o644) //nolint:gosec // not secret
}

func libExtension() string {
	return ".so"
}

func serverBinaryName() string {
	return "parakeet"
}

func serverBinaryPath() string {
	return ""
}

func resolveServerBinary(dataDir string) string {
	return filepath.Join(dataDir, "parakeet")
}

func isServerInstalled(binaryPath, modelsDir string) bool {
	return binaryInstalled(binaryPath) && modelsInstalled(modelsDir)
}

func binaryInstalled(binaryPath string) bool {
	if _, err := os.Stat(binaryPath); err != nil {
		return false
	}
	return hasVersion(binaryVersionFile(binaryPath), parakeetVersion)
}

func modelsInstalled(modelsDir string) bool {
	for _, name := range asrModelFiles {
		if _, err := os.Stat(filepath.Join(asrModelDir(modelsDir), name)); err != nil {
			return false
		}
	}
	return hasVersion(modelVersionFile(modelsDir), asrModelTag)
}

func serverArgs(port int, modelsDir string) []string {
	return []string{
		"-port", fmt.Sprintf("%d", port),
		"-models", modelsDir,
		// Dictation transcribes one clip at a time. The server defaults to 4
		// concurrent workers, each needing up to ~2 GB of RAM (int8).
		"-workers", "1",
	}
}

func serverEnv(onnxDir string) []string {
	onnxLib := filepath.Join(onnxDir, "libonnxruntime.so")
	return []string{
		fmt.Sprintf("ONNXRUNTIME_LIB=%s", onnxLib),
		fmt.Sprintf("LD_LIBRARY_PATH=%s:%s", onnxDir, os.Getenv("LD_LIBRARY_PATH")),
	}
}

func healthCheckURL(port int) string {
	return fmt.Sprintf("http://localhost:%d/v1/models", port)
}

func healthCheckTimeout() time.Duration {
	return 120 * time.Second
}

func serverReadyLog() string {
	return "parakeet is ready"
}

func needsOnnxRuntime() bool {
	return true
}

func setupServer(binaryPath, modelsDir, onnxDir string, logger *log.Logger, progress ProgressFunc) error {
	if !binaryInstalled(binaryPath) {
		logger.Printf("downloading parakeet %s...", parakeetVersion)
		checksum, err := downloadFile(parakeetBinaryURL(), binaryPath, progress, "binary")
		if err != nil {
			return fmt.Errorf("download parakeet binary: %w", err)
		}
		logger.Printf("binary SHA256: %s", checksum)
		if err := verifyBinary(binaryPath); err != nil {
			_ = os.Remove(binaryPath)
			return fmt.Errorf("downloaded binary is invalid: %w", err)
		}
		if err := os.Chmod(binaryPath, 0o755); err != nil { //nolint:gosec // the server binary must be executable
			return fmt.Errorf("chmod parakeet binary: %w", err)
		}
		if err := writeVersion(binaryVersionFile(binaryPath), parakeetVersion); err != nil {
			return fmt.Errorf("record parakeet version: %w", err)
		}
	}

	if !modelsInstalled(modelsDir) {
		logger.Printf("downloading Parakeet models (%s:%s)...", asrModelRepo, asrModelTag)
		dir := asrModelDir(modelsDir)
		if err := ghcr.extractFiles(asrModelRepo, asrModelTag, "models", asrModelFiles, dir, progress, "models"); err != nil {
			return fmt.Errorf("download parakeet models: %w", err)
		}
		if err := writeVersion(modelVersionFile(modelsDir), asrModelTag); err != nil {
			return fmt.Errorf("record model version: %w", err)
		}
	}
	removeSuperseded(modelsDir, supersededParakeetModels, logger)

	if !onnxRuntimeInstalled(onnxDir) {
		logger.Printf("downloading ONNX Runtime %s...", onnxRuntimeVersion)
		// Start clean so an older runtime's libraries cannot linger.
		if err := os.RemoveAll(onnxDir); err != nil {
			return fmt.Errorf("remove old onnxruntime: %w", err)
		}
		if err := downloadAndExtractOnnxRuntime(onnxDir, progress); err != nil {
			return fmt.Errorf("download onnxruntime: %w", err)
		}
	}

	return nil
}

// parakeetBinaryURL returns the GitHub release URL for the pinned parakeet binary.
func parakeetBinaryURL() string {
	arch := runtime.GOARCH
	return fmt.Sprintf(
		"https://github.com/achetronic/parakeet/releases/download/%s/parakeet-linux-%s",
		parakeetVersion, arch,
	)
}

// verifyBinary checks that a file starts with the ELF magic bytes, providing
// a basic integrity check that the downloaded binary is a valid executable.
func verifyBinary(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	magic := make([]byte, 4)
	if _, err := io.ReadFull(f, magic); err != nil {
		return fmt.Errorf("read magic bytes: %w", err)
	}
	// ELF magic: 0x7f 'E' 'L' 'F'
	if magic[0] != 0x7f || magic[1] != 'E' || magic[2] != 'L' || magic[3] != 'F' {
		return fmt.Errorf("not a valid ELF binary (got %x)", magic)
	}
	return nil
}
