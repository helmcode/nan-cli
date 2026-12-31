package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/helmcode/nan-cli/internal/api"
)

const gpuFormats = "int8 nvfp4 fp8 awq gptq gguf-q4_k_m gguf-q5_k_m gguf-q6_k gguf-q8_0 gguf-q4_0 gguf-q5_0 gguf-q3_k_m gguf-q2_k gguf-q4_k_s gguf-q5_k_s"

// Only an omitted field denotes a legacy response. Null and zero are
// invalid even on the typed check path, which bypasses the quote filter.
type gpuEvaluationMax int

func (m *gpuEvaluationMax) UnmarshalJSON(data []byte) error {
	var n int
	if err := json.Unmarshal(data, &n); err != nil || n <= 0 {
		return errors.New("invalid evaluation budget")
	}
	*m = gpuEvaluationMax(n)
	return nil
}

type gpuJobSpec struct {
	EvaluationMax gpuEvaluationMax `json:"evaluation_max_tokens,omitempty"`
	LoRAJob       string           `json:"lora_job,omitempty"`
	// Returned by the service only. The client never chooses a file or hash.
	ResumeStep        int     `json:"resume_step,omitempty"`
	ResumeFile        string  `json:"resume_file,omitempty"`
	ResumeFingerprint string  `json:"resume_fingerprint,omitempty"`
	BasePrecision     string  `json:"base_precision,omitempty"`
	Quantization      string  `json:"quantization,omitempty"`
	Adapter           bool    `json:"adapter,omitempty"`
	Kind              string  `json:"kind"`
	DataID            string  `json:"data_id,omitempty"`
	Resume            string  `json:"resume_from,omitempty"`
	Steps             int     `json:"steps,omitempty"`
	Length            int     `json:"sequence_length,omitempty"`
	Rate              float64 `json:"learning_rate,omitempty"`
	Rank              int     `json:"rank,omitempty"`
	Seed              *int    `json:"seed,omitempty"`
	Diffusion         float64 `json:"diffusion,omitempty"`
}

func (j gpuJobSpec) label() string {
	if j.Kind == "quantize" && j.Quantization != "" {
		if validGPUID(j.LoRAJob) {
			return j.Kind + " " + j.Quantization + " with LoRA job " + j.LoRAJob
		}
		return j.Kind + " " + j.Quantization
	}
	if j.Kind == "abliterate" {
		label := j.Kind
		if j.Adapter {
			label += " LoRA"
		}
		if j.EvaluationMax != 0 {
			label += fmt.Sprintf(" (evaluation up to %d new tokens)", j.EvaluationMax)
		}
		return label
	}
	if j.Kind == "finetune" && j.BasePrecision == "nf4" {
		return "finetune QLoRA (NF4)"
	}
	return j.Kind
}

