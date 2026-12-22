package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const (
	scriptRepo = "owner/hidden-project"
	scriptFile = "samples/private-script.py"
	scriptRev  = "abcdef0123456789abcdef0123456789abcdef01"
	scriptText = "print('private-source-content')\n"
)

func runPrepareHF(t *testing.T, rt cmpTransport, human bool, args ...string) (string, error) {
	t.Helper()
	var output bytes.Buffer
	a := &app{p: &Printer{out: &output, errOut: &output, asJSON: !human}}
	cmd := gpuCommands(func() *app { return a }).jobPrepareHF(rt)
	cmd.SetArgs(args)
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	err := cmd.ExecuteContext(t.Context())
	return output.String(), err
}

func TestGPUPrepareHFRegistered(t *testing.T) {
	cmd, _, err := newGPUCmd(nil).Find([]string{"jobs", "prepare-hf"})
	if err != nil || cmd.Name() != "prepare-hf" || !LocalOnly(cmd) {
		t.Fatal("prepare-hf must skip NaN auth, telemetry and updates")
	}
	for _, term := range []string{"HF_TOKEN", "review", "isolated quote", "256 KiB", "1 MiB", "2 MiB"} {
		if !strings.Contains(strings.ToLower(cmd.Long), strings.ToLower(term)) {
			t.Errorf("missing help for %s", term)
		}
	}
	for _, name := range []string{"repo-type", "revision", "file", "input", "out", "use-hf-token"} {
		if cmd.Flags().Lookup(name) == nil {
			t.Errorf("missing flag %s", name)
		}
	}
	if cmd.Flags().Lookup("upload") != nil {
		t.Fatal("script preparation must never upload")
	}
	for _, args := range [][]string{
		{"jobs", "prepare-hf", scriptRepo, "--revision", scriptRev, "--file", scriptFile, "--out", "--json"},
		{"jobs", "prepare-hf", scriptRepo, "--revision", "main", "--file", scriptFile, "--json"},
		{"jobs", "prepare-hf", scriptRepo, "--revision", scriptRev, "--file", scriptFile, "--input=", "--json"},
		{"jobs", "prepare-hf", scriptRepo, "--revision", scriptRev, "--file", scriptFile, "--out=", "--json"},
		{"jobs", "prepare-hf", scriptRepo, "--token", "private-secret"},
	} {
		out, err := runGPU(t, "", func(w http.ResponseWriter, _ *http.Request) {
			t.Error("NaN contacted")
			http.Error(w, "unreachable", 400)
		}, args...)
		if err == nil || out != "" || strings.Contains(err.Error(), "private") {
			t.Errorf("unsafe failure %s %v", out, err)
		}
	}
}

func scriptMetadata(source []byte) string {
	return fmt.Sprintf(`{"sha":"%s","siblings":[{"rfilename":"requirements.txt","size":9},{"rfilename":"%s","size":%d}]}`, scriptRev, scriptFile, len(source))
}

func TestGPUPrepareHFSources(t *testing.T) {
	token := "hf_" + strings.Repeat("x", 30)
	t.Setenv("HF_TOKEN", token)
	for _, kind := range []string{"model", "dataset", "space"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			inputPath := filepath.Join(dir, "private-input.bin")
			outputPath := filepath.Join(dir, "private-bundle.json")
			input := []byte("private-binary\x00\xff")
			if err := os.WriteFile(inputPath, input, 0o600); err != nil {
				t.Fatal(err)
			}
			marker := filepath.Join(dir, "executed")
			source := []byte(fmt.Sprintf("from pathlib import Path\nPath(%q).touch()\n%s", marker, scriptText))
			args := []string{scriptRepo, "--revision", scriptRev, "--file", scriptFile, "--input", inputPath}
			auth, prefix := "", ""
			if kind != "model" {
				auth = "Bearer " + token
				prefix = kind + "s/"
				args = append(args, "--repo-type", kind, "--use-hf-token")
			}
			calls := 0
			rt := func(r *http.Request) (*http.Response, error) {
				calls++
				if r.Method != "GET" || r.URL.Host != "huggingface.co" || r.URL.Scheme != "https" || r.Header.Get("Authorization") != auth || r.Header.Get("Referer") != "" || r.ContentLength != 0 {
					t.Error("unsafe Hub request")
				}
				cache := "/api/resolve-cache/" + kind + "s/" + scriptRepo + "/" + scriptRev + "/samples%2Fprivate-script.py?download=true"
				switch r.URL.RequestURI() {
				case "/api/" + kind + "s/" + scriptRepo + "/revision/" + scriptRev + "?blobs=true":
					return cmpHTTP(200, scriptMetadata(source)), nil
				case "/" + prefix + scriptRepo + "/resolve/" + scriptRev + "/" + scriptFile:
					resp := cmpHTTP(307, "")
					resp.Request = r
					resp.Header.Set("Location", cache)
					return resp, nil
				case cache:
					return cmpHTTP(200, string(source)), nil
				default:
					t.Error("wrong Hub path")
					return nil, io.EOF
				}
			}
			for _, write := range []bool{false, true} {
				if write {
					args = append(args, "--out", outputPath)
				}
				out, err := runPrepareHF(t, rt, false, args...)
				if err != nil {
					t.Fatal(err)
				}
				var result map[string]any
				if json.Unmarshal([]byte(out), &result) != nil || result["repo_type"] != kind || result["revision"] != scriptRev || result["source_sha256"] != fmt.Sprintf("%x", sha256.Sum256(source)) || result["bundle_written"] != write || result["uploaded"] != false || result["executed"] != false || result["review_required"] != true || result["source_bytes"] != float64(len(source)) || result["input_bytes"] != float64(len(input)) {
					t.Fatalf("invalid metadata %s", out)
				}
				for _, value := range []string{"private-", dir, token, scriptRepo, base64.StdEncoding.EncodeToString(input)} {
					if strings.Contains(out, value) {
						t.Error("sensitive output")
					}
				}
				if _, err := os.Lstat(marker); !os.IsNotExist(err) {
					t.Fatal("remote script executed")
				}
				if !write {
					entries, err := os.ReadDir(dir)
					if err != nil || len(entries) != 1 {
						t.Fatal("preview wrote files")
					}
					continue
				}
				raw, err := os.ReadFile(outputPath)
				if err != nil || validatePreparedPythonBundle(raw) != nil || result["sha256"] != fmt.Sprintf("%x", sha256.Sum256(raw)) || result["output_bytes"] != float64(len(raw)) || bytes.Contains(raw, []byte(token)) {
					t.Fatal("bad bundle")
				}
				var bundle gpuPrepareBundle
				if json.Unmarshal(raw, &bundle) != nil || bundle.Version != 1 || bundle.Source != string(source) || bundle.InputB64 != base64.StdEncoding.EncodeToString(input) {
					t.Fatal("wrong isolated payload")
				}
				info, err := os.Stat(outputPath)
				if err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
					t.Error("bundle permissions")
				}
			}
			if calls != 6 {
				t.Fatalf("expected 6 Hub requests, got %d", calls)
			}
		})
	}
}

