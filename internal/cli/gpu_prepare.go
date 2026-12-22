package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

const (
	gpuPrepareSourceLimit = 256 << 10
	gpuPrepareInputLimit  = 1 << 20
	gpuPrepareBundleLimit = 2 << 20
)

type gpuPrepareBundle struct {
	Version  int    `json:"version"`
	Source   string `json:"source"`
	InputB64 string `json:"input_b64"`
}

type gpuPrepareResult struct {
	LocalOnly   bool   `json:"local_only"`
	SHA256      string `json:"sha256"`
	SourceBytes int    `json:"source_bytes"`
	InputBytes  int    `json:"input_bytes"`
	OutputBytes int    `json:"output_bytes"`
}

// LocalOnly commands skip session access, update checks and telemetry.
func LocalOnly(cmd *cobra.Command) bool {
	return cmd != nil && cmd.Annotations["local-only"] == "true"
}

func (g gpuCommands) jobPreparePython() *cobra.Command {
	var input, out string
	cmd := &cobra.Command{
		Use:         "prepare-python MAIN.py",
		Annotations: map[string]string{"local-only": "true"},
		Short:       "Prepare a local-only Python bundle without upload or rental",
		Long: `Prepare a local-only JSON bundle from MAIN.py and an optional binary
input file. The bundle is written as a new private file. This command never
loads or runs Python, never uploads code, never sends API requests and never
starts a GPU rental. Check nan gpu jobs capabilities before requesting a hosted quote.`,
		Example: "  nan gpu jobs prepare-python MAIN.py --input input.bin --out bundle.json --json",
		Args: func(c *cobra.Command, args []string) error {
			var missing error
			c.Flags().Visit(func(f *pflag.Flag) {
				if f.NoOptDefVal == "" && strings.HasPrefix(f.Value.String(), "-") {
					missing = gpuInvalid("--" + f.Name + " requires a value")
				}
			})
			if missing != nil {
				return missing
			}
			if len(args) != 1 {
				return gpuInvalid("provide one Python source file and --out NEW_FILE")
			}
			return nil
		},
		RunE: func(c *cobra.Command, args []string) error {
			if out == "" {
				return gpuInvalid("--out must name a new file")
			}
			if c.Flags().Changed("input") && input == "" {
				return gpuInvalid("--input must name a file")
			}
			source, err := readGPURegularFile(args[0], gpuPrepareSourceLimit)
			if err != nil || len(source) == 0 || bytes.IndexByte(source, 0) >= 0 || !utf8.Valid(source) {
				return gpuProblem("invalid_source", "MAIN.py must be a nonempty regular UTF-8 file without NUL up to 256 KiB", nil)
			}
			var data []byte
			if c.Flags().Changed("input") {
				data, err = readGPURegularFile(input, gpuPrepareInputLimit)
				if err != nil {
					return gpuProblem("invalid_input", "--input must be a regular file up to 1 MiB", nil)
				}
			}
			payload, err := encodeGPUPythonBundle(source, data)
			if err != nil {
				return err
			}
			if err := saveGPUPythonBundle(out, payload); err != nil {
				return err
			}
			digest := sha256.Sum256(payload)
			result := gpuPrepareResult{
				LocalOnly:   true,
				SHA256:      hex.EncodeToString(digest[:]),
				SourceBytes: len(source),
				InputBytes:  len(data),
				OutputBytes: len(payload),
			}
			a := g()
			if a.p.JSONMode() {
				return a.p.JSON(result)
			}
			a.p.Success("Prepared a local Python bundle of %d bytes, SHA-256 %s, source %d bytes, input %d bytes", result.OutputBytes, result.SHA256, result.SourceBytes, result.InputBytes)
			a.p.Note("No upload, no rental. Check nan gpu jobs capabilities before requesting a hosted quote.")
			return nil
		},
	}
	cmd.Flags().StringVar(&input, "input", "", "optional binary input file up to 1 MiB")
	cmd.Flags().StringVar(&out, "out", "", "required new private file for the local bundle")
	return cmd
}

func encodeGPUPythonBundle(source, data []byte) ([]byte, error) {
	payload, err := json.Marshal(gpuPrepareBundle{
		Version:  1,
		Source:   string(source),
		InputB64: base64.StdEncoding.EncodeToString(data),
	})
	if err != nil || len(payload) > gpuPrepareBundleLimit {
		return nil, gpuProblem("bundle_too_large", "prepared bundle would exceed 2 MiB", nil)
	}
	return payload, nil
}

func saveGPUPythonBundle(out string, payload []byte) error {
	if err := gpuSave(out, func(f *os.File) error {
		if err := f.Chmod(0o600); err != nil {
			return gpuProblem("prepare_write_failed", "could not write --out as a new private file", nil)
		}
		if _, err := f.Write(payload); err != nil {
			return gpuProblem("prepare_write_failed", "could not write --out as a new private file", nil)
		}
		return nil
	}); err != nil {
		var local *gpuReportedError
		if errors.As(err, &local) {
			return local
		}
		return gpuProblem("prepare_write_failed", "could not write --out as a new private file", nil)
	}
	return nil
}

func readGPURegularFile(path string, limit int) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	f, err := os.Open(path) //nolint:gosec // G304: the member selects the local input file.
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	opened, err := f.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return nil, errors.New("not a regular file")
	}
	if opened.Size() > int64(limit) {
		return nil, errors.New("file too large")
	}
	data, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > limit {
		return nil, errors.New("file too large")
	}
	return data, nil
}
