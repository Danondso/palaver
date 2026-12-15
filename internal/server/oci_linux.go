//go:build linux

package server

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// ociClient downloads files from an image in an OCI registry that allows
// anonymous pulls, such as GHCR. It speaks just enough of the registry API to
// fetch a tagged image's layers: a pull token, the image index or manifest,
// and the layer blobs.
type ociClient struct {
	base string // registry base URL, e.g. https://ghcr.io
	http *http.Client
}

// ghcr is the client for GitHub Container Registry. Model layers are close to
// a gigabyte, so the timeout is far longer than downloadClient's.
var ghcr = &ociClient{base: "https://ghcr.io", http: &http.Client{Timeout: time.Hour}}

const (
	mediaOCIIndex        = "application/vnd.oci.image.index.v1+json"
	mediaOCIManifest     = "application/vnd.oci.image.manifest.v1+json"
	mediaDockerList      = "application/vnd.docker.distribution.manifest.list.v2+json"
	mediaDockerManifest  = "application/vnd.docker.distribution.manifest.v2+json"
	maxOCIManifestSize   = 4 << 20
	maxOCIExtractedBytes = 2 << 30 // per file; the largest model file is ~650 MB
)

type ociDescriptor struct {
	MediaType string `json:"mediaType"`
	Digest    string `json:"digest"`
	Size      int64  `json:"size"`
	Platform  *struct {
		Architecture string `json:"architecture"`
		OS           string `json:"os"`
	} `json:"platform,omitempty"`
}

type ociManifest struct {
	MediaType string          `json:"mediaType"`
	Manifests []ociDescriptor `json:"manifests"` // set for an image index
	Layers    []ociDescriptor `json:"layers"`    // set for an image manifest
}

// extractFiles downloads repo:tag and writes the files named in want from its
// layers into destDir. An entry matches when its path is prefix/name. Each
// file is written to a temporary name and renamed into place only after the
// whole layer's digest checks out, so a corrupted or truncated download never
// leaves a half-written model behind. It fails if any wanted file is missing
// from the image.
func (c *ociClient) extractFiles(repo, tag, prefix string, want []string, destDir string, progress ProgressFunc, stage string) error {
	token, err := c.token(repo)
	if err != nil {
		return err
	}
	m, err := c.manifest(repo, tag, token)
	if err != nil {
		return err
	}
	if len(m.Manifests) > 0 { // image index: pick the linux/amd64 image
		var digest string
		for _, d := range m.Manifests {
			if d.Platform != nil && d.Platform.OS == "linux" && d.Platform.Architecture == "amd64" {
				digest = d.Digest
				break
			}
		}
		if digest == "" {
			return fmt.Errorf("%s:%s has no linux/amd64 image", repo, tag)
		}
		if m, err = c.manifest(repo, digest, token); err != nil {
			return err
		}
	}
	if len(m.Layers) == 0 {
		return fmt.Errorf("%s:%s has no layers", repo, tag)
	}

	if err := os.MkdirAll(destDir, 0o755); err != nil { //nolint:gosec // standard data directory permissions
		return fmt.Errorf("create %s: %w", destDir, err)
	}
	// Maps each wanted name to itself, so extraction writes paths built from
	// these caller-supplied names, never from the archive's entry names.
	wanted := make(map[string]string, len(want))
	for _, name := range want {
		wanted[name] = name
	}
	found := map[string]bool{}
	for _, layer := range m.Layers {
		names, err := c.extractLayer(repo, layer, token, prefix, wanted, destDir, progress, stage)
		if err != nil {
			return err
		}
		for _, n := range names {
			found[n] = true
		}
	}
	for _, name := range want {
		if !found[name] {
			return fmt.Errorf("%s:%s does not contain %s", repo, tag, path.Join(prefix, name))
		}
	}
	return nil
}

func (c *ociClient) token(repo string) (string, error) {
	u := c.base + "/token?scope=" + url.QueryEscape("repository:"+repo+":pull")
	resp, err := c.http.Get(u) //nolint:gosec // registry URL is a package constant
	if err != nil {
		return "", fmt.Errorf("registry token: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("registry token: HTTP %d", resp.StatusCode)
	}
	var body struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxOCIManifestSize)).Decode(&body); err != nil {
		return "", fmt.Errorf("registry token: %w", err)
	}
	if body.Token == "" {
		return "", errors.New("registry token: empty token")
	}
	return body.Token, nil
}

