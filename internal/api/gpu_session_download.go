package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
)

var sessionSnapshotHash = regexp.MustCompile(`^[a-f0-9]{64}$`)

// GPUSessionSnapshot pins every retry to the manifest's exact digest.
func (c *Client) GPUSessionSnapshot(ctx context.Context, rental, digest string, size int64, dst io.Writer) error {
	if size <= 0 || size > 128<<20 || !sessionSnapshotHash.MatchString(digest) {
		return ErrInvalidGPUResponse
	}
	prefix := "/machines/sessions/" + url.PathEscape(rental) + "/snapshot/" + digest + "/parts/"
	err := c.downloadMachineParts(ctx, prefix, 0, size, dst)
	var remote *Error
	if errors.As(err, &remote) && (remote.Status == http.StatusNotFound || remote.Status == http.StatusGone) {
		remote.Message = "session snapshot unavailable or replaced. Check nan gpu machines sessions get RENTAL_ID before downloading again"
	}
	return err
}