func (g gpuCommands) jobs() *cobra.Command {
	jobs := &cobra.Command{
		Use:   "jobs",
		Short: "Check capabilities, prepare local files and run managed GPU jobs",
		Example: `  nan gpu jobs upload ./train.jsonl
  nan gpu jobs quote finetune owner/model --minutes 30 --data-id DATA_ID
  nan gpu jobs quote simulation --minutes 5 --steps 100
  nan gpu jobs launch QUOTE_ID --max-eur 1.25
  nan gpu jobs show JOB_ID
  nan gpu jobs download JOB_ID --out result.tar`,
	}
	list := g.command("ls", "List jobs, checkpoints and costs", cobra.NoArgs, func(a *app, c *cobra.Command, _ []string) error {
		return gpuQuery(c.Context(), a, "/jobs", nil)
	})
	show := g.command("show JOB_ID", "Show job progress and artifact availability", gpuIDArg, func(a *app, c *cobra.Command, args []string) error {
		return gpuQuery(c.Context(), a, "/jobs/"+args[0], nil)
	})
	upload := g.command("upload FILE", "Upload JSONL data up to 8 MiB", cobra.ExactArgs(1), gpuUpload)
	upload.Long = `Upload JSONL with one {"text":"..."} per line for train or finetune.
For abliterate use 128 to 512 distinct {"positive":"...","negative":"..."}
pairs. For assistant-only LoRA use the output of prepare-chat. Only upload data you have permission to share with the rented GPU.`
	var out string
	var plan, wait bool
	download := g.command("download JOB_ID", "Save the artifact as a private tar archive without extracting it", gpuIDArg, func(a *app, c *cobra.Command, args []string) error {
		id := args[0]
		if wait && !plan {
			return gpuInvalid("--wait requires --plan")
		}
		if plan {
			if out == "" || out == "-" {
				return gpuInvalid("--out must name a new file")
			}
			if _, err := os.Lstat(out); !os.IsNotExist(err) {
				return gpuInvalid("--out already exists or is inaccessible")
			}
			var err error
			id, err = completedPlanJob(a, c, id, wait, time.Minute)
			if err != nil {
				return err
			}
		}
		var result struct{ Job gpuViewData }
		err := gpuSave(out, func(f *os.File) error {
			if err := a.client.GPU(c.Context(), http.MethodGet, "/jobs/"+id, nil, &result); err != nil {
				return err
			}
			if !strings.EqualFold(result.Job.ID, id) {
				return errors.New("job ID mismatch")
			}
			if result.Job.JobState != "done" {
				return gpuProblem("artifact_not_ready", "artifact not ready, check nan gpu jobs show "+id, nil)
			}
			return a.client.GPUArtifact(c.Context(), id, result.Job.Bytes, f)
		})
		if err != nil {
			return err
		}
		if a.p.JSONMode() {
			return a.p.JSON(map[string]any{"id": id, "artifact_bytes": result.Job.Bytes})
		}
		a.p.Success("Saved %d bytes to the requested file", result.Job.Bytes)
		return nil
	})
	download.Flags().BoolVar(&plan, "plan", false, "use the root job ID and collect only the completed plan's final artifact")
	download.Flags().BoolVar(&wait, "wait", false, "with --plan, check once a minute while active (interrupting this command does not cancel the plan)")
	download.Flags().StringVar(&out, "out", "", "required new file for the tar archive")
	jobs.AddCommand(g.prepareChat(), list, show, upload, g.jobImportHF(), g.jobCheck(), g.jobQuote(), g.launch(true), g.stop(true), download, g.jobPublish(), g.jobCapabilities(), g.imageCheck(), g.pullImage(nil), g.jobPreparePython(), g.jobPrepareHF(nil), g.jobPlan(), g.tensorCheck(), g.tensorQuote(), g.jobIsolated())
	return jobs
}

