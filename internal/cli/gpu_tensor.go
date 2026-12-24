package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

//go:embed tensor_compile.py
var tensorCompiler string

var tensorDiagnostic = regexp.MustCompile(`^(line [0-9]+: )?[A-Za-z0-9 ,._()+*/=-]{1,140}$`)

func compileTensor(ctx context.Context, file string) ([]byte, error) {
	source, err := readGPURegularFile(file, 64<<10)
	if err != nil || len(source) == 0 {
		return nil, gpuProblem("invalid_source", "use a regular Python file of up to 64 KiB", nil)
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// Reject missing, outdated or broken interpreters before sending any source.
	probe := exec.CommandContext(ctx, "python3", "-I", "-S", "-B", "-c", "import sys; sys.exit(sys.version_info < (3, 10))")
	probe.Env = []string{"LC_ALL=C"}
	if err := probe.Run(); err != nil {
		return nil, gpuProblem("python_required", "make a working Python 3.10+ available as python3 on PATH", nil)
	}
	// Only the embedded compiler is executed. Do not pass credentials or the script path.
	cmd := exec.CommandContext(ctx, "python3", "-I", "-S", "-B", "-W", "ignore", "-c", tensorCompiler) //nolint:gosec // G204: arguments are fixed and the compiler is embedded. The source only goes to stdin.
	cmd.Env = probe.Env
	cmd.Stdin = bytes.NewReader(source)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	raw, err := cmd.Output()
	if err != nil {
		message := "cannot compile this script, see nan gpu jobs tensor --help"
		if text := strings.TrimSpace(stderr.String()); tensorDiagnostic.MatchString(text) {
			message = text
		}
		return nil, gpuProblem("invalid_tensor", message, nil)
	}
	if len(raw) == 0 || len(raw) > 256<<10 || raw[0] != '[' || !json.Valid(raw) {
		return nil, gpuProblem("invalid_tensor", "invalid tensor plan", nil)
	}
	return raw, nil
}

func (g gpuCommands) tensorCheck() *cobra.Command {
	return &cobra.Command{
		Use: "check-tensor MAIN.py", Short: "Check a PyTorch calculation locally without uploading or renting",
		Annotations: map[string]string{"local-only": "true"},
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) != 1 {
				return gpuInvalid("provide one Python file")
			}
			return nil
		},
		RunE: func(c *cobra.Command, args []string) error {
			plan, err := compileTensor(c.Context(), args[0])
			if err != nil {
				return err
			}
			var ops []json.RawMessage
			if err := json.Unmarshal(plan, &ops); err != nil {
				return gpuInvalid("invalid tensor plan")
			}
			a := g()
			if a.p.JSONMode() {
				return a.p.JSON(map[string]any{"local_only": true, "operations": len(ops), "plan_bytes": len(plan), "sha256": fmt.Sprintf("%x", sha256.Sum256(plan))})
			}
			a.p.Success("Validated %d operations locally. Nothing uploaded or reserved.", len(ops))
			return nil
		},
	}
}

func (g gpuCommands) tensorQuote() *cobra.Command {
	var q gpuQuote
	var seed int
	cmd := g.command("tensor MAIN.py", "Upload a validated PyTorch calculation and get prices without renting", cobra.ExactArgs(1), func(a *app, c *cobra.Command, args []string) error {
		if *q.Minutes < 5 || *q.Minutes > 120 || seed < 0 || seed > 2147483647 {
			return gpuInvalid("choose 5 to 120 minutes and a seed from 0 to 2147483647")
		}
		plan, err := compileTensor(c.Context(), args[0])
		if err != nil {
			return err
		}
		var data struct{ ID string }
		if err := a.client.GPU(c.Context(), http.MethodPost, "/jobs/data", plan, &data); err != nil {
			return err
		}
		if !validGPUID(data.ID) {
			return errors.New("invalid plan ID returned")
		}
		q.Job = &gpuJobSpec{Kind: "tensor", DataID: data.ID, Steps: 1, Seed: &seed}
		return q.request(c.Context(), a, "/jobs")
	})
	cmd.Long = `Price a managed float32 calculation. Requires Python 3.10+ as python3.
The CLI parses the file without executing it. It uploads the operations and
numeric values. Only use data you may share with a rented GPU. To validate
offline, use nan gpu jobs check-tensor MAIN.py.

Start with import torch, assign 2D tensors and finish with print(result).
Use torch.tensor, rand, randn, ones, zeros, matmul, @, +, -, *, .T,
relu, tanh, sigmoid, square, sum, mean and softmax(dim=-1). Up to 64
operations and 4096 output values. Other imports, loops and arbitrary
Python execution are unavailable. Download report.json in the result tar.

Review the quote, then run nan gpu jobs launch separately with --max-eur.`
	cmd.Example = "  nan gpu jobs tensor main.py --minutes 5 --spot --json"
	q.flags(cmd)
	*q.Minutes = 5
	cmd.Flags().Lookup("minutes").DefValue = "5"
	cmd.Flags().Lookup("minutes").Usage = "maximum service time in minutes (5 to 120)"
	cmd.Flags().IntVar(&seed, "seed", 0, "random seed (0 to 2147483647)")
	return cmd
}
