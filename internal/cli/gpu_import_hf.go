package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/helmcode/nan-cli/internal/api"
)

type gpuImportOptions struct {
	Repo, Revision, File string
	UseToken, Upload     bool
}

func (g gpuCommands) jobImportHF() *cobra.Command {
	var o gpuImportOptions
	cmd := g.command("import-hf OWNER/DATASET", "Validate a pinned JSONL dataset from Hugging Face", cobra.ExactArgs(1), func(a *app, c *cobra.Command, args []string) error {
		o.Repo = args[0]
		return o.run(a, c, nil)
	})
	cmd.Long = `Check one Hugging Face dataset file by its full commit SHA and relative
JSONL path. The default downloads up to 8 MiB into memory for validation.
Only --upload transfers the selected file to NaN. No code from the repository
runs. No training job or GPU rental starts.

Use --use-hf-token to read HF_TOKEN locally for private or gated repositories.
Obtain access on Hugging Face first. Use a scoped read token. Confirm your
rights to share the dataset with NaN and the rented GPU before uploading.`
	cmd.Example = `  nan gpu jobs import-hf owner/dataset --revision COMMIT_SHA --file train.jsonl --json
  nan gpu jobs import-hf owner/dataset --revision COMMIT_SHA --file train.jsonl --use-hf-token --upload --json`
	cmd.SetFlagErrorFunc(func(_ *cobra.Command, _ error) error {
		return gpuInvalid("check nan gpu jobs import-hf --help for valid flags")
	})
	f := cmd.Flags()
	f.StringVar(&o.Revision, "revision", "", "full 40-character dataset commit SHA")
	f.StringVar(&o.File, "file", "", "relative path to one .jsonl file in the dataset")
	f.BoolVar(&o.UseToken, "use-hf-token", false, "use the local HF_TOKEN for Hugging Face access")
	f.BoolVar(&o.Upload, "upload", false, "allow upload of the validated dataset file to NaN")
	return cmd
}

