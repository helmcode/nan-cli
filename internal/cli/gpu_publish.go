package cli

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

//go:embed gpu_publish.py
var gpuPublishScript string

var (
	publishName         = regexp.MustCompile(`^(?:README\.md|report\.json|(?:adapter_config|tokenizer|config)\.json|adapter_model\.safetensors|model\.gguf|(?:int8|model)(?:-[0-9]{5}-of-[0-9]{5})?\.safetensors(?:\.index\.json)?)$`)
	publishSHA          = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
	errPublishArtifact  = gpuProblem("invalid_artifact", "cannot validate this model archive, check the job result and available disk space", nil)
	publishPollInterval = 15 * time.Second
	publishWaitTimeout  = 3 * time.Hour
	publishSleep        = sleepPublish
)

func sleepPublish(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (g gpuCommands) jobPublish() *cobra.Command {
	var repo string
	var confirm, wait bool
	cmd := g.command("publish JOB_ID", "Publish a completed model job to a new private Hugging Face repository", gpuIDArg, func(a *app, c *cobra.Command, args []string) error {
		id, err := gpuModel(repo)
		if err != nil || id != repo || strings.HasSuffix(repo, ".") || strings.HasSuffix(repo, "-") {
			return gpuInvalid("--private-repo must be OWNER/NEW_NAME in your personal Hugging Face account")
		}
		if !confirm {
			return gpuInvalid("--confirm is required to share this model with Hugging Face. Check rights and keep the new repository private")
		}
		token := strings.TrimSpace(os.Getenv("HF_TOKEN"))
		if token == "" {
			return gpuInvalid("set HF_TOKEN locally to a separate Hugging Face token with private model creation and write access")
		}
		if _, err := exec.LookPath("python3"); err != nil {
			return gpuInvalid("install trusted Python 3.9 or later and huggingface_hub first")
		}
		var sha string
		if wait {
			sha, err = waitPublishModel(c.Context(), a, args[0], repo, token)
		} else {
			sha, err = publishModel(c.Context(), a, args[0], repo, token)
		}
		if err != nil {
			return err
		}
		if a.p.JSONMode() {
			return a.p.JSON(map[string]any{"id": args[0], "repo": repo, "private": true, "sha": sha})
		}
		a.p.Success("Published to private Hugging Face model %s at %s. You control repository visibility.", repo, sha)
		return nil
	})
	cmd.Long = `Publish the final model or LoRA from one completed train, finetune,
quantize or abliterate job. This downloads the result to temporary local
storage, then creates a NEW private model repository in your own account.
Existing repositories are never reused. Reports and datasets stay local.

Use --wait to poll the existing authenticated job until it completes, then
publish automatically. Waiting stops after three hours or when the job
fails, is stopped, aborted or interrupted. Ending the wait does not stop
the rental. Publication is attempted at most once after the job completes.
JSON mode returns only the final result on stdout.

Use a trusted Python 3.9+ environment with a current huggingface_hub
package visible to python3 -I. The helper ignores user-site packages and
proxy environment variables. Set TMPDIR to a volume with enough space
for the archive. Chat templates are not included. Use a separate local
HF_TOKEN with repository creation and write access. Verify you may share
the weights, tokenizer and model configuration, including adapter base
references. You control visibility. Keep the repository private throughout
the transfer and afterwards. Visibility checks cannot prevent concurrent
changes. Interruptions can leave a repository or uploaded files behind.`
	cmd.Flags().StringVar(&repo, "private-repo", "", "new personal Hugging Face model OWNER/NEW_NAME")
	cmd.Flags().BoolVar(&confirm, "confirm", false, "authorize sharing this job's model with Hugging Face in that private repository")
	cmd.Flags().BoolVar(&wait, "wait", false, "wait for the job to complete, then publish automatically")
	return cmd
}

type publishInput struct {
	Token, Repo, Kind, Target, Model string
	CheckBytes                       int64
	Adapter                          bool
	Files                            map[string]string
}

func fetchPublishJob(ctx context.Context, a *app, id string) (gpuViewData, error) {
	var result struct{ Job gpuViewData }
	if err := a.client.GPU(ctx, http.MethodGet, "/jobs/"+id, nil, &result); err != nil {
		return gpuViewData{}, err
	}
	return result.Job, nil
}

func publishJobInfo(row gpuViewData) (publishInput, error) {
	spec := row.Job
	if spec == nil {
		return publishInput{}, gpuInvalid("only completed model jobs can be published")
	}
	info := publishInput{Model: row.Model, Kind: spec.Kind, Adapter: spec.Adapter, Target: spec.Quantization, Files: make(map[string]string)}
	if spec.Adapter && spec.Kind != "abliterate" || info.Target != "" && spec.Kind != "quantize" {
		return publishInput{}, errPublishArtifact
	}
	switch spec.Kind {
	case "train", "finetune", "abliterate":
	case "quantize":
		if info.Target == "" {
			info.Target = "int8"
		}
		if !slices.Contains(strings.Fields(gpuFormats), info.Target) {
			return publishInput{}, errPublishArtifact
		}
	default:
		return publishInput{}, gpuInvalid("only completed model jobs can be published")
	}
	return info, nil
}

func waitPublishModel(ctx context.Context, a *app, id, repo, token string) (string, error) {
	waitCtx, cancel := context.WithTimeout(ctx, publishWaitTimeout)
	defer cancel()
	var lastState string
	for {
		row, err := fetchPublishJob(waitCtx, a, id)
		if err != nil {
			return "", publishWaitError(ctx, waitCtx, err)
		}
		if !strings.EqualFold(row.ID, id) {
			return "", gpuProblem("invalid_job", "job response did not match the requested job. Nothing was published", nil)
		}
		if err := waitCtx.Err(); err != nil {
			return "", publishWaitError(ctx, waitCtx, err)
		}
		// Never echo untrusted state or failure details to an agent or terminal.
		if publishTerminalState(row.JobState) {
			return "", gpuProblem("publication_not_started", "job is "+row.JobState+". Nothing was published", nil)
		}
		if row.JobState == "done" && (row.Status == "ready" || row.Status == "stopping" || row.Status == "stopped") && row.FailureCode == "" && row.Failure == "" {
			return publishCompleted(ctx, a, id, row, repo, token)
		}
		if publishTerminalState(row.Status) {
			return "", gpuProblem("publication_not_started", "rental is "+row.Status+". Nothing was published", nil)
		}
		if (row.Status != "queued" && row.Status != "starting" && row.Status != "ready" && row.Status != "stopping") ||
			(row.JobState != "queued" && row.JobState != "loading" && row.JobState != "running") ||
			row.Failure != "" || row.FailureCode != "" || row.Bytes != 0 {
			return "", gpuProblem("publication_not_started", "unexpected job state. Check the job before trying again", nil)
		}
		if _, err := publishJobInfo(row); err != nil {
			return "", err
		}
		if !a.p.JSONMode() && row.JobState != lastState {
			a.p.Note("Job %s. Waiting for the result. Canceling the wait leaves the rental unchanged.", row.JobState)
			lastState = row.JobState
		}
		if err := publishSleep(waitCtx, publishPollInterval); err != nil {
			return "", publishWaitError(ctx, waitCtx, err)
		}
	}
}

func publishTerminalState(state string) bool {
	switch state {
	case "failed", "stopped", "aborted", "interrupted", "cancelled", "canceled":
		return true
	}
	return false
}

func publishWaitError(ctx, waitCtx context.Context, err error) error {
	if ctx.Err() != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return gpuProblem("publication_not_started", "timed out while waiting for job completion. No repository was created", nil)
		}
		return gpuProblem("publication_not_started", "cancelled while waiting for job completion. No repository was created", nil)
	}
	if errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
		return gpuProblem("publication_not_started", "timed out after 3 hours waiting for job completion. No repository was created", nil)
	}
	return err
}

