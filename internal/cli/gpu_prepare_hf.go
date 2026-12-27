package cli

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/spf13/cobra"
)

func (g gpuCommands) jobPrepareHF(rt http.RoundTripper) *cobra.Command {
	var source gpuHubFile
	var input, out string
	cmd := &cobra.Command{
		Use:   "prepare-hf OWNER/REPO",
		Short: "Preview or package one pinned Hugging Face Python script locally",
		Long: `Download one Python script from Hugging Face for an isolated job.
Preview its byte counts and SHA-256 digests. Only --out writes a bundle.
No code runs. No NaN sign-in, upload or GPU rental occurs. For gated or
private repositories, obtain access and opt in with --use-hf-token to read
HF_TOKEN locally. Keep credentials out of the source and input.

Use one self-contained UTF-8 .py file up to 256 KiB and optional local input
up to 1 MiB. The encoded bundle must fit within 2 MiB. Other repository
files and dependencies are not included. Hosted Python has PyTorch and CUDA
and no outbound network access. The default one-shot job runs for up to
70 seconds. See isolated quote --help for longer programs. This command
cannot verify compatibility.

Review the pinned source and the input before authorizing an isolated quote.
A quote uploads the entire bundle. Starting a rental is a separate action.`,
		Example: `  nan gpu jobs prepare-hf owner/model --revision COMMIT_SHA --file jobs/run.py --json
  nan gpu jobs prepare-hf owner/demo --repo-type space --revision COMMIT_SHA --file job.py --input input.bin --out bundle.json --json`,
		Annotations: map[string]string{"local-only": "true"},
		Args: func(c *cobra.Command, args []string) error {
			if len(args) != 1 {
				return gpuInvalid("provide one Hugging Face OWNER/REPO ID")
			}
			if c.Flags().Changed("input") && !safeBundlePath(input) || c.Flags().Changed("out") && !safeBundlePath(out) {
				return gpuInvalid("use ordinary local files for --input and --out, outside credential directories")
			}
			if out != "" {
				if _, err := os.Lstat(out); !os.IsNotExist(err) {
					return gpuInvalid("--out must be a new private file")
				}
			}
			return nil
		},
		RunE: func(c *cobra.Command, args []string) error {
			source.Repo = args[0]
			source.Revision = strings.ToLower(source.Revision)
			if sensitiveBundlePath(source.File) || sensitiveBundlePath(source.Repo) {
				return gpuInvalid("choose an ordinary .py path without credential names")
			}
			var data []byte
			if input != "" {
				var err error
				data, err = readGPURegularFile(input, gpuPrepareInputLimit)
				if err != nil {
					return gpuProblem("invalid_input", "--input must be a regular local file up to 1 MiB", nil)
				}
				if bundleSecret(data) {
					return gpuProblem("sensitive_input", "input contains a possible credential. Remove it before preparing a bundle", nil)
				}
			}
			script, err := source.read(c.Context(), rt, ".py", gpuPrepareSourceLimit)
			if err != nil {
				return err
			}
			if len(script) == 0 || bytes.IndexByte(script, 0) >= 0 || !utf8.Valid(script) {
				return gpuProblem("invalid_source", "choose a nonempty UTF-8 Python script without NUL up to 256 KiB", nil)
			}
			if bundleSecret(script) {
				return gpuProblem("sensitive_source", "source contains a possible credential. Review a sanitized copy first", nil)
			}
			if gpuRemoteCode.Match(script) {
				return gpuProblem("remote_code_unsupported", "use a self-contained script with remote code disabled", nil)
			}
			payload, err := encodeGPUPythonBundle(script, data)
			if err != nil {
				return err
			}
			if out != "" {
				if err := saveGPUPythonBundle(out, payload); err != nil {
					return err
				}
			}
			scriptHash := fmt.Sprintf("%x", sha256.Sum256(script))
			bundleHash := fmt.Sprintf("%x", sha256.Sum256(payload))
			p := g().p
			if p.JSONMode() {
				return p.JSON(map[string]any{
					"repo_type": source.RepoType, "revision": source.Revision,
					"source_sha256": scriptHash, "source_bytes": len(script), "input_bytes": len(data),
					"sha256": bundleHash, "output_bytes": len(payload), "bundle_written": out != "",
					"executed": false, "uploaded": false, "review_required": true,
				})
			}
			if out != "" {
				p.Success("Saved a private Python bundle locally.")
			} else {
				p.Line("Preview only. Use --out NEW_FILE to save this bundle.")
			}
			p.Line(fmt.Sprintf("Source   %d bytes   SHA-256 %s", len(script), scriptHash))
			p.Line(fmt.Sprintf("Bundle   %d bytes   SHA-256 %s", len(payload), bundleHash))
			p.Note("No execution, upload or rental. Review the pinned source and input before an isolated quote uploads them.")
			return nil
		},
	}
	cmd.SetFlagErrorFunc(func(_ *cobra.Command, _ error) error {
		return gpuInvalid("check nan gpu jobs prepare-hf --help for valid flags")
	})
	f := cmd.Flags()
	f.StringVar(&source.RepoType, "repo-type", "model", "Hugging Face repository type (model, dataset or space)")
	f.StringVar(&source.Revision, "revision", "", "full 40-character repository commit SHA")
	f.StringVar(&source.File, "file", "", "relative path to one Python script in the repository")
	f.BoolVar(&source.UseToken, "use-hf-token", false, "use the local HF_TOKEN only for Hugging Face access")
	f.StringVar(&input, "input", "", "optional local input up to 1 MiB")
	f.StringVar(&out, "out", "", "save the bundle to a new private file instead of previewing")
	return cmd
}

// Defense in depth for accidental disclosure. These checks cannot establish
// that arbitrary source or binary data is safe to share.
var (
	gpuSecretPath = regexp.MustCompile(`(?i)(?:^|[/_.-])(?:ssh|gnupg|aws|kube|netrc|env|secrets?|credentials?|passwords?|passwd|shadow|token|api[_-]?key|id_rsa|id_ed25519|id_ecdsa)(?:[/_.-]|$)|\.(?:key|pem|p12|pfx|kdbx|jks|gpg)$`)
	gpuSecretData = regexp.MustCompile(`(?i)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----|(?:hf_|ngpu_|rpa_|github_pat_|gh[pousr]_)[a-z0-9_-]{16,}|(?:AKIA|ASIA)[A-Z0-9]{16}|(?:token|secret|password|passwd|api[_-]?key|access[_-]?key)["']?\s*[:=]\s*[rubf]*["'][^"'\r\n]+`)
	gpuRemoteCode = regexp.MustCompile(`(?i)trust_remote_code["']?\s*[:=]\s*(?:true|1)\b`)
)

func bundleSecret(data []byte) bool {
	return gpuCredential.Match(data) || gpuSecretData.Match(data)
}

func sensitiveBundlePath(path string) bool {
	return strings.Contains(path, "://") || bundleSecret([]byte(path)) || gpuSecretPath.MatchString(filepath.ToSlash(path))
}

func safeBundlePath(path string) bool {
	if path == "" || strings.HasPrefix(path, "-") || sensitiveBundlePath(path) {
		return false
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return false
	}
	canonical, err := filepath.Abs(parent)
	return err == nil && !sensitiveBundlePath(canonical)
}
