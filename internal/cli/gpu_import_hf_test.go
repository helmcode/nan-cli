package cli

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/spf13/cobra"

	"github.com/helmcode/nan-cli/internal/api"
)

func TestGPUImportHFCommand(t *testing.T) {
	cmd, _, err := newGPUCmd(nil).Find([]string{"jobs", "import-hf"})
	if err != nil || cmd.Name() != "import-hf" || !strings.Contains(cmd.Long, "HF_TOKEN") || cmd.Flags().Lookup("upload") == nil {
		t.Fatal("missing HF import command help or upload permission")
	}
}

const (
	importRepo = "test/data"
	importRev  = "1234567890abcdef1234567890abcdef12345678"
	importFile = "data/train.jsonl"
	importData = `{"text":"sensitive training example"}` + "\n"
	importURL  = "https://huggingface.co/datasets/" + importRepo + "/resolve/" + importRev + "/" + importFile
	importMeta = "https://huggingface.co/api/datasets/" + importRepo + "/revision/" + importRev + "?blobs=true"
)

func importMetadata(data string) string {
	return fmt.Sprintf(`{"sha":"%s","siblings":[{"rfilename":"train.py","size":10},{"rfilename":"%s","size":%d,"lfs":{"sha256":"%x","size":%d}}]}`, importRev, importFile, len(data), sha256.Sum256([]byte(data)), len(data))
}

func importTestRun(t *testing.T, opts gpuImportOptions, rt cmpTransport) (string, int32, error) {
	t.Helper()
	var sent atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent.Add(1)
		b, _ := io.ReadAll(r.Body)
		if r.URL.Path != "/api/gpu/jobs/data" || r.Method != "POST" || r.Header.Get("Authorization") != "Bearer test-session" || string(b) != importData {
			t.Error("wrong upload or leaked HF token")
		}
		_, _ = io.WriteString(w, `{"id":"`+gpuID+`"}`)
	}))
	defer server.Close()
	var out bytes.Buffer
	a := &app{client: api.New("test-session", api.WithBaseURL(server.URL)), p: &Printer{asJSON: true, out: &out, errOut: &out}}
	cmd := &cobra.Command{}
	cmd.SetContext(t.Context())
	err := opts.run(a, cmd, rt)
	return out.String(), sent.Load(), err
}

func importExpectedUpload() string {
	return fmt.Sprintf(`{"id":"%s","valid":true,"uploaded":true,"bytes":%d,"rows":1,"revision":"%s","sha256":"%x"}`, gpuID, len(importData), importRev, sha256.Sum256([]byte(importData)))
}

func TestGPUImportHFTransfer(t *testing.T) {
	token := "hf_" + strings.Repeat("a", 30)
	t.Setenv("HF_TOKEN", token)
	for _, upload := range []bool{false, true} {
		for _, private := range []bool{false, true} {
			o := gpuImportOptions{Repo: importRepo, Revision: importRev, File: importFile, UseToken: private, Upload: upload}
			calls := 0
			out, sent, err := importTestRun(t, o, func(r *http.Request) (*http.Response, error) {
				calls++
				auth := ""
				if private && r.URL.Host == "huggingface.co" {
					auth = "Bearer " + token
				}
				if r.Method != "GET" || r.Header.Get("Authorization") != auth || r.Header.Get("Referer") != "" {
					t.Error("unexpected credentials or request")
				}
				switch r.URL.String() {
				case importMeta:
					return cmpHTTP(200, importMetadata(importData)), nil
				case importURL:
					resp := cmpHTTP(302, "")
					resp.Header.Set("Location", "https://cas-bridge.xethub.hf.co/xet-bridge-us/file?signature=sensitive")
					return resp, nil
				case "https://cas-bridge.xethub.hf.co/xet-bridge-us/file?signature=sensitive":
					return cmpHTTP(200, importData), nil
				default:
					t.Error("wrong route")
					return nil, io.EOF
				}
			})
			if err != nil || calls != 3 || strings.Contains(out, "sensitive") || strings.Contains(out, token) {
				t.Fatalf("invalid result %s %v", out, err)
			}
			if upload {
				if sent != 1 || !sameGPUJSON(out, importExpectedUpload()) {
					t.Fatalf("bad upload %d %s", sent, out)
				}
			} else {
				expected := fmt.Sprintf(`{"valid":true,"uploaded":false,"bytes":%d,"rows":1,"revision":"%s","sha256":"%x"}`, len(importData), importRev, sha256.Sum256([]byte(importData)))
				if sent != 0 || !sameGPUJSON(out, expected) {
					t.Fatalf("invalid preview %s", out)
				}
			}
		}
	}
}

func TestGPUImportHFBlocksUnsafeInput(t *testing.T) {
	t.Setenv("HF_TOKEN", "")
	for _, change := range []func(*gpuImportOptions){
		func(o *gpuImportOptions) { o.Repo = "https://huggingface.co/owner/data" },
		func(o *gpuImportOptions) { o.Repo = "test/../other" },
		func(o *gpuImportOptions) { o.Revision = "main" },
		func(o *gpuImportOptions) { o.File = "../outside.jsonl" },
		func(o *gpuImportOptions) { o.File = "a/%2E%2E/file.jsonl" },
		func(o *gpuImportOptions) { o.File = "file.py" },
		func(o *gpuImportOptions) { o.File = "/file.jsonl" },
		func(o *gpuImportOptions) { o.File = "file.jsonl?x=#.jsonl" },
		func(o *gpuImportOptions) { o.UseToken = true },
	} {
		o := gpuImportOptions{Repo: importRepo, Revision: importRev, File: importFile, Upload: true}
		change(&o)
		out, sent, err := importTestRun(t, o, func(_ *http.Request) (*http.Response, error) { t.Error("network reached"); return nil, io.EOF })
		if err == nil || sent != 0 || out != "" {
			t.Errorf("unexpected transfer %d: %s %v", sent, out, err)
		}
	}
}

