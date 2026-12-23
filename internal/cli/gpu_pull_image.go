package cli

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"
)

const (
	imageManifestLimit = 1 << 20
	imageLayerLimit    = 64 << 20
	imageOCI           = "application/vnd.oci.image.manifest.v1+json"
	imageDocker        = "application/vnd.docker.distribution.manifest.v2+json"
)

var imagePathComponent = regexp.MustCompile("^[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*$")

type registryImage struct {
	name, repo, digest string
	registry           imageRegistry
}

func pinnedImage(arg string) (registryImage, bool) {
	path, digest, ok := strings.Cut(arg, "@")
	name, repo, slash := strings.Cut(path, "/")
	registry, known := imageRegistries[name]
	if !ok || !known || !slash || len(path) > 255 || !manifestDigest.MatchString(digest) || !strings.Contains(repo, "/") || bundleSecret([]byte(path)) {
		return registryImage{}, false
	}
	for _, part := range strings.Split(repo, "/") {
		if !imagePathComponent.MatchString(part) {
			return registryImage{}, false
		}
	}
	return registryImage{name, repo, digest, registry}, true
}

type imageBlob struct {
	digest string
	size   int64
}

// Only read descriptors necessary for a bounded, digest-pinned download.
// The existing offline app-v1 verifier separately checks the actual content.
func imageDescriptors(raw []byte) ([]imageBlob, error) {
	invalid := gpuProblem("invalid_image", "select one linux/amd64 OCI or Docker schema 2 manifest with 1 to 4 app-v1 layers, not a multi-platform index", nil)
	var m map[string]any
	if !compareJSON(raw, &m) || m["schemaVersion"] != json.Number("2") {
		return nil, invalid
	}
	for _, k := range []string{"subject", "artifactType", "urls", "data", "manifests"} {
		if _, ok := m[k]; ok {
			return nil, invalid
		}
	}
	layers, ok := m["layers"].([]any)
	if !ok || len(layers) < 1 || len(layers) > 4 {
		return nil, invalid
	}
	config, layer := "application/vnd.oci.image.config.v1+json", "application/vnd.oci.image.layer.v1.tar"
	switch m["mediaType"] {
	case imageOCI:
	case imageDocker:
		config, layer = "application/vnd.docker.container.image.v1+json", "application/vnd.docker.image.rootfs.diff.tar.gzip"
	default:
		return nil, invalid
	}
	blobs := make([]imageBlob, 0, len(layers)+1)
	remaining := int64(imageLayerLimit)
	for i, item := range append([]any{m["config"]}, layers...) {
		desc, _ := item.(map[string]any)
		mime, _ := desc["mediaType"].(string)
		key, _ := desc["digest"].(string)
		size, _ := desc["size"].(json.Number)
		n, err := size.Int64()
		_, urls := desc["urls"]
		_, data := desc["data"]
		if err != nil || n < 1 || urls || data || !manifestDigest.MatchString(key) {
			return nil, invalid
		}
		if i == 0 {
			if mime != config || n > imageManifestLimit {
				return nil, invalid
			}
		} else {
			if n > remaining || mime != layer && (m["mediaType"] != imageOCI || mime != layer+"+gzip") {
				return nil, invalid
			}
			remaining -= n
		}
		blobs = append(blobs, imageBlob{key, n})
	}
	return blobs, nil
}

func (s *registrySession) download(ctx context.Context, dir, digest string) error {
	root := "https://" + s.host + "/v2/" + s.repo + "/"
	raw, err := s.fetch(ctx, root+"manifests/"+digest, s.bearer, imageOCI+", "+imageDocker, imageManifestLimit, false)
	if err != nil {
		return err
	}
	if fmt.Sprintf("sha256:%x", sha256.Sum256(raw)) != digest {
		return registryFailure()
	}
	blobs, err := imageDescriptors(raw)
	if err != nil {
		return err
	}
	folder := filepath.Join(dir, "blobs", "sha256")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return registryOutputError()
	}
	if err := os.WriteFile(filepath.Join(folder, digest[7:]), raw, 0o600); err != nil {
		return registryOutputError()
	}
	for _, blob := range blobs {
		data, err := s.fetch(ctx, root+"blobs/"+blob.digest, s.bearer, "application/octet-stream", blob.size, true)
		if err != nil {
			return err
		}
		if int64(len(data)) != blob.size || fmt.Sprintf("sha256:%x", sha256.Sum256(data)) != blob.digest {
			return registryFailure()
		}
		if err := os.WriteFile(filepath.Join(folder, blob.digest[7:]), data, 0o600); err != nil {
			return registryOutputError()
		}
	}
	return nil
}

func registryOutputError() error {
	return gpuProblem("image_output_failed", "choose a new output directory inside an existing private folder with enough space", nil)
}