func TestGPUPrepareHFPreflight(t *testing.T) {
	t.Setenv("HF_TOKEN", "")
	dir := t.TempDir()
	key := filepath.Join(dir, "key.bin")
	if err := os.WriteFile(key, []byte("ngpu_"+strings.Repeat("a", 64)), 0o600); err != nil {
		t.Fatal(err)
	}
	large := filepath.Join(dir, "large.bin")
	if err := os.WriteFile(large, make([]byte, gpuPrepareInputLimit+1), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, extra := range [][]string{
		{"--repo-type", "app"},
		{"--file", "../script.py"},
		{"--file", "data%2Fscript.py"},
		{"--file", "src\\.py"},
		{"--file", "config.json"},
		{"--file", "secrets/main.py"},
		{"--file", "src/token.py"},
		{"--file", "src/.env.py"},
		{"--file", "src/id_rsa.py"},
		{"--file", "src/credentials.py"},
		{"--file", "src/hf_token.py"},
		{"--input", key},
		{"--input", large},
		{"--input", ".env"},
		{"--input", "/home/name/.ssh/id_ed25519"},
		{"--out", "sensitive.key"},
		{"--input", "https://invalid.example/input"},
		{"--out", "--json"},
		{"--out", "../credentials.json"},
		{"--use-hf-token"},
	} {
		args := append([]string{scriptRepo, "--revision", scriptRev, "--file", scriptFile}, extra...)
		output, err := runPrepareHF(t, func(_ *http.Request) (*http.Response, error) {
			t.Errorf("unexpected network on %s", extra[0])
			return nil, io.EOF
		}, false, args...)
		if err == nil || output != "" || strings.Contains(err.Error(), dir) || strings.Contains(err.Error(), scriptRepo) {
			t.Errorf("unsafe preflight failure %s %v", output, err)
		}
	}
}

func TestGPUPrepareHFRejectsSource(t *testing.T) {
	for _, source := range []string{"", "no\x00nul", "bad\xff", "ngpu_" + strings.Repeat("f", 64), "hf_" + strings.Repeat("a", 30), "API_KEY = 'secret-value'", "password='private'", "-----BEGIN OPENSSH PRIVATE KEY-----", "token = \"secret\"", "ghp_" + strings.Repeat("a", 40), "rpa_" + strings.Repeat("x", 42), "load(trust_remote_code=True)", strings.Repeat("x", gpuPrepareSourceLimit+1)} {
		dir := t.TempDir()
		dest := filepath.Join(dir, "bundle.json")
		calls := 0
		out, err := runPrepareHF(t, func(_ *http.Request) (*http.Response, error) {
			calls++
			if calls == 1 {
				return cmpHTTP(200, scriptMetadata([]byte(source))), nil
			}
			return cmpHTTP(200, source), nil
		}, false, scriptRepo, "--revision", scriptRev, "--file", scriptFile, "--out", dest)
		if err == nil || out != "" || strings.Contains(err.Error(), dir) || strings.Contains(err.Error(), "secret-value") {
			t.Errorf("unsafe script failure %s %v", out, err)
		}
		if _, err := os.Lstat(dest); !os.IsNotExist(err) {
			t.Fatal("unsafe bundle written")
		}
		if (len(source) > gpuPrepareSourceLimit || len(source) == 0) && calls != 1 {
			t.Fatal("downloaded despite invalid size")
		}
	}
}

func TestGPUPrepareHFCDN(t *testing.T) {
	token := "hf_" + strings.Repeat("x", 30)
	t.Setenv("HF_TOKEN", token)
	for _, tc := range []string{"valid", "digest", "mismatch", "redirect", "credential", "oversize", "overrun", "nested_cache"} {
		t.Run(tc, func(t *testing.T) {
			src := []byte(scriptText)
			if tc == "credential" {
				src = []byte("# " + token)
			}
			digest := fmt.Sprintf("%x", sha256.Sum256(src))
			dir := t.TempDir()
			dest := filepath.Join(dir, "bundle.json")
			calls := 0
			rt := func(r *http.Request) (*http.Response, error) {
				calls++
				if r.URL.Host == "huggingface.co" && r.Header.Get("Authorization") != "Bearer "+token {
					t.Error("missing access authorization")
				}
				switch calls {
				case 1:
					revision := scriptRev
					if tc == "mismatch" {
						revision = strings.Repeat("b", 40)
					}
					length := len(src)
					if tc == "oversize" {
						length = gpuPrepareSourceLimit + 1
					}
					return cmpHTTP(200, fmt.Sprintf(`{"sha":"%s","siblings":[{"rfilename":"%s","size":%d,"lfs":{"sha256":"%s","size":%d}}]}`, revision, scriptFile, length, digest, length)), nil
				case 2:
					resp := cmpHTTP(302, "")
					redirect := "https://cas-bridge.xethub.hf.co/xet-bridge-us/file?signature=sensitive"
					if tc == "redirect" {
						redirect = "https://huggingface.co.evil.example/sensitive"
					}
					if tc == "nested_cache" {
						redirect = "https://huggingface.co/api/resolve-cache/datasets/" + scriptRepo + "/" + scriptRev + "/" + scriptFile
					}
					resp.Header.Set("Location", redirect)
					return resp, nil
				case 3:
					if r.URL.Host != "cas-bridge.xethub.hf.co" || r.Header.Get("Authorization") != "" || r.Header.Get("Referer") != "" {
						t.Error("credentials escaped the Hub")
					}
					if tc == "overrun" {
						return cmpHTTP(200, string(src)+"extra"), nil
					}
					if tc == "digest" {
						return cmpHTTP(200, strings.Repeat("a", len(src))), nil
					}
					return cmpHTTP(200, string(src)), nil
				}
				t.Error("unexpected request")
				return nil, io.EOF
			}
			out, err := runPrepareHF(t, rt, true, scriptRepo, "--revision", scriptRev, "--file", scriptFile, "--use-hf-token", "--out", dest)
			if tc == "valid" {
				if err != nil || !strings.Contains(out, digest) || !strings.Contains(out, "Review") || !strings.Contains(out, "isolated quote") || strings.Contains(out, "private-") || strings.Contains(out, "sensitive") || strings.Contains(out, token) {
					t.Fatalf("bad human output %q, err=%v", out, err)
				}
				raw, err := os.ReadFile(dest)
				if err != nil || bytes.Contains(raw, []byte(token)) || bytes.Contains(raw, []byte("sensitive")) || validatePreparedPythonBundle(raw) != nil {
					t.Fatal("unsafe payload")
				}
				return
			}
			if err == nil || out != "" || strings.Contains(err.Error(), "sensitive") || strings.Contains(err.Error(), token) {
				t.Errorf("unsafe failure: %s %v", out, err)
			}
			if _, err := os.Lstat(dest); !os.IsNotExist(err) {
				t.Error("unexpected file")
			}
		})
	}
}

func TestGPUPrepareHFNoOverwrite(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "input.bin")
	if err := os.WriteFile(input, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{input, filepath.Join(dir, ".env"), filepath.Join(dir, "aws", "credentials")} {
		out, err := runPrepareHF(t, func(_ *http.Request) (*http.Response, error) { t.Error("unexpected network"); return nil, io.EOF }, false, scriptRepo, "--revision", scriptRev, "--file", scriptFile, "--out", path)
		if err == nil || out != "" || strings.Contains(err.Error(), dir) {
			t.Errorf("bad output failure %s %v", out, err)
		}
	}
	raw, err := os.ReadFile(input)
	if err != nil || string(raw) != "keep" {
		t.Error("overwrote input")
	}
}

func TestGPUPrepareHFDiscovery(t *testing.T) {
	for _, path := range [][]string{{"jobs", "capabilities"}, {"jobs", "isolated", "quote"}} {
		cmd, _, err := newGPUCmd(nil).Find(path)
		if err != nil || !strings.Contains(cmd.Long, "prepare-hf") || !strings.Contains(strings.ToLower(cmd.Long), "review") {
			t.Errorf("help should point to reviewed HF scripts: %v", path)
		}
	}
}
