package cli

import (
	"fmt"
	"net/http"

	"github.com/spf13/cobra"
)

type gpuIncident struct {
	Event        string `json:"event"`
	Workload     string `json:"workload"`
	EndpointID   string `json:"endpoint_id"`
	DeploymentID string `json:"deployment_id"`
	OccurredAt   string `json:"occurred_at"`
}

func (i gpuIncident) valid() bool {
	switch i.Event {
	case "gpu.interrupted", "gpu.recovered", "gpu.service_lost", "gpu.credit_exhausted":
	default:
		return false
	}
	return (i.Workload == "inference" || i.Workload == "http" || i.Workload == "background") && validGPUID(i.EndpointID) && validGPUID(i.DeploymentID) && validRecoveryTime(i.OccurredAt)
}

func (g gpuCommands) incidents() *cobra.Command {
	return g.command("incidents", "Show the latest 100 GPU incidents from the past 30 days", cobra.NoArgs, func(a *app, c *cobra.Command, _ []string) error {
		var result struct {
			Incidents []gpuIncident `json:"incidents"`
		}
		if err := a.client.GPU(c.Context(), http.MethodGet, "/incidents", nil, &result); err != nil {
			return err
		}
		invalid := func() error { return gpuProblem("invalid_response", "could not verify GPU incident history", nil) }
		if result.Incidents == nil || len(result.Incidents) > 100 {
			return invalid()
		}
		for _, i := range result.Incidents {
			if !i.valid() {
				return invalid()
			}
		}
		if a.p.JSONMode() {
			return a.p.JSON(result)
		}
		if len(result.Incidents) == 0 {
			a.p.Note("No recorded GPU incidents in the past 30 days.")
		}
		for _, i := range result.Incidents {
			a.p.Line(fmt.Sprintf("%s  %s  %s  endpoint %s  rental %s", i.OccurredAt, i.Event, i.Workload, i.EndpointID, i.DeploymentID))
		}
		return nil
	})
}
