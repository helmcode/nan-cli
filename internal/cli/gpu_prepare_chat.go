package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/helmcode/nan-cli/internal/api"
)

//go:embed prepare_chat.py
var chatScript string

type chatStats struct {
	Train      int    `json:"train_rows"`
	Validation int    `json:"validation_rows"`
	Labels     int    `json:"supervised_tokens"`
	P50        int    `json:"p50_tokens"`
	P95        int    `json:"p95_tokens"`
	Max        int    `json:"max_tokens"`
	Revision   string `json:"tokenizer_revision,omitempty"`
	Path       string `json:"tokenizer_path,omitempty"`
	SHA256     string `json:"tokenizer_sha256,omitempty"`
	Size       int    `json:"tokenizer_bytes,omitempty"`
	Format     string `json:"format,omitempty"`
	IncludeEOS bool   `json:"include_eos,omitempty"`
	Written    bool   `json:"written"`
}

var chatIssue = regexp.MustCompile(`^(messages|length|mask|overlap|duplicate|size) (train|validation) ([1-9][0-9]{0,4})$`)

func prepareConversations(ctx context.Context, tok, train, validation []byte, format string, limit int, includeEOS bool) (s chatStats, data []byte, err error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "python3", "-I", "-B", "-c", chatScript) //nolint:gosec // Fixed embedded helper. No repository code, network or credentials.
	cmd.Env = []string{"TOKENIZERS_PARALLELISM=false", "PATH=" + os.Getenv("PATH"), "SystemRoot=" + os.Getenv("SystemRoot")}
	opts, _ := json.Marshal([]any{format, limit, len(tok), len(train), len(validation), includeEOS})
	cmd.Stdin = io.MultiReader(bytes.NewReader(opts), strings.NewReader("\n"), bytes.NewReader(tok), bytes.NewReader(train), bytes.NewReader(validation))
	result, runErr := cmd.Output()
	header, rows, ok := bytes.Cut(result, []byte("\n"))
	if runErr != nil || !ok || len(rows) == 0 {
		if info := chatIssue.FindSubmatch(header); info != nil {
			return s, nil, gpuProblem("invalid_dataset", fmt.Sprintf("%s row %s failed the %s check. Fix the row and prepare again", info[2], info[3], info[1]), nil)
		}
		if string(header) == "template" {
			return s, nil, gpuInvalid("tokenizer lacks the selected template markers. Use a matching format and revision")
		}
		if string(header) == "rows" {
			return s, nil, gpuInvalid("use 1 to 10000 training and up to 16 validation rows")
		}
		return s, nil, gpuProblem("tokenizer_unavailable", "check tokenizer.json and verify that python3 -I can import tokenizers in a trusted virtual environment. Tested with 0.22.2 on Python 3.10+ and 1.0.1 on Python 3.11+", nil)
	}
	if json.Unmarshal(header, &s) != nil || s.IncludeEOS != includeEOS || s.Train < 1 || s.Labels < 1 || s.Max > limit || validateGPUData(rows) != nil {
		return s, nil, gpuInvalid("invalid prepared dataset. Check the row sizes, masks and splits")
	}
	return s, rows, nil
}