func publishModel(ctx context.Context, a *app, id, repo, token string) (string, error) {
	row, err := fetchPublishJob(ctx, a, id)
	if err != nil {
		return "", err
	}
	return publishCompleted(ctx, a, id, row, repo, token)
}

func publishCompleted(ctx context.Context, a *app, id string, row gpuViewData, repo, token string) (string, error) {
	if !strings.EqualFold(row.ID, id) || row.JobState != "done" || row.Job == nil || row.Bytes <= 0 || row.Bytes > 64<<30 || row.Bytes%512 != 0 {
		return "", gpuInvalid("choose a completed job with an available model archive")
	}
	info, err := publishJobInfo(row)
	if err != nil {
		return "", err
	}
	info.Token, info.Repo = token, repo
	return publishArtifact(ctx, a, id, row, info)
}

func publishArtifact(ctx context.Context, a *app, id string, row gpuViewData, info publishInput) (string, error) {
	dir, err := os.MkdirTemp("", "nan-publish-*")
	if err != nil {
		return "", errPublishArtifact
	}
	defer func() { _ = os.RemoveAll(dir) }()
	// Validate the local helper and destination before downloading up to 64 GiB.
	probe, cancel := context.WithTimeout(ctx, 30*time.Second)
	_, err = sendModel(probe, dir, publishInput{Token: info.Token, Repo: info.Repo, CheckBytes: row.Bytes})
	cancel()
	if err != nil {
		return "", err
	}
	// Consume the verified download one part at a time. Never extract archive paths.
	r, w := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := a.client.GPUArtifact(ctx, id, row.Bytes, w)
		_ = w.CloseWithError(err)
		done <- err
	}()
	stageErr := stageModel(r, dir, info.Files)
	_ = r.CloseWithError(stageErr)
	downloadErr := <-done
	if ctx.Err() != nil {
		return "", gpuProblem("publication_not_started", "cancelled during download. No repository was created", nil)
	}
	// A rejected archive closes the pipe with errPublishArtifact. The API
	// wraps that same error if it is still writing, even on a healthy network.
	if downloadErr != nil && !errors.Is(downloadErr, errPublishArtifact) {
		return "", gpuProblem("download_failed", "model download failed. Check your NaN session, connection and job availability. No repository was created", nil)
	}
	if stageErr != nil {
		return "", errPublishArtifact
	}
	return sendModel(ctx, dir, info)
}

