package cli

import (
	"context"
	_ "embed"
	"encoding/json"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"
)

//go:embed image_profile.py
var imageProfile string

var manifestDigest = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

func (g gpuCommands) imageCheck() *cobra.Command {
	var digest string
	cmd := &cobra.Command{
		Use:   "check-image DIRECTORY --digest sha256:HEX",
		Short: "Verify an app-v1 image layout locally without extracting or running it",
		Long: `Inspect a private directory of blobs/sha256 files offline with Python 3.10+
on Linux or macOS. Supply an independently trusted linux/amd64 image manifest
digest, not an index digest or a tag. Accepts OCI and Docker schema 2 with
an explicit manifest mediaType and up to four restricted USTAR layers.
Across all layers allow 64 MiB total stored and 64 MiB total unpacked.
Place regular files under app/ with an executable /app/job entrypoint and no
arguments, volumes or exposed ports. No network, upload or GPU rental.
In JSON, hosted_execution describes this local operation only. Capabilities
are never queried by this command (capabilities_checked is false).
A successful check does not establish safety, CUDA compatibility or permission
to run the image. Check nan gpu jobs capabilities before requesting a hosted quote.`,
		Annotations: map[string]string{"local-only": "true"},
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) != 1 || args[0] == "" || !manifestDigest.MatchString(digest) {
				return gpuInvalid("provide a local directory and --digest sha256: followed by 64 lowercase hex characters")
			}
			return nil
		},
		RunE: func(c *cobra.Command, args []string) error {
			if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
				return gpuProblem("unsupported_platform", "use Linux or macOS for the local image check", nil)
			}
			ctx, cancel := context.WithTimeout(c.Context(), 30*time.Second)
			defer cancel()
			if !utf8.ValidString(args[0]) {
				return gpuInvalid("use a UTF-8 directory path")
			}
			raw, err := json.Marshal([]string{args[0], digest})
			if err != nil || len(raw) > 32768 {
				return gpuInvalid("use a shorter local directory path")
			}
			// Keep credentials, image bytes and paths out of arguments and diagnostics.
			check := exec.CommandContext(ctx, "python3", "-I", "-S", "-B", "-c", imageProfile) //nolint:gosec // G204: embedded verifier, only fixed arguments
			// Trusted version manager shims need HOME and PATH. Never inherit tokens.
			check.Env = []string{"LC_ALL=C", "HOME=" + os.Getenv("HOME"), "PATH=" + os.Getenv("PATH")}
			check.Stdin = strings.NewReader(string(raw))
			stdout, err := check.Output()
			if ctx.Err() != nil {
				return gpuProblem("image_check_incomplete", "image check interrupted or timed out", ctx.Err())
			}
			if err != nil || string(stdout) != "verified\n" {
				switch string(stdout) {
				case "layout\n":
					return gpuProblem("invalid_image", "check the manifest digest, metadata and local blobs/sha256 files", nil)
				case "layer\n":
					return gpuProblem("invalid_image_layer", "check layer hashes, sizes and app/ paths in the restricted USTAR format", nil)
				case "profile\n":
					return gpuProblem("invalid_image_profile", "use an executable /app/job entrypoint without arguments, ports or volumes", nil)
				case "platform\n":
					return gpuProblem("invalid_image_platform", "select the linux/amd64 manifest", nil)
				}
				return gpuProblem("python_required", "make a working Python 3.10+ available as python3 on PATH", nil)
			}
			a := g()
			if a.p.JSONMode() {
				return a.p.JSON(map[string]any{"local_only": true, "digest": digest, "profile": "app-v1", "platform": "linux/amd64", "hosted_execution": false, "capabilities_checked": false})
			}
			a.p.Success("Local app-v1 layout verified for linux/amd64. Nothing uploaded, executed or reserved.")
			a.p.Note("Check nan gpu jobs capabilities before requesting a hosted quote. This check cannot establish safety or CUDA compatibility.")
			return nil
		},
	}
	cmd.Flags().StringVar(&digest, "digest", "", "required SHA-256 digest of the image manifest")
	return cmd
}