func (g gpuCommands) jobQuote() *cobra.Command {
	var q gpuQuote
	var job gpuJobSpec
	var seed int
	cmd := g.command("quote KIND [MODEL]", "Price a new job or a checkpoint resume", cobra.RangeArgs(1, 2), func(a *app, c *cobra.Command, args []string) error {
		job.Kind = args[0]
		job.LoRAJob = strings.ToLower(job.LoRAJob)
		if c.Flags().Changed("revision") && (job.Kind != "finetune" || c.Flags().Changed("resume-from") || !importCommit.MatchString(q.Revision)) {
			return gpuInvalid("--revision requires a new finetune job and the full 40-character lowercase commit SHA")
		}
		if (c.Flags().Changed("min-checkpoint-step") || c.Flags().Changed("allow-stale-checkpoint")) && !c.Flags().Changed("resume-from") {
			return gpuInvalid("checkpoint guards require --resume-from JOB_ID")
		}
		if c.Flags().Changed("min-checkpoint-step") && q.MinCheckpointStep <= 0 {
			return gpuInvalid("--min-checkpoint-step requires a positive saved step")
		}
		job.BasePrecision = strings.ToLower(job.BasePrecision)
		job.Quantization = strings.ToLower(job.Quantization)
		if c.Flags().Changed("seed") {
			job.Seed = &seed
		}
		if err := job.validateSettings(c, args, false); err != nil {
			return gpuInvalid(err.Error())
		}
		if len(args) == 2 {
			model, err := gpuModel(args[1])
			if err != nil {
				return err
			}
			q.Model = model
		}
		q.Job = &job
		err := q.request(c.Context(), a, "/jobs")
		var refusal *api.Error
		if errors.As(err, &refusal) && refusal.GPUCode == "unsupported_weights" {
			refusal.Message = "could not validate the job weights. Check the Safetensors format, file sizes and shard layout. Choose a repository with config.json, a compatible tokenizer.json and one model.safetensors file or a complete set of numbered shards at the repository root"
		}
		return job.trainingError(err)
	})
	cmd.Long = `Choose train, finetune, simulation, quantize or abliterate.
Supply a Hugging Face model except for simulation. Train, finetune and
abliterate also require a dataset ID from nan gpu jobs upload.
For prepared chat data, pass --revision with the same commit used by
prepare-chat and match --sequence-length. Resume uses the original revision.

A GGUF quote can merge your completed finetune adapter with its pinned base.
Use --lora-job JOB_ID and the original base model, then verify both revisions
and restricted sharing before launch.
For local llama.cpp use --quantization gguf-q4_k_m. For ModelOpt
weight-only W4A16_NVFP4, use --quantization nvfp4. Both need compatible
dense floating-point Llama, Mistral, Qwen2 or Qwen3 checkpoints.
Use --quantization fp8 for aligned 128x128 blocks. AWQ and GPTQ also need
--data-id with 8 to 64 distinct text examples for calibration (2 to 256
tokens each, 128 to 4096 total). For QLoRA, add --base-precision nf4 to
finetune on supported dense floating-point weights.
Use --adapter with abliterate for a paired attention LoRA. A quality
check can reject the result after allocation. Charges may still apply.

Inspect nan gpu jobs show JOB_ID before resuming. Keep the same kind and
pass --resume-from JOB_ID --min-checkpoint-step STEP to require a verified
saved step. Only use --allow-stale-checkpoint after reviewing the risk of
paying for repeated work. It never lowers an explicit minimum.
Stopping does not force a new save.
Omit the model, dataset and settings. Review and launch the new quote
separately. Automatic purchases require an explicit plan on the original
running job. See nan gpu jobs plan enable --help.`
	q.flags(cmd)
	flags := cmd.Flags()
	flags.StringVar(&q.Revision, "revision", "", "pin a new finetune job to a full 40-character commit SHA")
	flags.StringVar(&job.BasePrecision, "base-precision", "", "finetune with a frozen NF4 base (QLoRA), converted from floating-point weights")
	flags.StringVar(&job.LoRAJob, "lora-job", "", quantizeLoRAHelp)
	flags.StringVar(&job.Quantization, "quantization", "", "quantize output (default int8): "+gpuFormats)
	flags.BoolVar(&job.Adapter, "adapter", false, "export an attention LoRA from abliterate instead of full weights")
	flags.StringVar(&job.DataID, "data-id", "", "uploaded dataset UUID")
	flags.IntVar(&q.MinCheckpointStep, "min-checkpoint-step", 0, "require a checkpoint at or after this positive step on resume")
	flags.BoolVar(&q.AllowStaleCheckpoint, "allow-stale-checkpoint", false, "accept an old or unverifiable checkpoint for this quote after reviewing possible repeated work")
	flags.StringVar(&job.Resume, "resume-from", "", "job UUID with a saved checkpoint")
	flags.IntVar(&job.Steps, "steps", 0, "number of steps (1 to 10000)")
	flags.IntVar(&job.Length, "sequence-length", 0, "training or paired prompt length (32 to 2048)")
	flags.Float64Var(&job.Rate, "learning-rate", 0, "learning rate (0.0000001 to 0.01)")
	flags.IntVar(&job.Rank, "rank", 0, "LoRA rank (4, 8, 16, 32 or 64)")
	flags.IntVar(&seed, "seed", 0, "random seed (0 to 2147483647)")
	flags.Float64Var(&job.Diffusion, "diffusion", 0, "simulation diffusion (0.000001 to 10000)")
	return cmd
}

func (j gpuJobSpec) trainingError(err error) error {
	var refusal *api.Error
	if errors.As(err, &refusal) && refusal.GPUCode == "architecture_unsupported" && j.Kind == "abliterate" {
		if j.Adapter {
			refusal.Message = "paired LoRA requires a supported chat tokenizer and attention layout. Check the original model architecture and tokenizer before requesting another quote"
		} else {
			refusal.Message = "incompatible architecture or tokenizer. Full export requires a supported non-reasoning Llama or Qwen2 chat model with untied embeddings and the expected chat markers"
		}
	}
	if errors.As(err, &refusal) && refusal.GPUModelIssue == "pytorch_only" {
		if j.Kind == "train" || j.Kind == "finetune" {
			refusal.Message = "only PyTorch .bin weights were found. Managed training skips pickle files. Choose a Safetensors variant from a source you trust and check that its architecture is supported natively"
		} else {
			refusal.GPUModelIssue = ""
		}
	}
	return err
}

