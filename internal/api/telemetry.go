package api

import (
	"context"
	"net/http"
)

// SendCLITelemetry posts one batch of CLI usage events with the session.
// The batch is built and checked by internal/telemetry; this only carries
// it. Only 202 means the platform took it: anything else comes back as
// *Error with the status, a redirect included (it is not followed, so the
// batch never reached the endpoint), and the caller can tell a batch the
// platform will never take (400, 413) from one worth sending again.
func (c *Client) SendCLITelemetry(ctx context.Context, batch any) error {
	status, err := c.send(ctx, http.MethodPost, "/api/cli/telemetry", batch, nil)
	if err == nil && status != http.StatusAccepted {
		return &Error{Status: status}
	}
	return err
}