func stageModel(r io.Reader, dir string, files map[string]string) error {
	// archive/tar also accepts EOF without the two terminating zero blocks.
	// Count bytes consumed by Next so truncated exports fail closed.
	bounded := &io.LimitedReader{R: r, N: 64 << 30}
	reader := tar.NewReader(bounded)
	for {
		before := bounded.N
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			if before-bounded.N < 1024 {
				return errPublishArtifact
			}
			break
		}
		if err != nil || len(files) >= 256 || header.Typeflag != tar.TypeReg || header.Linkname != "" || header.Size < 1 || header.Size > bounded.N || !publishName.MatchString(header.Name) {
			return errPublishArtifact
		}
		for key := range header.PAXRecords {
			if key != "size" {
				return errPublishArtifact
			}
		}
		// Bound metadata before reading it into memory in the helper.
		if strings.HasSuffix(header.Name, ".json") && header.Size > 128<<20 || header.Name == "report.json" && header.Size > 1<<20 {
			return errPublishArtifact
		}
		file, err := os.OpenFile(filepath.Join(dir, header.Name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // Flat allowlisted names only, in a new private directory.
		if err != nil {
			return errPublishArtifact
		}
		digest := sha256.New()
		n, copyErr := io.CopyN(io.MultiWriter(file, digest), reader, header.Size)
		closeErr := file.Close()
		if copyErr != nil || closeErr != nil || n != header.Size {
			return errPublishArtifact
		}
		files[header.Name] = hex.EncodeToString(digest.Sum(nil))
	}
	// Reject concatenated archives and unexpected bytes after the tar terminator.
	padding, err := io.ReadAll(io.LimitReader(r, 10241))
	if err != nil || len(padding) > 10240 || len(bytes.Trim(padding, "\x00")) != 0 || files["report.json"] == "" {
		return errPublishArtifact
	}
	return nil
}

func sendModel(ctx context.Context, dir string, info publishInput) (string, error) {
	payload, err := json.Marshal(info)
	if err != nil {
		return "", errPublishArtifact
	}
	// The program is embedded. Only the local helper sees the HF credential,
	// passed via stdin. Never relay SDK output or credentials from the environment.
	cmd := exec.CommandContext(ctx, "python3", "-I", "-c", gpuPublishScript) //nolint:gosec // Fixed interpreter and embedded program.
	cmd.Dir = dir
	cmd.Env = []string{"HOME=" + dir, "HF_HOME=" + filepath.Join(dir, ".hf"), "HF_HUB_DISABLE_TELEMETRY=1", "HF_HUB_DISABLE_PROGRESS_BARS=1"}
	if runtime.GOOS == "windows" {
		cmd.Env = append(cmd.Env, "SystemRoot="+os.Getenv("SystemRoot"), "TEMP="+dir)
	}
	cmd.Stdin = bytes.NewReader(payload)
	var output bytes.Buffer
	cmd.Stdout = &output
	err = cmd.Run()
	if err == nil && info.CheckBytes > 0 && output.String() == "ready" {
		return "", nil
	}
	if err == nil && info.CheckBytes == 0 && publishSHA.MatchString(output.String()) {
		return output.String(), nil
	}
	if cmd.ProcessState == nil {
		if ctx.Err() != nil {
			return "", gpuProblem("publication_not_started", "publication cancelled before starting the local helper", nil)
		}
		return "", gpuProblem("publication_not_started", "could not start the local publication helper. Check your Python 3 installation", nil)
	}
	switch cmd.ProcessState.ExitCode() {
	case 2:
		return "", errPublishArtifact
	case 3:
		return "", gpuInvalid("use trusted Python 3.9 or later with a current huggingface_hub package visible to python3 -I, which ignores --user packages")
	case 4:
		return "", gpuInvalid("check HF_TOKEN write access and use your own Hugging Face username")
	case 5:
		return "", gpuProblem("repository_exists", "this Hugging Face repository already exists. Choose a new name", nil)
	case 6:
		return "", gpuProblem("insufficient_disk_space", "free enough space for the job archive or set TMPDIR to another volume", nil)
	case 7:
		return "", gpuProblem("publication_not_started", "check your connection to Hugging Face and retry account verification", nil)
	case 8:
		return "", gpuProblem("publication_not_created", "Hugging Face rejected the repository request. Check the name and try again. Nothing was uploaded", nil)
	case 9:
		return "", gpuProblem("publication_not_created", "Hugging Face is limiting repository requests. Try again later. Nothing was uploaded", nil)
	default:
		if info.CheckBytes > 0 {
			return "", gpuProblem("publication_not_started", "could not complete Hugging Face checks before downloading. Check your connection and retry", nil)
		}
		return "", gpuProblem("publication_unconfirmed", "could not verify private publication. Check your Hugging Face account and repository visibility immediately before retrying. Files may have transferred", nil)
	}
}
