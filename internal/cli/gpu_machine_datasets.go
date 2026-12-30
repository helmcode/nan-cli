package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/helmcode/nan-cli/internal/api"
)

const machineDatasetPath = machinePath + "/datasets"

// A dataset is immutable once finished and expires seven days after the
// upload completes. Rentals stage it read-only, so one upload can feed many
// xlarge-v1 quotes.
type machineDataset struct {
	ID        string `json:"id"`
	SHA256    string `json:"sha256"`
	Bytes     int64  `json:"bytes"`
	Uploaded  int64  `json:"uploaded_bytes"`
	Complete  bool   `json:"complete"`
	ExpiresAt string `json:"expires_at,omitempty"`
}

func machineDatasetError() error {
	return gpuProblem("invalid_dataset", "use one regular file from 1 byte to 8 GiB, or pack a directory with nan gpu machines datasets pack", nil)
}

func (d machineDataset) valid() bool {
	return validGPUID(d.ID) && gpuIsolatedSHA.MatchString(d.SHA256) &&
		d.Bytes > 0 && d.Bytes <= api.GPUMachineDatasetBytes &&
		d.Uploaded >= 0 && d.Uploaded <= d.Bytes &&
		(d.Uploaded == d.Bytes || !d.Complete && d.Uploaded%api.GPUChunkSize == 0) &&
		(d.ExpiresAt == "" || machineTime(d.ExpiresAt))
}

func (d machineDataset) matches(digest string, size int64) bool {
	return d.valid() && d.SHA256 == digest && d.Bytes == size
}

func machineDatasetList(datasets []machineDataset) ([]machineDataset, error) {
	if len(datasets) > 50 {
		return nil, machineInvalid()
	}
	for _, d := range datasets {
		if !d.valid() {
			return nil, machineInvalid()
		}
	}
	return datasets, nil
}