func TestGPUImportHFFailClosed(t *testing.T) {
	token := "hf_" + strings.Repeat("a", 30)
	t.Setenv("HF_TOKEN", token)
	for _, tc := range []string{"private", "revision", "size", "duplicate", "script", "redirect", "http", "poison", "double_encode", "other_file", "truncated", "hash", "invalid", "secret", "duplicate_field"} {
		t.Run(tc, func(t *testing.T) {
			o := gpuImportOptions{Repo: importRepo, Revision: importRev, File: importFile, Upload: true, UseToken: true}
			data := importData
			switch tc {
			case "secret":
				data = `{"text":"\u0068` + token[1:] + `"}`
			case "duplicate_field":
				data = `{"text":"sensitive","text":"ok"}`
			case "invalid":
				data = `{"input":"sensitive"}`
			}
			calls := 0
			out, sent, err := importTestRun(t, o, func(r *http.Request) (*http.Response, error) {
				calls++
				if r.URL.String() == importMeta {
					meta := importMetadata(data)
					switch tc {
					case "private":
						return cmpHTTP(403, "sensitive "+token), nil
					case "revision":
						meta = strings.Replace(meta, importRev, strings.Repeat("a", 40), 1)
					case "size":
						meta = fmt.Sprintf(`{"sha":"%s","siblings":[{"rfilename":"%s","size":8388609}]}`, importRev, importFile)
					case "duplicate":
						meta = fmt.Sprintf(`{"sha":"%s","siblings":[{"rfilename":"%s","size":8},{"rfilename":"%s","size":8}]}`, importRev, importFile, importFile)
					case "script":
						meta = strings.Replace(meta, importFile, "script.py", 1)
					}
					return cmpHTTP(200, meta), nil
				}
				if r.URL.String() != importURL {
					t.Error("redirect escaped")
					return nil, io.EOF
				}
				switch tc {
				case "redirect", "http", "poison", "double_encode", "other_file":
					resp := cmpHTTP(302, "")
					resp.Header.Set("Location", map[string]string{
						"redirect": "https://huggingface.co.evil.example/sensitive", "http": "http://huggingface.co/sensitive", "poison": "https://huggingface.co/api/anything?sensitive",
						"double_encode": "https://huggingface.co/api/resolve-cache/datasets/" + importRepo + "/" + importRev + "/data%252Ftrain.jsonl",
						"other_file":    "https://huggingface.co/api/resolve-cache/datasets/" + importRepo + "/" + importRev + "/data%2Fother.jsonl?sensitive",
					}[tc])
					return resp, nil
				case "truncated":
					data = data[:len(data)-1]
				case "hash":
					data = strings.Replace(data, "training", "learning", 1)
				}
				return cmpHTTP(200, data), nil
			})
			if err == nil || sent != 0 || out != "" || strings.Contains(err.Error(), "sensitive") || strings.Contains(err.Error(), token) {
				t.Fatalf("unsafe result %d: %q %v", sent, out, err)
			}
			switch tc {
			case "redirect", "http", "poison", "double_encode", "other_file":
				if gpuFailure(err).Code != "hf_redirect_unsupported" {
					t.Errorf("unexpected redirect error %v", err)
				}
			case "private", "revision", "size", "duplicate", "script":
				if calls != 1 {
					t.Error("downloaded before metadata validated")
				}
			}
		})
	}
}

func TestGPUImportHFCache(t *testing.T) {
	token := "hf_" + strings.Repeat("a", 30)
	t.Setenv("HF_TOKEN", token)
	o := gpuImportOptions{Repo: importRepo, Revision: importRev, File: importFile, Upload: true, UseToken: true}
	for _, path := range []string{importFile, "data%2Ftrain.jsonl?download=true&etag=abc", "data%2ftrain.jsonl?signature=sensitive"} {
		t.Run(path, func(t *testing.T) {
			cache := "/api/resolve-cache/datasets/" + importRepo + "/" + importRev + "/" + path
			out, sent, err := importTestRun(t, o, func(r *http.Request) (*http.Response, error) {
				if r.Header.Get("Authorization") != "Bearer "+token {
					t.Error("missing access authorization")
				}
				switch r.URL.String() {
				case importMeta:
					return cmpHTTP(200, fmt.Sprintf(`{"sha":"%s","siblings":[{"rfilename":"%s","size":%d}]}`, importRev, importFile, len(importData))), nil
				case importURL:
					resp := cmpHTTP(307, "")
					resp.Header.Set("Location", cache)
					resp.Request = r
					return resp, nil
				case "https://huggingface.co" + cache:
					return cmpHTTP(200, importData), nil
				default:
					t.Error("wrong route")
					return nil, io.EOF
				}
			})
			if err != nil || sent != 1 || !sameGPUJSON(out, importExpectedUpload()) {
				t.Fatalf("bad upload %d %s %v", sent, out, err)
			}
		})
	}
}