var (
	importCommit    = regexp.MustCompile(`^[a-f0-9]{40}$`)
	importComponent = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127}$`)
	importToken     = regexp.MustCompile(`^hf_[a-zA-Z0-9]{20,128}$`)
)

func (o gpuImportOptions) validate() error {
	repo, err := gpuModel(o.Repo)
	if err != nil || repo != o.Repo || gpuCredential.MatchString(o.Repo) || strings.Contains(o.Repo, "./") || strings.HasSuffix(repo, ".") {
		return gpuInvalid("provide the exact Hugging Face OWNER/DATASET ID")
	}
	if !importCommit.MatchString(o.Revision) {
		return gpuInvalid("--revision must be a full 40-character commit SHA")
	}
	if !strings.HasSuffix(o.File, ".jsonl") || len(o.File) > 512 || strings.Contains(o.File, "..") || gpuCredential.MatchString(o.File) {
		return gpuInvalid("--file must name one relative .jsonl path")
	}
	for _, part := range strings.Split(o.File, "/") {
		if !importComponent.MatchString(part) || strings.HasSuffix(part, ".") {
			return gpuInvalid("--file contains an unsupported path component")
		}
	}
	return nil
}

func (o gpuImportOptions) run(a *app, c *cobra.Command, rt http.RoundTripper) error {
	o.Revision = strings.ToLower(o.Revision)
	if err := o.validate(); err != nil {
		return err
	}
	token := ""
	if o.UseToken {
		token = strings.TrimSpace(os.Getenv("HF_TOKEN"))
		if !importToken.MatchString(token) {
			return gpuInvalid("set HF_TOKEN locally to a scoped read token for this dataset")
		}
	}
	if rt == nil {
		rt = &http.Transport{MaxResponseHeaderBytes: 64 << 10, DisableCompression: true}
	}
	client := &http.Client{Transport: rt, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(c.Context(), 2*time.Minute)
	defer cancel()
	data, err := o.download(ctx, client, token)
	if err != nil {
		return err
	}
	if err := validateGPUData(data); err != nil {
		return gpuProblem("invalid_dataset", err.Error(), err)
	}
	rows := 0
	for line := range bytes.Lines(data) {
		rows++
		var row map[string]string
		if !compareJSON(line, &row) {
			return gpuProblem("invalid_dataset", fmt.Sprintf("ambiguous JSONL data at line %d", rows), nil)
		}
		for _, value := range row {
			if gpuCredential.MatchString(value) || token != "" && strings.Contains(value, token) {
				return gpuProblem("invalid_dataset", fmt.Sprintf("possible credential in dataset at line %d", rows), nil)
			}
		}
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(data))
	result := map[string]any{"valid": true, "uploaded": o.Upload, "bytes": len(data), "rows": rows, "revision": o.Revision, "sha256": digest}
	if o.Upload {
		id, err := uploadValidatedGPUData(a, c, data)
		if err != nil {
			return err
		}
		result["id"] = id
		if !a.p.JSONMode() {
			a.p.Success("Dataset uploaded, use --data-id %s", id)
			a.p.Note("%d rows · revision %s · SHA-256 %s", rows, o.Revision, digest)
			return nil
		}
	}
	if a.p.JSONMode() {
		return a.p.JSON(result)
	}
	a.p.Success("Validated %d rows (%d bytes) locally. Nothing uploaded.", rows, len(data))
	a.p.Note("Repeat with --upload to send this dataset to NaN.")
	return nil
}

type gpuImportFile struct {
	Name string `json:"rfilename"`
	Size int64  `json:"size"`
	LFS  *struct {
		Size int64  `json:"size"`
		SHA  string `json:"sha256"`
	} `json:"lfs"`
}

const importHub = "https://huggingface.co"

func (o gpuImportOptions) download(ctx context.Context, client *http.Client, token string) ([]byte, error) {
	metadata, err := o.fetch(ctx, client, importHub+"/api/datasets/"+o.Repo+"/revision/"+o.Revision+"?blobs=true", token, api.GPUChunkSize, false)
	if err != nil {
		return nil, err
	}
	var info struct {
		SHA   string          `json:"sha"`
		Files []gpuImportFile `json:"siblings"`
	}
	if json.Unmarshal(metadata, &info) != nil || info.SHA != o.Revision {
		return nil, gpuProblem("hf_revision_unverified", "could not verify dataset revision", nil)
	}
	var file *gpuImportFile
	for i := range info.Files {
		if info.Files[i].Name == o.File {
			if file != nil {
				return nil, gpuProblem("hf_file_unverified", "dataset file path is ambiguous", nil)
			}
			file = &info.Files[i]
		}
	}
	if file == nil || file.Size <= 0 || file.Size > api.GPUChunkSize || file.LFS != nil && (file.LFS.Size != file.Size || len(file.LFS.SHA) != 64) {
		return nil, gpuProblem("hf_file_unverified", "choose a nonempty .jsonl file with verified size up to 8 MiB at this revision", nil)
	}
	data, err := o.fetch(ctx, client, importHub+"/datasets/"+o.Repo+"/resolve/"+o.Revision+"/"+o.File, token, file.Size, true)
	if err != nil {
		return nil, err
	}
	if int64(len(data)) != file.Size || file.LFS != nil && fmt.Sprintf("%x", sha256.Sum256(data)) != file.LFS.SHA {
		return nil, gpuProblem("hf_file_unverified", "downloaded file does not match the pinned dataset metadata", nil)
	}
	return data, nil
}

// Preserve credentials only for the exact same-origin Hub cache path.
// A signed download URL never receives the bearer token or a Referer.
func (o gpuImportOptions) redirect(u *url.URL) (bool, bool) {
	if u.Scheme != "https" || u.User != nil || u.Fragment != "" || u.Opaque != "" {
		return false, false
	}
	switch u.Host {
	case "huggingface.co":
		// The Hub can escape a nested filename as data%2Ftrain.jsonl.
		// Path decodes exactly once, so a double-encoded slash cannot match.
		return u.Path == "/api/resolve-cache/datasets/"+o.Repo+"/"+o.Revision+"/"+o.File, true
	case "cas-bridge.xethub.hf.co", "cdn-lfs.hf.co", "cdn-lfs-us-1.hf.co", "cdn-lfs-eu-1.hf.co", "cdn-lfs.huggingface.co":
		return true, false
	default:
		return false, false
	}
}

func (o gpuImportOptions) fetch(ctx context.Context, client *http.Client, target, token string, limit int64, allowRedirect bool) ([]byte, error) {
	failure := gpuProblem("hf_download_failed", "could not verify the Hugging Face download. Check dataset, file and revision", nil)
	for attempt := 0; attempt < 3; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			return nil, failure
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, failure
		}
		if allowRedirect && resp.StatusCode >= 301 && resp.StatusCode <= 308 {
			next, err := resp.Location()
			_ = resp.Body.Close()
			if err != nil {
				return nil, failure
			}
			allowed, hub := o.redirect(next)
			if !allowed {
				return nil, gpuProblem("hf_redirect_unsupported", "Hugging Face returned an unsupported download location. Check for a CLI update", nil)
			}
			if !hub {
				token = ""
				allowRedirect = false
			}
			target = next.String()
			continue
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode == 401 || resp.StatusCode == 403 || resp.StatusCode == 404 {
			return nil, gpuProblem("hf_access_required", "check dataset, revision and file. For private or gated datasets obtain access and pass --use-hf-token", nil)
		}
		if resp.StatusCode != 200 || resp.ContentLength > limit {
			return nil, failure
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
		if err != nil || int64(len(data)) > limit {
			return nil, failure
		}
		return data, nil
	}
	return nil, failure
}