// Hash the exact bytes that will be uploaded before the first request. A
// mismatch never sends anything, so a typo cannot waste an 8 GiB transfer.
func datasetDigest(f *os.File, size int64) (string, error) {
	h := sha256.New()
	if _, err := io.Copy(h, io.NewSectionReader(f, 0, size)); err != nil {
		return "", machineDatasetError()
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func uploadDataset(ctx context.Context, a *app, f *os.File, size int64, digest string) (machineDataset, error) {
	var d machineDataset
	if err := a.client.GPU(ctx, http.MethodPost, machineDatasetPath, map[string]any{"sha256": digest, "bytes": size, "accept_external": true}, &d); err != nil {
		return d, err
	}
	if !d.matches(digest, size) {
		return d, machineInvalid()
	}
	path := machineDatasetPath + "/" + d.ID
	fail := func(err error) error {
		if !gpuOutcomeUnknown(err) && gpuFailure(err).Status != http.StatusTooManyRequests {
			return err
		}
		return gpuProblem("upload_interrupted", "dataset upload interrupted. Retry the same upload with the same file and --sha256", nil)
	}
	buf := make([]byte, api.GPUChunkSize)
	for d.Uploaded < size {
		part := buf[:min(int64(len(buf)), size-d.Uploaded)]
		if _, err := f.ReadAt(part, d.Uploaded); err != nil {
			return d, fail(err)
		}
		var next machineDataset
		if err := a.client.GPU(ctx, http.MethodPut, path+"/parts/"+strconv.FormatInt(d.Uploaded/api.GPUChunkSize, 10), part, &next); err != nil {
			return d, fail(err)
		}
		if next.ID != d.ID || !next.matches(digest, size) || next.Uploaded != d.Uploaded+int64(len(part)) {
			return d, machineInvalid()
		}
		d = next
	}
	if d.Complete {
		return d, nil
	}
	var final machineDataset
	if err := a.client.GPU(ctx, http.MethodPost, path+"/finish", struct{}{}, &final); err != nil {
		return d, fail(err)
	}
	if final.ID != d.ID || !final.matches(digest, size) || !final.Complete || !machineTime(final.ExpiresAt) {
		return d, machineInvalid()
	}
	return final, nil
}

// A dataset archive written inside the directory it packs would be read back
// as an input and could grow without bound.
func machineOutInside(out, dir string) bool {
	dirAbs, err := filepath.Abs(dir)
	if err != nil {
		return false
	}
	if resolved, err := filepath.EvalSymlinks(dirAbs); err == nil {
		dirAbs = resolved
	}
	outAbs, err := filepath.Abs(out)
	if err != nil {
		return false
	}
	if resolved, err := filepath.EvalSymlinks(filepath.Dir(outAbs)); err == nil {
		outAbs = filepath.Join(resolved, filepath.Base(outAbs))
	}
	rel, err := filepath.Rel(dirAbs, outAbs)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func machineDatasetExpiry(d machineDataset) string {
	if d.ExpiresAt == "" {
		return "not finished"
	}
	return d.ExpiresAt
}

func (g gpuCommands) machineDatasets() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "datasets",
		Short: "Pack, upload, list and delete reusable datasets for xlarge-v1 machines",
		Long: `Reusable datasets let several machines stage the same inputs without
uploading the project twice. Pack a directory, or upload any single file
such as a parquet, npy or tar archive. Uploads are verified locally, sent in
8 MiB parts and kept for seven days after they finish. Quote with
--storage xlarge-v1 --dataset DATASET_ID to stage one; the rental mounts it
read-only at /dataset.bin, outside the project, output and checkpoint limits.
Every command accepts --json. Nothing is rented or executed by these commands.
` + machineWarning,
	}
	cmd.AddCommand(g.datasetPack(), g.datasetUpload(), g.datasetList(), g.datasetGet(), g.datasetRemove())
	return cmd
}

func (g gpuCommands) datasetPack() *cobra.Command {
	var out string
	cmd := &cobra.Command{
		Use: "pack DIRECTORY", Short: "Pack a data directory into a canonical archive offline",
		Long: `Package every regular file in a trusted directory into a canonical USTAR
archive, staged read-only at /dataset.bin by a quote. Unlike a project, the
directory does not need main.py, and its contents are not scanned for
credentials because datasets hold arbitrary binary data. Up to 4,096 regular
files and 8 GiB including archive headers, with ASCII names using letters,
digits, _, . and -, no hidden paths and no links. Choose an output path
outside the source directory. Nothing is uploaded or executed.`,
		Annotations: map[string]string{"local-only": "true"},
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) != 1 || out == "" || strings.HasPrefix(out, "-") {
				return gpuInvalid("provide a data directory and --out NEW.tar outside the directory")
			}
			return nil
		},
		RunE: func(_ *cobra.Command, args []string) error {
			if runtime.GOOS == "windows" {
				return gpuProblem("unsupported_platform", "pack datasets on Linux or macOS", nil)
			}
			info, err := os.Lstat(filepath.Clean(args[0]))
			if err != nil || !info.IsDir() {
				return machineDatasetError()
			}
			if machineOutInside(out, args[0]) {
				return gpuInvalid("output archive path must be outside the source directory")
			}
			root, err := os.OpenRoot(filepath.Clean(args[0]))
			if err != nil {
				return machineDatasetError()
			}
			defer func() { _ = root.Close() }()
			opened, err := root.Stat(".")
			if err != nil || !os.SameFile(info, opened) {
				return machineDatasetError()
			}
			var result machineManifest
			err = gpuSave(out, func(f *os.File) error {
				result, err = packMachineTree(root, f, machinePackOptions{invalid: machineDatasetError(), limit: api.GPUMachineDatasetBytes, explain: true})
				return err
			})
			if err != nil {
				return err
			}
			a := g()
			if a.p.JSONMode() {
				return a.p.JSON(result)
			}
			a.p.Line("Files in this local dataset:")
			for _, name := range result.Files {
				a.p.Line("  " + name)
			}
			a.p.Success("Packed %d bytes, SHA-256 %s", result.Bytes, result.SHA256)
			a.p.Note("Nothing uploaded or executed. The archive was not scanned for credentials. %s", machineWarning)
			return nil
		},
	}
	cmd.Flags().StringVar(&out, "out", "", "a new private archive outside the directory")
	return cmd
}

func (g gpuCommands) datasetUpload() *cobra.Command {
	var digest string
	var accept bool
	cmd := g.command("upload FILE", "Upload a verified dataset without renting a GPU", cobra.ExactArgs(1), func(a *app, c *cobra.Command, args []string) error {
		if !accept || !gpuIsolatedSHA.MatchString(digest) {
			return gpuInvalid("supply --sha256 HEX and --accept-external. " + machineWarning)
		}
		info, err := os.Lstat(args[0])
		if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > api.GPUMachineDatasetBytes {
			return machineDatasetError()
		}
		f, err := os.Open(args[0]) //nolint:gosec // G304: the caller selects a reviewed file.
		if err != nil {
			return machineDatasetError()
		}
		defer func() { _ = f.Close() }()
		opened, err := f.Stat()
		if err != nil || !os.SameFile(info, opened) || opened.Size() != info.Size() {
			return machineDatasetError()
		}
		local, err := datasetDigest(f, info.Size())
		if err != nil {
			return err
		}
		if local != digest {
			return gpuProblem("digest_mismatch", "--sha256 does not match the local file and nothing was uploaded. Check it with shasum -a 256 FILE", nil)
		}
		dataset, err := uploadDataset(c.Context(), a, f, info.Size(), digest)
		if err != nil {
			return err
		}
		if a.p.JSONMode() {
			return a.p.JSON(dataset)
		}
		a.p.Success("Dataset %s uploaded: %s, SHA-256 %s, expires %s", dataset.ID, machineBytes(dataset.Bytes), dataset.SHA256, dataset.ExpiresAt)
		a.p.Note("No rental yet. Quote with nan gpu machines quote PROJECT_ID --storage xlarge-v1 --dataset %s", dataset.ID)
		return nil
	})
	cmd.Flags().StringVar(&digest, "sha256", "", "required lowercase SHA-256 of the file, from shasum -a 256")
	cmd.Flags().BoolVar(&accept, "accept-external", false, "required acknowledgement that an external host can read the data")
	cmd.Long = `Upload one regular file of 1 byte to 8 GiB, or an archive from
nan gpu machines datasets pack. The CLI hashes the file locally, rejects a
mismatching --sha256 before any request, uploads in 8 MiB parts and asks the
server to finish. Finished datasets expire after seven days. The digest and
byte count are re-verified on every reply. ` + machineWarning
	cmd.Example = "  shasum -a 256 data.parquet\n  nan gpu machines datasets upload data.parquet --sha256 SHA256 --accept-external --json"
	return cmd
}

