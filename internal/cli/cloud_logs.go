package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"

	"github.com/helmcode/nan-cli/internal/runs"
)

// App logs arrive one line per message. A workspace sends arbitrary chunks
// including their own line breaks. JSON Lines keeps one record per message.
func cloudLogs(ctx context.Context, a *app, path string) error {
	ctx, cancel := signal.NotifyContext(ctx, os.Interrupt)
	defer cancel()
	enc := json.NewEncoder(a.p.out)
	return a.client.CloudLogs(ctx, path, func(text string) error {
		text = runs.Sanitize(text)
		if a.p.JSONMode() {
			return enc.Encode(struct {
				Message string `json:"message"`
			}{text})
		}
		if strings.HasPrefix(path, "/api/apps/") {
			_, err := fmt.Fprintln(a.p.out, text)
			return err
		}
		_, err := io.WriteString(a.p.out, text)
		return err
	})
}