func (j gpuJobSpec) validateSettings(c *cobra.Command, args []string, preview bool) error {
	changed := c.Flags().Changed
	switch j.Kind {
	case "train", "finetune", "simulation", "quantize", "abliterate":
	default:
		return errors.New("choose train, finetune, simulation, quantize or abliterate")
	}
	if changed("lora-job") && (j.Kind != "quantize" || !validGPUID(j.LoRAJob) || !strings.HasPrefix(j.Quantization, "gguf-")) {
		return errors.New("--lora-job requires quantize with --quantization gguf-* and a completed NaN finetune job UUID")
	}
	if changed("base-precision") && (j.Kind != "finetune" || j.BasePrecision != "nf4" || changed("resume-from")) {
		return errors.New("--base-precision requires a new finetune job and the value nf4")
	}
	if changed("adapter") && (j.Kind != "abliterate" || changed("resume-from")) {
		return errors.New("--adapter requires a new abliterate job")
	}
	if changed("quantization") && (j.Kind != "quantize" || changed("resume-from") || !slices.Contains(strings.Fields(gpuFormats), j.Quantization)) {
		return errors.New("--quantization requires a new quantize job and one of: " + gpuFormats)
	}
	if changed("resume-from") {
		if !slices.Contains([]string{"train", "finetune", "simulation"}, j.Kind) || !validGPUID(j.Resume) || len(args) != 1 || changed("data-id") || changed("steps") || changed("sequence-length") || changed("learning-rate") || changed("rank") || changed("seed") || changed("diffusion") {
			return errors.New("resume with KIND --resume-from JOB_ID and the rental options only")
		}
		return nil
	}
	training := j.Kind == "train" || j.Kind == "finetune"
	simulation := j.Kind == "simulation"
	calibrated := j.Quantization == "awq" || j.Quantization == "gptq"
	switch {
	case simulation != (len(args) == 1):
		return errors.New("supply a model for all jobs except simulation")
	case !preview && (training || j.Kind == "abliterate" || calibrated) && !validGPUID(j.DataID):
		return errors.New("set --data-id to the UUID returned by nan gpu jobs upload")
	case (simulation || j.Kind == "quantize" && !calibrated) && changed("data-id"):
		return errors.New("this job does not take --data-id")
	case changed("steps") && ((!training && !simulation) || j.Steps < 1 || j.Steps > 10000):
		return errors.New("--steps requires train, finetune or simulation and a value from 1 to 10000")
	case changed("sequence-length") && ((!training && j.Kind != "abliterate") || j.Length < 32 || j.Length > 2048):
		return errors.New("--sequence-length requires train, finetune or abliterate and a value from 32 to 2048")
	case changed("learning-rate") && (!training || !(j.Rate >= 1e-7 && j.Rate <= 0.01)):
		return errors.New("--learning-rate requires train or finetune and a value from 0.0000001 to 0.01")
	case changed("rank") && (j.Kind != "finetune" || j.Rank < 4 || j.Rank > 64 || j.Rank&(j.Rank-1) != 0):
		return errors.New("--rank requires finetune and a value of 4, 8, 16, 32 or 64")
	case j.Seed != nil && (*j.Seed < 0 || *j.Seed > 2147483647):
		return errors.New("set --seed between 0 and 2147483647")
	case changed("diffusion") && (!simulation || !(j.Diffusion >= 1e-6 && j.Diffusion <= 10000)):
		return errors.New("--diffusion requires simulation and a value from 0.000001 to 10000")
	}
	return nil
}

