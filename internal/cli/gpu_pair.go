package cli

import (
	"crypto/rand"
	"fmt"
	"net/http"
	"strings"
)

func newComparisonID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func revision40(value string) bool { return len(value) == 40 && publishSHA.MatchString(value) }

type pairProof struct {
	RentalID        string `json:"rental_id"`
	Engine          string `json:"engine"`
	Variant         string `json:"variant"`
	BaseRevision    string `json:"base_revision"`
	AdapterRevision string `json:"adapter_revision,omitempty"`
	ExecutionID     string `json:"execution_id"`
}

// Only export the reviewed fields. Duplicate headers are ambiguous even
// when their first values match the requested arm.
func pairHeaders(h http.Header, base bool) *pairProof {
	one := func(name string) string {
		values := h.Values("X-NaN-" + name)
		if len(values) != 1 {
			return ""
		}
		return values[0]
	}
	p := pairProof{
		RentalID: strings.ToLower(one("Rental-ID")), ExecutionID: strings.ToLower(one("Execution-ID")),
		Engine: one("Engine"), Variant: one("Variant"), BaseRevision: one("Model-Revision"), AdapterRevision: one("Adapter-Revision"),
	}
	if !validGPUID(p.RentalID) || !validGPUID(p.ExecutionID) || p.Engine != "vllm" || !revision40(p.BaseRevision) {
		return nil
	}
	if base {
		if p.Variant != "base" || len(h.Values("X-NaN-Adapter-Revision")) != 0 {
			return nil
		}
	} else if p.Variant != "adapter" || !revision40(p.AdapterRevision) {
		return nil
	}
	return &p
}

type pairTracker struct {
	rental, revision, adapter string
	seen                      map[string]bool
}

func (t *pairTracker) accept(r compareResult, arm *compareArm, summary *compareSummary) error {
	failure := func(code, hint string) error {
		msg := fmt.Sprintf("comparison %s, row %d. %s", summary.ComparisonID, summary.Cases+1, hint)
		return gpuProblem(code, msg, nil)
	}
	// Preserve a verified prefix, but never score the failed response or
	// continue dispatching. Conflicting identity evidence still invalidates the run.
	if r.HTTP == http.StatusBadRequest || r.Status == "response_unreadable" {
		if summary.ValidPairs > 0 {
			summary.StopReason = "request_rejected"
			if r.Status == "response_unreadable" {
				summary.StopReason = r.Status
			}
			return nil
		}
		if r.Status == "response_unreadable" {
			return failure("comparison_response_unreadable", "could not read the full response. Check the rental before retrying")
		}
		return failure("comparison_incompatible", "check the messages and use a ready single-GPU vLLM LoRA endpoint with prefix caching disabled")
	}
	if r.HTTP != http.StatusOK {
		return nil
	}
	p := r.Evidence
	if p == nil || t.seen[p.ExecutionID] || t.rental != "" && (p.RentalID != t.rental || p.BaseRevision != t.revision) || p.Variant == "adapter" && t.adapter != "" && p.AdapterRevision != t.adapter {
		return failure("comparison_evidence_mismatch", "could not verify paired responses on one rental and revision. Check the endpoint before retrying")
	}
	t.seen[p.ExecutionID] = true
	t.rental, t.revision = p.RentalID, p.BaseRevision
	if p.Variant == "adapter" {
		t.adapter = p.AdapterRevision
	}
	arm.Evidence = compareEvidence{EffectiveParameters: pairedSettings(), RentalID: p.RentalID, BaseRevision: &p.BaseRevision, AdapterRevision: p.AdapterRevision, Engine: p.Engine, Variant: p.Variant}
	return nil
}

func pairedSettings() *string { s := "gpu_count=1,enable_prefix_caching=false"; return &s }