func (im registryImage) pull(ctx context.Context, rt http.RoundTripper, out, basic string) (int, error) {
	dir, name := filepath.Split(filepath.Clean(out))
	if dir == "" {
		dir = "."
	}
	temp, err := os.MkdirTemp(dir, ".nan-image-")
	if err != nil {
		return 0, registryOutputError()
	}
	defer func() { _ = os.RemoveAll(temp) }()
	if rt == nil {
		rt = registryTransport()
	}
	session := registrySession{imageRegistry: im.registry, rt: rt, repo: im.repo}
	if err := session.authorize(ctx, basic); err != nil {
		return 0, err
	}
	if err := session.download(ctx, temp, im.digest); err != nil {
		return 0, err
	}
	packet, err := packGPUImage(ctx, temp, im.digest)
	if err != nil {
		return 0, err
	}
	if len(packet) > gpuIsolatedDockerLimit {
		return 0, oversizedDocker()
	}
	// Publish only verified files, never replacing an existing destination.
	parent, err := os.OpenRoot(dir)
	if err != nil {
		return 0, registryOutputError()
	}
	defer func() { _ = parent.Close() }()
	if err := parent.Mkdir(name, 0o700); err != nil {
		return 0, registryOutputError()
	}
	if err := parent.Rename(filepath.Join(filepath.Base(temp), "blobs"), filepath.Join(name, "blobs")); err != nil {
		_ = parent.Remove(name)
		return 0, registryOutputError()
	}
	return len(packet), nil
}

func (g gpuCommands) pullImage(rt http.RoundTripper) *cobra.Command {
	var out, authFile string
	cmd := &cobra.Command{
		Use:   "pull-image REGISTRY/OWNER/IMAGE@sha256:HEX --out NEW_DIR",
		Short: "Fetch and check a pinned Docker Hub, GHCR or Quay image locally",
		Long: `Contact Docker Hub (docker.io), GHCR (ghcr.io) or Quay (quay.io) using
a trusted linux/amd64 manifest digest @sha256:HEX. Use --out NEW_DIR for
a private blobs/sha256 layout. For Docker Hub official images use the
library/ prefix, for example docker.io/library/IMAGE. No tags, indexes, daemon or image execution.
For private pulls, pass --auth-file PATH with mode 0600 and one Docker auths
entry for this registry. No implicit credentials, helpers or proxy settings.

Requires Python 3.10+ and Linux or macOS. Only app-v1 images with an
executable /app/job fit. The packed application must fit within 8 MiB.
Review the source before an isolated quote uploads the packed application
to NaN. This command never contacts NaN, reserves credit or starts a job.`,
		Example:     "  nan gpu jobs pull-image ghcr.io/owner/image@sha256:HEX --out ./layout --json",
		Annotations: map[string]string{"local-only": "true"},
		Args: func(c *cobra.Command, args []string) error {
			if len(args) != 1 {
				return gpuInvalid("provide one pinned registry image")
			}
			if !safeBundlePath(out) || !utf8.ValidString(out) || strings.HasPrefix(out, "-") {
				return gpuInvalid("provide --out NEW_DIR outside credential directories")
			}
			if _, err := os.Lstat(out); !os.IsNotExist(err) {
				return registryOutputError()
			}
			if c.Flags().Changed("auth-file") && authFile == "" {
				return gpuInvalid("provide a private --auth-file path")
			}
			return nil
		},
		RunE: func(c *cobra.Command, args []string) error {
			if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
				return gpuProblem("unsupported_platform", "use Linux or macOS to pull an image", nil)
			}
			im, ok := pinnedImage(args[0])
			if !ok {
				return gpuInvalid("use docker.io, ghcr.io or quay.io with OWNER/IMAGE@sha256: and 64 lowercase hex characters. Official Docker Hub images use docker.io/library/IMAGE")
			}
			var basic string
			if authFile != "" {
				var err error
				basic, err = imageRegistryAuth(authFile, im.name)
				if err != nil {
					return err
				}
			}
			ctx, cancel := context.WithTimeout(c.Context(), 3*time.Minute)
			defer cancel()
			p := g().p
			if !p.JSONMode() {
				_, _ = fmt.Fprintln(p.errOut, "Downloading and verifying the pinned image locally…")
			}
			n, err := im.pull(ctx, rt, out, basic)
			if err != nil {
				return err
			}
			if p.JSONMode() {
				return p.JSON(map[string]any{
					"digest": im.digest, "profile": "app-v1", "platform": "linux/amd64", "packed_bytes": n,
					"layout_written": true, "uploaded": false, "executed": false, "review_required": true,
				})
			}
			p.Success("Saved a private app-v1 layout for linux/amd64 (%d packed bytes).", n)
			p.Line("Manifest   " + im.digest)
			p.Note("No execution or GPU rental. Review the image before requesting an isolated quote, which uploads the packed application.")
			return nil
		},
	}
	cmd.SetFlagErrorFunc(func(_ *cobra.Command, _ error) error {
		return gpuInvalid("check nan gpu jobs pull-image --help for valid flags")
	})
	cmd.Flags().StringVar(&out, "out", "", "required new private directory")
	cmd.Flags().StringVar(&authFile, "auth-file", "", "explicit Docker auth file with mode 0600")
	return cmd
}