func (g gpuCommands) datasetList() *cobra.Command {
	cmd := g.command("ls", "List reusable datasets that have not expired", cobra.NoArgs, func(a *app, c *cobra.Command, _ []string) error {
		var result struct {
			Datasets []machineDataset `json:"datasets"`
		}
		if err := a.client.GPU(c.Context(), http.MethodGet, machineDatasetPath, nil, &result); err != nil {
			return err
		}
		datasets, err := machineDatasetList(result.Datasets)
		if err != nil {
			return err
		}
		result.Datasets = datasets
		if a.p.JSONMode() {
			return a.p.JSON(result)
		}
		if len(datasets) == 0 {
			a.p.Line("No datasets.")
			return nil
		}
		for _, d := range datasets {
			state := "incomplete"
			if d.Complete {
				state = "complete"
			}
			a.p.Line(fmt.Sprintf("%s  %s  uploaded %s  %s  expires %s", d.ID, machineBytes(d.Bytes), machineBytes(d.Uploaded), state, machineDatasetExpiry(d)))
		}
		a.p.Note("Quote with --storage xlarge-v1 --dataset DATASET_ID to stage one.")
		return nil
	})
	cmd.Long = `List up to 50 unexpired datasets with their size, uploaded byte count,
completion state and expiry. This read-only command uploads nothing and does
not reserve a GPU.`
	cmd.Example = "  nan gpu machines datasets ls --json"
	return cmd
}

func (g gpuCommands) datasetGet() *cobra.Command {
	cmd := g.command("get DATASET_ID", "Show one dataset and its expiry", gpuIDArg, func(a *app, c *cobra.Command, args []string) error {
		var d machineDataset
		if err := a.client.GPU(c.Context(), http.MethodGet, machineDatasetPath+"/"+args[0], nil, &d); err != nil {
			return err
		}
		if !d.valid() || d.ID != args[0] {
			return machineInvalid()
		}
		if a.p.JSONMode() {
			return a.p.JSON(d)
		}
		a.p.Line(fmt.Sprintf("Dataset %s  %s  uploaded %s  complete %t  expires %s", d.ID, machineBytes(d.Bytes), machineBytes(d.Uploaded), d.Complete, machineDatasetExpiry(d)))
		a.p.Line(fmt.Sprintf("SHA-256 %s", d.SHA256))
		return nil
	})
	cmd.Long = `Show one dataset by ID, including its size, uploaded byte count, completion
state and expiry. Only complete datasets can be staged by a quote.`
	cmd.Example = "  nan gpu machines datasets get DATASET_ID --json"
	return cmd
}

func (g gpuCommands) datasetRemove() *cobra.Command {
	cmd := g.command("rm DATASET_ID", "Delete a reusable dataset now", gpuIDArg, func(a *app, c *cobra.Command, args []string) error {
		var result struct {
			OK bool `json:"ok"`
		}
		if err := a.client.GPU(c.Context(), http.MethodDelete, machineDatasetPath+"/"+args[0], nil, &result); err != nil {
			return err
		}
		if !result.OK {
			return machineInvalid()
		}
		if a.p.JSONMode() {
			return a.p.JSON(map[string]any{"id": args[0], "deleted": true})
		}
		a.p.Success("Dataset %s deleted", args[0])
		return nil
	})
	cmd.Long = `Delete one dataset immediately. Deletion is rejected with dataset_in_use (409)
while a live quote or active rental references it; once terminal, deleting
prevents new quotes from using the dataset. Replaying a delete is harmless:
an already missing dataset is reported instead of removing anything else.`
	cmd.Example = "  nan gpu machines datasets rm DATASET_ID --json"
	return cmd
}