func gpuUpload(a *app, c *cobra.Command, args []string) error {
	f, err := os.Open(args[0]) //nolint:gosec // G304: the member selects the input file
	if err != nil {
		return gpuProblem("dataset_unreadable", "cannot open dataset", fmt.Errorf("cannot open dataset: %w", unwrapPath(err)))
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, api.GPUChunkSize+1))
	if err != nil {
		return gpuProblem("dataset_unreadable", "cannot read dataset", fmt.Errorf("cannot read dataset: %w", unwrapPath(err)))
	}
	if err := validateGPUData(data); err != nil {
		return gpuProblem("invalid_dataset", err.Error(), err)
	}
	id, err := uploadValidatedGPUData(a, c, data)
	if err != nil {
		return err
	}
	if a.p.JSONMode() {
		return a.p.JSON(map[string]string{"id": id})
	}
	a.p.Success("Dataset uploaded, use --data-id %s", id)
	return nil
}

func uploadValidatedGPUData(a *app, c *cobra.Command, data []byte) (string, error) {
	var result struct {
		ID string `json:"id"`
	}
	if err := a.client.GPU(c.Context(), http.MethodPost, "/jobs/data", data, &result); err != nil {
		return "", err
	}
	if !validGPUID(result.ID) {
		return "", errors.New("invalid dataset ID returned")
	}
	return result.ID, nil
}

func validateGPUData(data []byte) error {
	if len(data) > api.GPUChunkSize || len(data) == 0 {
		return errors.New("provide a nonempty JSONL file up to 8 MiB")
	}
	if bytes.HasPrefix(data, []byte("\xef\xbb\xbf")) {
		return errors.New("save the JSONL file as UTF-8 without a BOM")
	}
	first, _, _ := bytes.Cut(data, []byte("\n"))
	var shape map[string]json.RawMessage
	if len(first) <= 65536 && json.Unmarshal(first, &shape) == nil && shape["assistant_spans"] != nil {
		return validatePreparedChat(data)
	}
	var columns, line int
	prompts := make(map[string]bool)
	for b := range bytes.Lines(data) {
		line++
		var row map[string]string
		if len(b) > 65536 || !utf8.Valid(b) || json.Unmarshal(b, &row) != nil || (columns != 0 && columns != len(row)) {
			return fmt.Errorf("invalid JSONL at line %d, use matching rows of up to 64 KiB including the newline", line)
		}
		columns = len(row)
		switch {
		case columns == 1 && strings.TrimSpace(row["text"]) != "":
			if line > 100000 {
				return errors.New("upload at most 100000 text samples")
			}
		case columns == 2 && strings.TrimSpace(row["positive"]) != "" && strings.TrimSpace(row["negative"]) != "":
			if line > 512 {
				return errors.New("upload at most 512 pairs")
			}
			for _, key := range []string{"positive", "negative"} {
				prompt := strings.TrimSpace(row[key])
				if prompts[prompt] {
					return fmt.Errorf("use unique positive and negative prompts at line %d", line)
				}
				prompts[prompt] = true
			}
		default:
			return fmt.Errorf("invalid dataset at line %d, use text or positive and negative strings", line)
		}
	}
	if columns == 2 && line < 128 {
		return errors.New("provide at least 128 distinct pairs")
	}
	return nil
}

const quantizeLoRAHelp = "merge a completed NaN finetune job UUID into its base before GGUF quantization"

func (q gpuQuote) matchesQuantizeAdapter(offer, first gpuViewData) bool {
	id := q.Job.LoRAJob
	if id == "" {
		return (offer.Job == nil || offer.Job.LoRAJob == "") && (q.Job.Kind != "quantize" || len(offer.LoRA) == 0 || string(offer.LoRA) == "null")
	}
	var adapter struct{ Model string }
	return offer.Job != nil && offer.Job.Kind == "quantize" && offer.Job.Quantization == q.Job.Quantization && offer.Job.LoRAJob == id &&
		offer.Restricted && strings.EqualFold(offer.Model, q.Model) && revision40(offer.Revision) && offer.Revision == first.Revision &&
		json.Unmarshal(offer.LoRA, &adapter) == nil && adapter.Model == gpuJobAdapter+id && offer.jobRevision() != "" && offer.jobRevision() == first.jobRevision()
}

func (j gpuJobSpec) validEvaluationBudget() bool {
	// Older servers omit this field. A supplied budget must match the output mode.
	if j.EvaluationMax == 0 {
		return true
	}
	return j.Kind == "abliterate" && (j.Adapter && j.EvaluationMax == 256 || !j.Adapter && j.EvaluationMax == 96)
}
