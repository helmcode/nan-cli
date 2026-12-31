package cli

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/helmcode/nan-cli/internal/runs"
)

type gpuKey struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Created  string `json:"created_at,omitempty"`
	Endpoint string `json:"endpoint_id,omitempty"`
	Model    string `json:"model,omitempty"`
}

var gpuKeyPattern = regexp.MustCompile(`^ngpu_[0-9a-f]{64}$`)

func (g gpuCommands) keys() *cobra.Command {
	keys := &cobra.Command{Use: "keys", Short: "Manage dedicated inference keys"}
	list := g.command("ls", "List key metadata", cobra.NoArgs, func(a *app, c *cobra.Command, _ []string) error {
		var result struct {
			Keys   []gpuKey `json:"keys"`
			Legacy []gpuKey `json:"legacy_keys"`
			Limit  int      `json:"limit"`
		}
		if err := a.client.GPU(c.Context(), http.MethodGet, "/keys", nil, &result); err != nil {
			return err
		}
		for _, keys := range [][]gpuKey{result.Keys, result.Legacy} {
			for i := range keys {
				k := &keys[i]
				if !validGPUID(k.ID) || k.Endpoint != "" && !validGPUID(k.Endpoint) {
					return errors.New("invalid GPU key metadata")
				}
				k.Name = gpuPublicText("name", k.Name)
				k.Model = gpuPublicText("model", k.Model)
				k.Created = gpuPublicText("created_at", k.Created)
			}
		}
		if a.p.JSONMode() {
			return a.p.JSON(result)
		}
		a.p.Line(fmt.Sprintf("%d of %d account keys", len(result.Keys), result.Limit))
		for _, k := range slices.Concat(result.Keys, result.Legacy) {
			scope := ""
			if k.Endpoint != "" {
				scope = "  legacy --endpoint " + k.Endpoint
			}
			a.p.Line(runs.SanitizeLine(k.ID + "  " + k.Name + "  " + k.Created + scope))
		}
		return nil
	})
	var out string
	create := g.command("create NAME", "Issue a key into a new private file, never stdout", cobra.ExactArgs(1), func(a *app, c *cobra.Command, args []string) error {
		name := strings.TrimSpace(args[0])
		if name == "" || strings.EqualFold(name, "default") || len([]rune(name)) > 48 || name != runs.SanitizeLine(name) || gpuCredential.MatchString(name) {
			return gpuInvalid("choose a key name of 1 to 48 characters other than Default")
		}
		var issued struct {
			ID  string `json:"id"`
			Key string `json:"api_key"`
		}
		err := gpuSave(out, func(f *os.File) error {
			if err := a.client.GPU(c.Context(), http.MethodPost, "/keys", map[string]string{"name": name}, &issued); err != nil {
				if gpuOutcomeUnknown(err) {
					return gpuProblem("key_outcome_unknown", "key creation may have succeeded. Check nan gpu keys ls before retrying", err)
				}
				return err
			}
			if !validGPUID(issued.ID) || !gpuKeyPattern.MatchString(issued.Key) {
				return gpuProblem("key_outcome_unknown", "invalid key response, check nan gpu keys ls", nil)
			}
			_, err := f.WriteString(issued.Key + "\n")
			return err
		})
		if err != nil {
			if validGPUID(issued.ID) {
				hint := "could not save the key, revoke it with nan gpu keys revoke " + issued.ID
				return gpuProblem("key_not_saved", hint, fmt.Errorf("%s: %w", hint, err))
			}
			return err
		}
		if a.p.JSONMode() {
			return a.p.JSON(map[string]string{"id": issued.ID, "name": name})
		}
		a.p.Success("Key %s saved to the requested file", issued.ID)
		return nil
	})
	create.Flags().StringVar(&out, "out", "", "required new private file for the key")
	var endpoint string
	revoke := g.command("revoke KEY_ID", "Revoke a dedicated inference key", gpuIDArg, func(a *app, c *cobra.Command, args []string) error {
		path := "/keys/" + args[0]
		if c.Flags().Changed("endpoint") {
			if !validGPUID(endpoint) {
				return gpuInvalid("invalid legacy endpoint ID")
			}
			path = "/deployments/" + endpoint + path
		}
		return gpuChange(c.Context(), a, http.MethodDelete, path, "key revoked")
	})
	revoke.Flags().StringVar(&endpoint, "endpoint", "", "endpoint ID for a legacy key")
	keys.AddCommand(list, create, revoke)
	return keys
}

// Create the temporary file beside the requested destination before sending
// anything. Link publishes the completed file atomically and never replaces
// a path created while the request was in flight, including a symlink.
func gpuSave(path string, write func(*os.File) error) error {
	return gpuSaveKeep(path, func(f *os.File) (bool, error) { return false, write(f) })
}

// gpuSaveKeep publishes the file even when write returns an error and asks to
// keep it. A long stream that fails halfway must not discard the bytes that
// were already verified.
func gpuSaveKeep(path string, write func(*os.File) (bool, error)) error {
	if path == "" || path == "-" {
		return gpuInvalid("--out must name a new file")
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		return gpuInvalid("--out already exists or is inaccessible")
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".nan-gpu-*")
	if err != nil {
		return fmt.Errorf("cannot create --out: %w", unwrapPath(err))
	}
	defer func() { _ = os.Remove(f.Name()) }()
	keep, err := write(f)
	if closeErr := f.Close(); closeErr != nil {
		// An unflushed file may be truncated, so never publish it.
		if err == nil {
			return closeErr
		}
		return err
	}
	if err != nil && !keep {
		return err
	}
	if linkErr := os.Link(f.Name(), path); linkErr != nil {
		if err != nil {
			return err
		}
		return fmt.Errorf("cannot publish --out, choose an unused path on a filesystem that supports hard links: %w", linkErr)
	}
	return err
}
