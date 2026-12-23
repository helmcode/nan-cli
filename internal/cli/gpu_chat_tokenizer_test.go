package cli

import (
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestPrepareChatTokenizerResolution(t *testing.T) {
	const root, compat = "tokenizer.json", "tokenizer-compat/tokenizer.json"
	const body = "{}"
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(body)))
	file := func(name string, size int, sha string) string {
		return fmt.Sprintf(`{"rfilename":%q,"size":%d,"lfs":{"sha256":%q,"size":%d}}`, name, size, sha, size)
	}
	r, c := file(root, 2, digest), file(compat, 2, digest)
	for _, tc := range []struct{ name, files, rev, path, code string }{
		{"root", r, importRev, root, ""},
		{"nested", c, importRev, compat, ""},
		{"root wins", c + "," + r, importRev, root, ""},
		{"missing", "", importRev, "", "hf_tokenizer_missing"},
		{"other nested name", file("other/tokenizer.json", 2, digest), importRev, "", "hf_tokenizer_missing"},
		{"traversal", file("other/../tokenizer.json", 2, digest), importRev, "", "hf_tokenizer_missing"},
		{"zero", file(root, 0, digest) + "," + c, importRev, "", "hf_tokenizer_size"},
		{"too big", file(compat, 128<<20+1, digest), importRev, "", "hf_tokenizer_size"},
		{"do not fall through", file(root, 2, strings.Repeat("1", 64)) + "," + c, importRev, root, "hf_file_unverified"},
		{"mismatch", file(compat, 2, strings.Repeat("1", 64)), importRev, compat, "hf_file_unverified"},
		{"duplicate", c + "," + c, importRev, "", "hf_file_unverified"},
		{"wrong revision", c, strings.Repeat("1", 40), "", "hf_revision_unverified"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := gpuHubFile{Repo: importRepo, RepoType: "model", Revision: importRev, File: root}
			calls := 0
			tok, err := o.read(t.Context(), cmpTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				var data string
				switch {
				case calls == 1 && req.URL.String() == importHub+"/api/models/"+importRepo+"/revision/"+importRev+"?blobs=true":
					data = fmt.Sprintf(`{"sha":%q,"siblings":[%s]}`, tc.rev, tc.files)
				case calls == 2 && tc.path != "" && req.URL.String() == importHub+"/"+importRepo+"/resolve/"+importRev+"/"+tc.path:
					data = body
				default:
					t.Fatal("unexpected request")
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(data)), ContentLength: int64(len(data))}, nil
			}), ".json", 128<<20)
			if tc.code != "" {
				if err == nil || gpuFailure(err).Code != tc.code || len(tok) != 0 {
					t.Fatalf("expected %s, got %v", tc.code, err)
				}
			} else if err != nil || string(tok) != body || o.File != tc.path || calls != 2 {
				t.Fatalf("resolution failed %q %v", o.File, err)
			}
		})
	}
}

func TestChatTokenizerSignedRedirect(t *testing.T) {
	token := "hf_" + strings.Repeat("x", 30)
	t.Setenv("HF_TOKEN", token)
	for _, host := range []string{"us.aws.cdn.hf.co", "us.gcp.cdn.hf.co", "us.aws.cdn.hf.co.example.org", "us.aws.cdn.hf.co:9443"} {
		t.Run(host, func(t *testing.T) {
			path := "tokenizer-compat/tokenizer.json"
			o := gpuHubFile{Repo: importRepo, RepoType: "model", Revision: importRev, File: "tokenizer.json", UseToken: true}
			calls := 0
			tok, err := o.read(t.Context(), cmpTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				target := "https://" + host + "/xet-bridge-us/file?signature=private"
				if req.URL.Host != "huggingface.co" && (req.Header.Get("Authorization") != "" || req.Header.Get("Referer") != "") {
					t.Fatal("credential leak")
				}
				switch req.URL.String() {
				case importHub + "/api/models/" + importRepo + "/revision/" + importRev + "?blobs=true":
					return cmpHTTP(200, strings.Replace(importMetadata("{}"), importFile, path, 1)), nil
				case importHub + "/" + importRepo + "/resolve/" + importRev + "/" + path:
					resp := cmpHTTP(302, "")
					resp.Header.Set("Location", target)
					return resp, nil
				case target:
					return cmpHTTP(200, "{}"), nil
				default:
					t.Fatal("unexpected request")
					return nil, io.EOF
				}
			}), ".json", 128<<20)
			if strings.HasSuffix(host, ".hf.co") {
				if err != nil || calls != 3 || string(tok) != "{}" {
					t.Fatalf("download: %v", err)
				}
			} else if err == nil || calls != 2 || strings.Contains(err.Error(), "private") {
				t.Fatal("unexpected redirect or secret in diagnostic")
			}
		})
	}
}
