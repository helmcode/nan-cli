package cli

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"os"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/spf13/cobra"
)

const isolatedHTTPInputLimit = 256 << 10

var isolatedHTTPPath = regexp.MustCompile(`^/[A-Za-z0-9_/-]{0,511}$`)

type isolatedHTTPRequest struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	Body   string `json:"body_b64"`
}

type isolatedHTTPResponse struct {
	Status int     `json:"status"`
	Body   *string `json:"body_b64"`
}

func (req *isolatedHTTPRequest) prepare(input string, hasInput bool) error {
	if req.Method != http.MethodGet && req.Method != http.MethodPost {
		return gpuInvalid("set --method to GET or POST")
	}
	if !isolatedHTTPPath.MatchString(req.Path) || strings.Contains(req.Path, "//") {
		return gpuInvalid("--path must start with / and contain at most 512 ASCII letters, digits, underscores, hyphens or single slashes")
	}
	if !hasInput {
		return nil
	}
	if req.Method != http.MethodPost {
		return gpuInvalid("--input is only available for POST")
	}
	data, err := readIsolatedFile(input, isolatedHTTPInputLimit)
	if err != nil || !utf8.Valid(data) || !json.Valid(data) {
		return gpuInvalid("--input must name a regular UTF-8 JSON file up to 256 KiB")
	}
	req.Body = base64.StdEncoding.EncodeToString(data)
	return nil
}

func (r isolatedHTTPResponse) decode() ([]byte, bool) {
	if r.Status < 200 || r.Status >= 600 || r.Status/100 == 3 || r.Body == nil || len(*r.Body) > base64.StdEncoding.EncodedLen(gpuIsolatedOutputLimit) {
		return nil, false
	}
	data, err := base64.StdEncoding.DecodeString(*r.Body)
	return data, err == nil && len(data) <= gpuIsolatedOutputLimit && base64.StdEncoding.EncodeToString(data) == *r.Body
}

func isolatedRequestUnknown() error {
	return gpuProblem("request_outcome_unknown", "request outcome unknown. The program may have processed the request. Verify the effect before retrying", nil)
}

func (g gpuCommands) isolatedRequest() *cobra.Command {
	var req isolatedHTTPRequest
	var input, out string
	cmd := g.command("request JOB_ID", "Send one private HTTP request to an isolated program", gpuIDArg, func(a *app, c *cobra.Command, args []string) error {
		if err := req.prepare(input, c.Flags().Changed("input")); err != nil {
			return err
		}
		var reply isolatedHTTPResponse
		var received bool
		var size int
		// Check the destination before sending a potentially state-changing POST.
		err := gpuSave(out, func(f *os.File) error {
			path := gpuIsolatedListPath + "/" + args[0] + "/http"
			if err := a.client.GPU(c.Context(), http.MethodPost, path, req, &reply); err != nil {
				if gpuOutcomeUnknown(err) {
					return isolatedRequestUnknown()
				}
				return gpuIsolatedError(err)
			}
			data, ok := reply.decode()
			if !ok {
				return isolatedRequestUnknown()
			}
			received = true
			size = len(data)
			if err := f.Chmod(0o600); err != nil {
				return err
			}
			_, err := f.Write(data)
			return err
		})
		if err != nil {
			if received {
				return gpuProblem("output_not_saved", "the program responded but the response could not be saved. Check the effect before retrying", nil)
			}
			return err
		}
		if a.p.JSONMode() {
			return a.p.JSON(map[string]any{"id": args[0], "status": reply.Status, "output_bytes": size})
		}
		a.p.Note("HTTP status %d. Saved %d bytes. Treat the response as untrusted.", reply.Status, size)
		return nil
	})
	cmd.Flags().StringVar(&req.Method, "method", "", "required method, GET or POST")
	cmd.Flags().StringVar(&req.Path, "path", "", "required relative path starting with /, up to 512 characters")
	cmd.Flags().StringVar(&input, "input", "", "optional POST body from a UTF-8 JSON file up to 256 KiB")
	cmd.Flags().StringVar(&out, "out", "", "required new private file for the untrusted response")
	cmd.Long = `Call a ready --mode http program on private port 8080 through NaN.
The path allows ASCII letters, digits, underscores, hyphens and single
slashes. POST accepts an optional application/json body up to 256 KiB.
Never upload secrets.

Each API replica allows 36 requests per minute per member, with a burst of 6.
HTTP calls share this limit with quote and start. Each replica also allows
up to 2 concurrent HTTP requests per member.

The CLI makes one request with no redirects or automatic replay. It saves
up to 1 MiB per response to a new private file without printing the body.
Use nan gpu jobs isolated logs JOB_ID --out NEW_FILE for recent stdout.
Check the HTTP status, including 4xx or 5xx, before using the file.
The root job ID (program_id in isolated get) stays stable and routes to
the current HTTP program after replacement. Other job IDs target only that specific rental. Follow
replacement_id with isolated get to inspect individual rentals.
Check GET /health before sending writes. Never replay a POST with an unknown
outcome. Verify its effect first. This command does not stop billing.`
	cmd.Example = `  nan gpu jobs isolated request JOB_ID --method GET --path /health --out health.untrusted
  nan gpu jobs isolated request JOB_ID --method POST --path /predict --input input.json --out result.untrusted`
	return cmd
}
