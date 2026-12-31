package cli

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
)

type quantizeAdapter struct {
	Model    string `json:"model"`
	Revision string `json:"revision"`
	Rank     int    `json:"rank,omitempty"`
}

type gpuJobCheckResult struct {
	LoRA            *quantizeAdapter `json:"lora,omitempty"`
	Revision        string           `json:"revision,omitempty"`
	Eligible        bool             `json:"eligible"`
	Model           string           `json:"model"`
	Job             gpuJobSpec       `json:"job"`
	MinVRAMGB       int              `json:"min_vram_gb"`
	RequiresDataset *bool            `json:"requires_dataset"`
	Restricted      *bool            `json:"restricted"`
}

func (g gpuCommands) jobCheck() *cobra.Command {
	var job gpuJobSpec
	cmd := g.command("check KIND MODEL", "Check model metadata for a job before uploading data or reserving credit", cobra.ExactArgs(2), func(a *app, c *cobra.Command, args []string) error {
		job.Kind = args[0]
		job.LoRAJob = strings.ToLower(job.LoRAJob)
		job.Quantization = strings.ToLower(job.Quantization)
		job.BasePrecision = strings.ToLower(job.BasePrecision)
		if err := job.validateSettings(c, args, true); err != nil {
			return gpuInvalid(err.Error())
		}
		model, err := gpuModel(args[1])
		if err != nil {
			return err
		}
		request := struct {
			Model string     `json:"model"`
			Job   gpuJobSpec `json:"job"`
		}{model, job}
		var result gpuJobCheckResult
		if err := a.client.GPU(c.Context(), http.MethodPost, "/jobs/check", request, &result); err != nil {
			return job.trainingError(err)
		}

		// Bind all returned labels to validated input. The service fills in
		// numeric defaults, but a check never needs dataset or checkpoint IDs.
		if job.Kind == "quantize" && job.Quantization == "" {
			job.Quantization = "int8"
		}
		if !result.Eligible || result.Model != model || result.MinVRAMGB <= 0 ||
			result.RequiresDataset == nil || result.Restricted == nil ||
			result.Job.Kind != job.Kind || result.Job.Quantization != job.Quantization ||
			result.Job.LoRAJob != job.LoRAJob || !result.validAdapter() || !result.Job.validEvaluationBudget() ||
			result.Job.Adapter != job.Adapter || result.Job.BasePrecision != job.BasePrecision ||
			job.Length != 0 && result.Job.Length != job.Length {
			return gpuProblem("invalid_response", "could not verify the GPU job check response", nil)
		}
		result.Job.DataID, result.Job.Resume, result.Job.ResumeFile, result.Job.ResumeFingerprint, result.Job.ResumeStep = "", "", "", "", 0
		if a.p.JSONMode() {
			return a.p.JSON(result)
		}
		a.p.KV([][2]string{
			{"Model", model},
			{"Job", result.Job.label()},
			{"Minimum VRAM", fmt.Sprintf("%d GB", result.MinVRAMGB)},
			{"Dataset required", strconv.FormatBool(*result.RequiresDataset)},
			{"Restricted", strconv.FormatBool(*result.Restricted)},
		})
		if result.LoRA != nil {
			a.p.KV([][2]string{{"Base revision", result.Revision}, {"LoRA revision", result.LoRA.Revision}})
		}
		a.p.Note("Metadata check passed. This does not guarantee successful execution.")
		return nil
	})
	cmd.Long = `Check Hugging Face model metadata for train, finetune, quantize or abliterate.
This check does not upload data, request a quote or reserve a GPU. It cannot
verify dataset quality or guarantee that the job will run.

For automation, check the exit code before reading --json on stdout.
Use requires_dataset to decide whether to prepare a dataset and
min_vram_gb to inspect the estimated minimum GPU memory.`
	cmd.Example = `  nan gpu jobs check train owner/model --sequence-length 512 --json
  nan gpu jobs check finetune owner/model --base-precision nf4 --json
  nan gpu jobs check quantize owner/model --quantization awq --json
  nan gpu jobs check abliterate owner/model --adapter --json`
	flags := cmd.Flags()
	flags.StringVar(&job.LoRAJob, "lora-job", "", quantizeLoRAHelp)
	flags.StringVar(&job.Quantization, "quantization", "", "quantize output (default int8): "+gpuFormats)
	flags.BoolVar(&job.Adapter, "adapter", false, "check a paired attention LoRA for abliterate")
	flags.StringVar(&job.BasePrecision, "base-precision", "", "check QLoRA finetuning with a frozen nf4 base")
	flags.IntVar(&job.Length, "sequence-length", 0, "training or paired prompt length (32 to 2048)")
	return cmd
}

func (r gpuJobCheckResult) validAdapter() bool {
	if r.Job.LoRAJob == "" {
		return r.LoRA == nil && r.Revision == ""
	}
	return *r.Restricted && !*r.RequiresDataset && revision40(r.Revision) && r.LoRA != nil &&
		r.LoRA.Model == gpuJobAdapter+r.Job.LoRAJob && revision40(r.LoRA.Revision) && r.LoRA.Rank >= 0 && r.LoRA.Rank <= 256
}
