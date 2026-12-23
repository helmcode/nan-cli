package cli

import (
	"fmt"
	"strings"
	"testing"
)

func TestGPUTrainingWeightsHint(t *testing.T) {
	for _, kind := range []string{"train", "finetune"} {
		for _, cmd := range []string{"jobs check " + kind + " test/model", "jobs quote " + kind + " test/model --minutes 5 --data-id " + gpuID} {
			t.Run(cmd, func(t *testing.T) {
				human, diag := gpuRefusal(t, cmd+" --json", 422, `{"error":"unsupported_weights","model_issue":"pytorch_only","message":"private","suggested_base_model":"private/repository"}`)
				for _, output := range []string{human, diag} {
					wantAll(t, cmd, output, "PyTorch", "pickle", "Safetensors", "architecture", "check")
					if strings.Contains(output, "shard layout") || strings.Contains(output, "convert") {
						t.Errorf("misleading format guidance %s", output)
					}
				}
				wantAll(t, cmd, diag, `"error":"unsupported_weights"`, `"status":422`, `"model_issue":"pytorch_only"`)
			})
		}
	}
}

func TestGPUTrainingWeightsHintScope(t *testing.T) {
	for _, tc := range []struct {
		cmd, code, issue string
		status           int
	}{
		{"jobs check finetune test/model", "unsupported_weights", "pytorch_only", 409},
		{"jobs check finetune test/model", "unsupported_model", "pytorch_only", 422},
		{"jobs quote train test/model --minutes 5 --data-id " + gpuID, "unsupported_weights", "unknown", 422},
		{"jobs check quantize test/model", "unsupported_weights", "pytorch_only", 422},
		{"jobs quote abliterate test/model --minutes 5 --data-id " + gpuID, "unsupported_weights", "pytorch_only", 422},
		{"check test/model", "unsupported_weights", "pytorch_only", 422},
		{"quote test/model --minutes 5", "unsupported_weights", "pytorch_only", 422},
	} {
		human, diag := gpuRefusal(t, tc.cmd, tc.status, fmt.Sprintf(`{"error":%q,"model_issue":%q,"message":"private"}`, tc.code, tc.issue))
		if strings.Contains(human+diag, "pickle") || strings.Contains(diag, "model_issue") {
			t.Errorf("unrelated %s: %s %s", tc.cmd, human, diag)
		}
	}
}
