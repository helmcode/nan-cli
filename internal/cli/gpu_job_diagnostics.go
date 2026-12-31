package cli

import (
	"net/http"
	"strings"

	"github.com/helmcode/nan-cli/internal/api"
)

// Only the outer managed job view carries placement diagnostics. Quotes,
// inference deployments and nested job specs must never advertise prices.
func gpuJobViewKey(method, path string) string {
	switch {
	case method == http.MethodPost && path == "/jobs":
		return "deployment"
	case method == http.MethodGet && path == "/jobs":
		return "jobs"
	case method == http.MethodGet && strings.HasPrefix(path, "/jobs/") && validGPUID(strings.TrimPrefix(path, "/jobs/")):
		return "job"
	default:
		return ""
	}
}

func gpuJobPlacement(fields map[string]any) api.GPUJobDiagnostic {
	if _, ok := fields["job"].(map[string]any); !ok {
		return api.GPUJobDiagnostic{}
	}
	if fields["job_state"] != "failed" && fields["status"] != "failed" && fields["status"] != "stopping" {
		return api.GPUJobDiagnostic{}
	}
	return api.GPUJobDetails(fields["failure_reason"], fields["new_hourly_micros"], fields["new_max_cost_micros"])
}

func gpuJobAdvice(d api.GPUJobDiagnostic) string {
	var text string
	switch d.FailureReason {
	case "price_increased":
		text = "The GPU price increased."
		if d.NewHourlyMicros > 0 {
			text += " The latest estimate is " + gpuEUR(d.NewHourlyMicros) + "/hour with a maximum of " + gpuEUR(d.NewMaxCostMicros) + ". These amounts cannot be used to launch a job."
		}
	case "capacity_unavailable":
		text = "The requested GPU capacity is no longer available. This does not confirm a price increase."
	case "quote_terms_changed":
		text = "The terms of the quote changed."
	case "offer_changed":
		text = "The selected GPU offer changed."
	case "startup_budget_exhausted":
		text = "The startup budget ran out before the job was ready."
	case "allocation_rejected_or_unconfirmed":
		text = "The allocation was rejected or could not be confirmed."
	default:
		return ""
	}
	return text + " Check nan gpu jobs ls for any active allocation. Request a new quote and obtain approval before another purchase."
}

func gpuBaselineAdvice(code string) string {
	switch code {
	case "baseline_insufficient_refusals":
		return "Too few original responses were classified as refusals to measure the change. Review the dataset before another quote. No weights were exported."
	case "baseline_truncated":
		return "Too many original replies hit the generation limit. --sequence-length limits input only. Check job.evaluation_max_tokens when available before another paid attempt. No weights were exported."
	}
	return ""
}

func gpuFailureMessage(fields map[string]any, detail api.GPUJobDiagnostic) string {
	job, _ := fields["job"].(map[string]any)
	if fields["job_state"] == "failed" && job["kind"] == "abliterate" {
		code, _ := fields["failure_code"].(string)
		if code == "" {
			code, _ = fields["failure"].(string)
		}
		if msg := gpuBaselineAdvice(code); msg != "" {
			return msg
		}
	}
	return gpuJobAdvice(detail)
}