func (g gpuCommands) prepareChat() *cobra.Command {
	var input, valid, format, out string
	var source gpuHubFile
	var limit int
	var includeEOS bool
	cmd := &cobra.Command{
		Use: "prepare-chat OWNER/MODEL", Short: "Check conversations and prepare assistant-only LoRA training locally",
		Long: `Read JSONL rows containing messages with role and content. Use alternating
user and assistant turns. ChatML permits consecutive initial system messages.
Llama 3 permits one initial system message and Gemma permits none.
Use chatml-empty-think only when the serving prompt adds <think></think>
immediately before each answer. Leave that prefix out of assistant content.
By default only answer text is supervised. Use --include-eos to also
supervise each assistant end-of-turn token. The prefix stays excluded.
Choose the exact static layout for your base model. The CLI downloads only
tokenizer.json or, if absent, tokenizer-compat/tokenizer.json at the supplied
commit and runs no Hub templates or code. JSON reports path, revision, size
and SHA-256. Check these against the intended model before training.
Requires tokenizers visible to python3 -I in a trusted virtual environment.
Use tokenizers 0.22.2 with Python 3.10+ or 1.0.1 with Python 3.11+.
No upload or GPU rental. Preview aggregate lengths and mask counts, then
use --out to save private training text and spans. Use the same base
revision and sequence length for finetune. Validation takes up to 16 rows.`,
		Example:     "  nan gpu jobs prepare-chat owner/model --revision SHA --format chatml --input train.jsonl --validation valid.jsonl --out ready.jsonl --json",
		Annotations: map[string]string{"local-only": "true"}, Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			if limit < 32 || limit > 2048 || (format != "chatml" && format != "chatml-empty-think" && format != "llama3" && format != "gemma") {
				return gpuInvalid("choose --format chatml, chatml-empty-think, llama3 or gemma and a sequence length of 32 to 2048")
			}
			train, err := readGPURegularFile(input, api.GPUChunkSize)
			if err != nil || len(train) == 0 {
				return gpuInvalid("use a nonempty --input JSONL file up to 8 MiB")
			}
			var validation []byte
			if valid != "" {
				validation, err = readGPURegularFile(valid, api.GPUChunkSize)
				if err != nil || len(validation) == 0 || len(train)+len(validation) > api.GPUChunkSize {
					return gpuInvalid("use a nonempty validation file and at most 8 MiB combined")
				}
			}
			source.Repo, source.RepoType, source.File = args[0], "model", "tokenizer.json"
			tok, err := source.read(c.Context(), nil, ".json", 128<<20)
			if err != nil {
				return err
			}
			s, data, err := prepareConversations(c.Context(), tok, train, validation, format, limit, includeEOS)
			if err != nil {
				return err
			}
			s.Revision, s.Path, s.Size, s.Format = source.Revision, source.File, len(tok), format
			s.SHA256 = fmt.Sprintf("%x", sha256.Sum256(tok))
			if out != "" {
				if err := gpuSave(out, func(f *os.File) error { _, err := f.Write(data); return err }); err != nil {
					return err
				}
				s.Written = true
			}
			p := g().p
			if p.JSONMode() {
				return p.JSON(s)
			}
			p.Line(fmt.Sprintf("Tokenizer %s · %d bytes · SHA-256 %s", s.Path, s.Size, s.SHA256))
			if s.IncludeEOS {
				p.Line("Supervising assistant end-of-turn tokens.")
			}
			p.Line(fmt.Sprintf("Train %d · validation %d · supervised tokens %d · P50 %d · P95 %d · max %d", s.Train, s.Validation, s.Labels, s.P50, s.P95, s.Max))
			if s.Written {
				p.Line("Saved locally. Upload separately with nan gpu jobs upload.")
			} else {
				p.Line("Preview only. Use --out to save the masked dataset.")
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&source.Revision, "revision", "", "full commit SHA of the tokenizer")
	f.BoolVar(&source.UseToken, "use-hf-token", false, "use a local read token for restricted Hub access")
	f.StringVar(&input, "input", "", "training conversations in JSONL")
	f.StringVar(&valid, "validation", "", "optional held-out conversations in JSONL")
	f.StringVar(&format, "format", "", "chatml, chatml-empty-think, llama3 or gemma")
	f.BoolVar(&includeEOS, "include-eos", false, "supervise the single end-of-turn token after each assistant answer")
	f.IntVar(&limit, "sequence-length", 512, "maximum tokens, no truncation")
	f.StringVar(&out, "out", "", "new local JSONL file")
	return cmd
}

// Validate pre-rendered masks before any upload, including a direct Hub import.
// Offsets count Unicode scalar values, not bytes or UTF-16 code units.
func validatePreparedChat(data []byte) error {
	seen := map[string]bool{}
	prompts := map[string]string{}
	var count, train, validation int
	for line := range bytes.Lines(data) {
		count++
		bad := fmt.Errorf("invalid prepared chat row %d. Check spans, duplicates, size and validation overlap", count)
		var row map[string]json.RawMessage
		if len(line) > 65536 || !compareJSON(line, &row) || len(row) != 3 {
			return bad
		}
		var text, split string
		var spans [][]int
		if json.Unmarshal(row["text"], &text) != nil || strings.ContainsAny(text, "\x00\ufffd") || json.Unmarshal(row["assistant_spans"], &spans) != nil || len(spans) == 0 || len(spans) > 64 || json.Unmarshal(row["split"], &split) != nil {
			return bad
		}
		switch split {
		case "train":
			train++
		case "validation":
			validation++
		default:
			return bad
		}
		if train > 10000 || validation > 16 || seen[strings.TrimSpace(text)] {
			return bad
		}
		seen[strings.TrimSpace(text)] = true
		chars := []rune(text)
		prev := 0
		for _, span := range spans {
			if len(span) != 2 || span[0] <= prev || span[1] <= span[0] || span[1] > len(chars) || strings.TrimSpace(string(chars[prev:span[0]])) == "" || strings.TrimSpace(string(chars[span[0]:span[1]])) == "" {
				return bad
			}
			prev = span[1]
		}
		prompt := strings.TrimSpace(string(chars[:spans[0][0]]))
		if previous, ok := prompts[prompt]; ok && previous != split {
			return bad
		}
		prompts[prompt] = split
	}
	if train == 0 {
		return fmt.Errorf("include training rows before uploading validation data")
	}
	return nil
}
