//go:build linux

package server

import (
	"archive/tar"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// onnxRuntimeVersion is the ONNX Runtime palaver bundles. parakeet v0.5.0 and
// later need 1.25 or newer.
const onnxRuntimeVersion = "1.25.1"

// onnxRuntimeInstalled reports whether onnxDir holds the pinned ONNX Runtime
// version. Any other version, or a system-wide copy, does not count: the
// server is started with ONNXRUNTIME_LIB pointing into onnxDir.
func onnxRuntimeInstalled(onnxDir string) bool {
	_, err := os.Stat(filepath.Join(onnxDir, "libonnxruntime.so."+onnxRuntimeVersion))
	return err == nil
}

// onnxRuntimeURL returns the GitHub release URL for the ONNX Runtime C library.
func onnxRuntimeURL() string {
	var platform string
	switch runtime.GOARCH {
	case "arm64":
		platform = "linux-aarch64"
	default:
		platform = "linux-x64"
	}
	return fmt.Sprintf(
		"https://github.com/microsoft/onnxruntime/releases/download/v%s/onnxruntime-%s-%s.tgz",
		onnxRuntimeVersion, platform, onnxRuntimeVersion,
	)
}

// downloadAndExtractOnnxRuntime downloads the ONNX Runtime tgz and extracts
// the lib/ directory contents into destDir.
func downloadAndExtractOnnxRuntime(destDir string, progress ProgressFunc) error {
	if err := os.MkdirAll(destDir, 0o755); err != nil { //nolint:gosec // standard data directory permissions
		return fmt.Errorf("create onnx dir: %w", err)
	}

	url := onnxRuntimeURL()
	resp, err := downloadClient.Get(url)
	if err != nil {
		return fmt.Errorf("download onnxruntime: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download onnxruntime: HTTP %d", resp.StatusCode)
	}

	total := resp.ContentLength
	var downloaded int64

	// Wrap body in a counting reader for progress
	cr := &countingReader{
		r:          resp.Body,
		total:      total,
		progress:   progress,
		stage:      "onnxruntime",
		downloaded: &downloaded,
	}

	gz, err := gzip.NewReader(cr)
	if err != nil {
		return fmt.Errorf("gzip: %w", err)
	}
	defer func() { _ = gz.Close() }()

	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("tar: %w", err)
		}

		// We only want files from the lib/ subdirectory
		// Path looks like: onnxruntime-linux-x64-X.Y.Z/lib/libonnxruntime.so.X.Y.Z
		parts := strings.SplitN(hdr.Name, "/", 2)
		if len(parts) < 2 {
			continue
		}
		relPath := parts[1]
		if !strings.HasPrefix(relPath, "lib/") {
			continue
		}

		// Resolve destDir via EvalSymlinks to prevent traversal through
		// previously-extracted symlinks (satisfies CodeQL go/unsafe-unzip-symlink).
		realDestDir, err := filepath.EvalSymlinks(destDir)
		if err != nil {
			return fmt.Errorf("resolve dest dir: %w", err)
		}

		// Build the candidate destination from the archive entry and validate containment
		candidateDest := filepath.Join(realDestDir, hdr.Name) //nolint:gosec // validated via EvalSymlinks+HasPrefix containment check below
		realDest, err := filepath.EvalSymlinks(filepath.Dir(candidateDest))
		if err != nil {
			// Parent doesn't exist yet — fall back to syntactic check
			realDest = filepath.Clean(candidateDest)
		} else {
			realDest = filepath.Join(realDest, filepath.Base(candidateDest))
		}
		relDest, err := filepath.Rel(realDestDir, realDest)
		if err != nil || strings.HasPrefix(filepath.Clean(relDest), "..") {
			return fmt.Errorf("tar entry %q escapes destination directory", hdr.Name)
		}
		// Use only the base filename for the actual destination
		safeDest := filepath.Join(realDestDir, filepath.Base(realDest))

		switch hdr.Typeflag {
		case tar.TypeDir:
			continue
		case tar.TypeSymlink:
			// ONNX Runtime symlinks are same-directory (e.g. libonnxruntime.so -> libonnxruntime.so.1.24.2).
			// Resolve and validate the link target
			candidate := filepath.Join(realDestDir, hdr.Linkname) //nolint:gosec // validated via EvalSymlinks+Rel containment check below
			realTarget, err := filepath.EvalSymlinks(filepath.Dir(candidate))
			if err != nil {
				// Target parent doesn't exist yet — fall back to syntactic check
				realTarget = filepath.Clean(candidate)
			} else {
				realTarget = filepath.Join(realTarget, filepath.Base(candidate))
			}
			relTarget, err := filepath.Rel(realDestDir, realTarget)
			if err != nil || strings.HasPrefix(filepath.Clean(relTarget), "..") {
				return fmt.Errorf("symlink %s target %q escapes target directory", filepath.Base(safeDest), hdr.Linkname)
			}
			_ = os.Remove(safeDest)
			if err := os.Symlink(hdr.Linkname, safeDest); err != nil {
				return fmt.Errorf("symlink %s: %w", filepath.Base(safeDest), err)
			}
		default:
			// Limit extraction size and detect oversized entries.
			const maxFileSize = 500 * 1024 * 1024 // 500 MB safety cap
			limit := hdr.Size
			if limit <= 0 || limit > maxFileSize {
				limit = maxFileSize
			}
			out, err := os.OpenFile(safeDest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(hdr.Mode)) //nolint:gosec // mode from trusted ONNX Runtime archive
			if err != nil {
				return fmt.Errorf("create %s: %w", filepath.Base(safeDest), err)
			}
			n, err := io.Copy(out, io.LimitReader(tr, limit+1))
			if err != nil {
				_ = out.Close()
				return fmt.Errorf("extract %s: %w", filepath.Base(safeDest), err)
			}
			if n > limit {
				_ = out.Close()
				_ = os.Remove(safeDest)
				return fmt.Errorf("extract %s: file exceeds size limit (%d bytes)", filepath.Base(safeDest), limit)
			}
			_ = out.Close()
		}
	}

	return nil
}

// countingReader wraps an io.Reader and reports progress.
type countingReader struct {
	r          io.Reader
	total      int64
	downloaded *int64
	progress   ProgressFunc
	stage      string
}

func (cr *countingReader) Read(p []byte) (int, error) {
	n, err := cr.r.Read(p)
	*cr.downloaded += int64(n)
	if cr.progress != nil {
		cr.progress(cr.stage, *cr.downloaded, cr.total)
	}
	return n, err
}