func (c *ociClient) get(u, token, accept string) (*http.Response, error) {
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	resp, err := c.http.Do(req) //nolint:gosec // registry URL is a package constant
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("GET %s: HTTP %d", u, resp.StatusCode)
	}
	return resp, nil
}

func (c *ociClient) manifest(repo, ref, token string) (*ociManifest, error) {
	accept := strings.Join([]string{mediaOCIIndex, mediaOCIManifest, mediaDockerList, mediaDockerManifest}, ", ")
	resp, err := c.get(c.base+"/v2/"+repo+"/manifests/"+ref, token, accept)
	if err != nil {
		return nil, fmt.Errorf("image manifest: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	var m ociManifest
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxOCIManifestSize)).Decode(&m); err != nil {
		return nil, fmt.Errorf("image manifest: %w", err)
	}
	return &m, nil
}

// extractLayer streams one gzipped tar layer, extracting wanted entries under
// prefix into destDir, and returns the names it extracted.
func (c *ociClient) extractLayer(repo string, layer ociDescriptor, token, prefix string, wanted map[string]string, destDir string, progress ProgressFunc, stage string) (names []string, err error) {
	wantDigest, ok := strings.CutPrefix(layer.Digest, "sha256:")
	if !ok {
		return nil, fmt.Errorf("layer %s: unsupported digest", layer.Digest)
	}
	resp, err := c.get(c.base+"/v2/"+repo+"/blobs/"+layer.Digest, token, "")
	if err != nil {
		return nil, fmt.Errorf("download layer: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	// Temporary files are renamed into place only once the digest matches.
	var tmps []string
	defer func() {
		for _, t := range tmps {
			_ = os.Remove(t) // no-op once renamed
		}
	}()

	hash := sha256.New()
	var downloaded int64
	body := io.TeeReader(&countingReader{r: resp.Body, total: layer.Size, downloaded: &downloaded, progress: progress, stage: stage}, hash)
	gz, err := gzip.NewReader(body)
	if err != nil {
		return nil, fmt.Errorf("layer %s: %w", layer.Digest, err)
	}
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("layer %s: %w", layer.Digest, err)
		}
		entry, ok := strings.CutPrefix(path.Clean(hdr.Name), prefix+"/")
		if !ok || hdr.Typeflag != tar.TypeReg || strings.Contains(entry, "..") {
			continue
		}
		name, ok := wanted[entry]
		if !ok {
			continue
		}
		// name comes from wanted, not from the archive, so it cannot escape destDir.
		tmp := filepath.Join(destDir, name+".tmp")
		tmps = append(tmps, tmp)
		if err := writeLimited(tmp, tr, maxOCIExtractedBytes); err != nil {
			return nil, fmt.Errorf("extract %s: %w", name, err)
		}
		names = append(names, name)
	}
	// Drain what gzip and tar left unread so the digest covers the whole blob.
	if _, err := io.Copy(io.Discard, body); err != nil {
		return nil, fmt.Errorf("layer %s: %w", layer.Digest, err)
	}
	if got := hex.EncodeToString(hash.Sum(nil)); got != wantDigest {
		return nil, fmt.Errorf("layer %s: digest mismatch (got sha256:%s)", layer.Digest, got)
	}
	for _, name := range names {
		if err := os.Rename(filepath.Join(destDir, name+".tmp"), filepath.Join(destDir, name)); err != nil {
			return nil, fmt.Errorf("install %s: %w", name, err)
		}
	}
	return names, nil
}

// writeLimited copies r to a new file at dest, failing if r holds more than
// limit bytes.
func writeLimited(dest string, r io.Reader, limit int64) error {
	f, err := os.Create(dest) //nolint:gosec // dest is built from a fixed file name
	if err != nil {
		return err
	}
	n, err := io.Copy(f, io.LimitReader(r, limit+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if n > limit {
		return fmt.Errorf("larger than %d bytes", limit)
	}
	return nil
}
