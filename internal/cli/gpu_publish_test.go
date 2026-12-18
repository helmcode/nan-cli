package cli

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/helmcode/nan-cli/internal/api"
	"github.com/helmcode/nan-cli/internal/session"
)

func TestGPUPublishNeverStarted(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := sendModel(ctx, dir, publishInput{})
	if err == nil || gpuFailure(err).Code != "publication_not_started" {
		t.Fatalf("cancelled before start: %v", err)
	}
	t.Setenv("PATH", dir)
	_, err = sendModel(t.Context(), dir, publishInput{})
	if err == nil || gpuFailure(err).Code != "publication_not_started" {
		t.Fatalf("missing interpreter: %v", err)
	}
}

func TestGPUPublishConsent(t *testing.T) {
	mockPublication(t, "ok")
	t.Setenv("HF_TOKEN", "fixture-write")
	for _, args := range [][]string{
		{"--private-repo", "test/new"},
		{"--private-repo", "test/new", "--confirm=false"},
		{"--confirm"},
		{"--confirm", "--private-repo", "https://huggingface.co/test/new"},
		{"--confirm", "--private-repo", "test/../other"},
		{"--confirm", "--private-repo", "test/new.git"},
		{"--wait", "--private-repo", "test/new"},
	} {
		out, err := runGPU(t, "session", func(http.ResponseWriter, *http.Request) { t.Error("contact before consent and local credential") }, append([]string{"jobs", "publish", gpuID}, args...)...)
		if err == nil || out != "" {
			t.Fatal("missing validation")
		}
	}
}

func TestGPUPublishMissingToken(t *testing.T) {
	mockPublication(t, "ok")
	t.Setenv("HF_TOKEN", "")
	out, err := publishRequest(t, "{}", nil)
	if err == nil || out != "" || !strings.Contains(err.Error(), "HF_TOKEN") {
		t.Fatal("missing HF_TOKEN was not reported safely")
	}
}

func publishArchive(t *testing.T, files map[string]string, link string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for name, body := range files {
		h := &tar.Header{Name: name, Size: int64(len(body)), Mode: 0o600}
		if name == link {
			h.Typeflag = tar.TypeSymlink
			h.Size = 0
			h.Linkname = "../outside"
			body = ""
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func publishRequest(t *testing.T, spec string, archive []byte) (string, error) {
	t.Helper()
	return runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer session" || strings.Contains(fmt.Sprint(r.Header), "fixture-write") {
			t.Error("credentials crossed API boundary")
		}
		switch r.URL.RequestURI() {
		case "/api/gpu/jobs/" + gpuID:
			_, _ = fmt.Fprintf(w, `{"job":{"id":"%s","model":"test/base","job":%s,"job_state":"done","artifact_bytes":%d}}`, gpuID, spec, len(archive))
		case "/api/gpu/jobs/" + gpuID + "/artifact?part=0":
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(archive)
		default:
			t.Error("unexpected request")
		}
	}, "jobs", "publish", gpuID, "--private-repo", "test/new", "--confirm", "--json")
}

// Exercise the embedded helper without importing the real SDK or opening any sockets.
const mockHub = `
import sys, os, hashlib, types
from types import SimpleNamespace as Record
assert sys.flags.isolated and "NAN_TOKEN" not in os.environ and "HF_ENDPOINT" not in os.environ
assert "fixture-write" not in str(sys.argv)
def deny_network(event, args):
    if event.startswith("socket."):
        raise ValueError("network disabled")
sys.addaudithook(deny_network)
class HTTPFailure(Exception):
    def __init__(self,status):
        self.response=Record(status_code=status)
        super().__init__("fixture-write private-report")
class FakeAdd:
    def __init__(self,path_in_repo,path_or_fileobj):
        self.path_in_repo=path_in_repo
        data=path_or_fileobj.read()
        assert b"private-report" not in data and b"private-guide" not in data
        self.upload_info=Record(size=len(data),sha256=hashlib.sha256(data).digest())
        path_or_fileobj.seek(0)
class FakeAPI:
    def __init__(self,endpoint,token):
        assert token=="fixture-write" and endpoint=="https://huggingface.co"
        self.committed=False
        self.created=False
        self.preuploaded=False
    def whoami(self):
        if mode=="auth": raise HTTPFailure(401)
        if mode=="network": raise OSError("fixture-write")
        if mode=="readonly": return {"name":"test","auth":{"accessToken":{"role":"read"}}}
        return {"name":"other" if mode=="owner" else "test"}
    def repo_exists(self,repo_id,repo_type):
        assert repo_id=="test/new" and repo_type=="model" and not self.created
        return mode=="taken"
    def create_repo(self,repo_id,private,repo_type,exist_ok):
        assert private is True and repo_type=="model" and exist_ok is False and repo_id=="test/new"
        if mode=="exists": raise HTTPFailure(409)
        if mode=="rejected": raise HTTPFailure(400)
        if mode=="throttle": raise HTTPFailure(429)
        if mode=="outage": raise HTTPFailure(503)
        self.created=True
        return Record(repo_id=repo_id)
    def preupload_lfs_files(self,repo_id,repo_type,additions,revision,create_pr,free_memory):
        assert self.created and repo_id=="test/new" and not create_pr
        assert repo_type=="model" and revision=="main" and not free_memory
        assert sorted(op.path_in_repo for op in additions)==expected
        self.preuploaded=True
    def model_info(self,repo_id,files_metadata):
        assert self.created and files_metadata and repo_id=="test/new"
        public=mode=="public" or self.committed and mode=="visibility" or self.preuploaded and not self.committed and mode=="during"
        sha="b"*40 if self.committed and mode!="revision" or self.preuploaded and not self.committed and mode=="head" else "a"*40
        return Record(id=repo_id,private=not public,sha=sha,siblings=self.files if self.committed else [])
    def create_commit(self,repo_id,repo_type,operations,commit_message,revision,parent_commit,create_pr):
        assert repo_id=="test/new" and repo_type=="model" and parent_commit=="a"*40 and not create_pr
        assert revision=="main" and mode!="public"
        assert sorted(op.path_in_repo for op in operations)==expected
        self.committed=True
        self.files=[Record(rfilename=op.path_in_repo,size=op.upload_info.size,
             lfs=Record(sha256=op.upload_info.sha256.hex() if mode!="integrity" else "0"*64)) for op in operations]
        return Record(oid="b"*40)
sys.modules["huggingface_hub"]=Record(HfApi=FakeAPI,CommitOperationAdd=FakeAdd)
if mode=="missing": sys.modules["huggingface_hub"]=None
if mode=="old": del FakeAPI.preupload_lfs_files
if mode=="space":
    import shutil
    shutil.disk_usage=lambda path: Record(free=1023)
if mode=="python": sys.version_info=(3,8,0)
`

func mockPublication(t *testing.T, mode string) {
	t.Helper()
	original := gpuPublishScript
	t.Cleanup(func() { gpuPublishScript = original })
	gpuPublishScript = fmt.Sprintf("mode=%q\n", mode) + mockHub + original
}

func TestGPUPublishPreflight(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("requires Python 3")
	}
	t.Setenv("HF_TOKEN", "fixture-write")
	for _, tc := range []struct{ mode, hint string }{
		{"owner", "username"},
		{"missing", "huggingface_hub"},
		{"old", "huggingface_hub"},
		{"python", "Python 3.9"},
		{"space", "TMPDIR"},
		{"taken", "already exists"},
		{"auth", "HF_TOKEN"},
		{"readonly", "write"},
		{"network", "connection"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			mockPublication(t, tc.mode)
			out, err := runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.RequestURI() != "/api/gpu/jobs/"+gpuID || strings.Contains(fmt.Sprint(r.Header), "fixture-write") {
					t.Error("unexpected request before successful preflight")
					return
				}
				_, _ = fmt.Fprintf(w, `{"job":{"id":"%s","model":"test/base","job":{"kind":"train"},"job_state":"done","artifact_bytes":1024}}`, gpuID)
			}, "jobs", "publish", gpuID, "--private-repo", "test/new", "--confirm", "--json")
			if out != "" || err == nil || !strings.Contains(err.Error(), tc.hint) || strings.Contains(err.Error(), "fixture-write") || strings.Contains(err.Error(), "transferred") {
				t.Fatalf("unexpected preflight result %q %v", out, err)
			}
		})
	}
}

func TestGPUPublish(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("requires Python 3")
	}
	t.Setenv("HF_TOKEN", "fixture-write")
	t.Setenv("NAN_TOKEN", "fixture")
	t.Setenv("HF_ENDPOINT", "https://invalid.example")
	original := gpuPublishScript
	t.Cleanup(func() { gpuPublishScript = original })
	const q = `{"kind":"quantize","quantization":"gguf-q4_k_m"}`
	for _, mode := range []string{"ok", "owner", "exists", "rejected", "throttle", "outage", "public", "visibility", "during", "head", "revision", "integrity", "mismatch", "simulation", "symlink", "path", "dataset", "extra", "badheader", "badcount", "short"} {
		t.Run(mode, func(t *testing.T) {
			gpuPublishScript = fmt.Sprintf("mode=%q\nexpected=['model.gguf']\n", mode) + mockHub + original
			model := "GGUF\x03\x00\x00\x00\x01" + strings.Repeat("\x00", 7) + "\x01" + strings.Repeat("\x00", 111)
			files := map[string]string{"model.gguf": model, "report.json": `{"kind":"quantize","quantization":"gguf-q4_k_m","gguf_bytes":128,"tensor_types":{"Q4_K":1},"quantized_matrices":1,"private":"private-report"}`, "README.md": "private-guide"}
			spec, link := q, ""
			switch mode {
			case "mismatch":
				spec = `{"kind":"train"}`
			case "simulation":
				spec = `{"kind":"simulation"}`
			case "symlink":
				link = "model.gguf"
			case "path":
				files["../model.gguf"] = "unexpected"
			case "dataset":
				files["data.jsonl"] = "private-report"
			case "extra":
				files["model.safetensors"] = "unsafe"
			case "badcount":
				files["report.json"] = strings.ReplaceAll(files["report.json"], "\"Q4_K\":1", "\"Q4_K\":8")
			case "badheader":
				files["model.gguf"] = "wrong"
			}
			archive := publishArchive(t, files, link)
			if mode == "short" {
				archive = archive[:550]
			}
			out, err := publishRequest(t, spec, archive)
			if (mode == "ok") != (err == nil) || strings.ContainsAny(out, "\x1b") || strings.Contains(out+fmt.Sprint(err), "fixture-write") || strings.Contains(out+fmt.Sprint(err), "private-report") {
				t.Fatalf("unexpected result %q %v", out, err)
			}
			if (mode == "rejected" || mode == "throttle") && (gpuFailure(err).Code != "publication_not_created" || !strings.Contains(err.Error(), "Nothing was uploaded")) {
				t.Fatalf("unexpected repository rejection %v", err)
			}
			if mode == "outage" && gpuFailure(err).Code != "publication_unconfirmed" {
				t.Fatalf("unexpected repository outage %v", err)
			}
			if mode == "exists" && (gpuFailure(err).Code != "repository_exists" || !strings.Contains(err.Error(), "already exists") || strings.Contains(err.Error(), "transferred")) {
				t.Fatalf("unexpected create conflict %v", err)
			}
			if mode == "ok" && (!strings.Contains(out, strings.Repeat("b", 40)) || !strings.Contains(out, `"private": true`)) {
				t.Fatal(out)
			}
		})
	}
}

const (
	sampleAdapterConfig = `{"peft_type":"LORA","task_type":"CAUSAL_LM","base_model_name_or_path":"test/base","revision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","target_modules":["q_proj"],"r":1,"lora_alpha":1,"bias":"none","inference_mode":true}`
	sampleAdapterHeader = `{"base_model.model.layers.1.q_proj.lora_A.weight":{"dtype":"BF16","shape":[1,1],"data_offsets":[0,2]},"base_model.model.layers.1.q_proj.lora_B.weight":{"dtype":"BF16","shape":[1,1],"data_offsets":[2,4]}}`
)

func fixtureWeights(header string) string {
	header += strings.Repeat(" ", (8-len(header)%8)%8)
	return string(binary.LittleEndian.AppendUint64(nil, uint64(len(header)))) + header + "\x00\x00\x00\x00"
}

func TestGPUPublishWeights(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("requires Python 3")
	}
	t.Setenv("HF_TOKEN", "fixture-write")
	original := gpuPublishScript
	t.Cleanup(func() { gpuPublishScript = original })
	header := `{"linear.weight":{"dtype":"F32","shape":[1],"data_offsets":[0,4]}}`
	weights := fixtureWeights(header)
	for _, mode := range []string{"train", "finetune", "abliterate", "adapter", "inkling", "fullweights", "scoped", "wrongtarget", "int8", "nvfp4", "fp8", "awq", "gptq", "shards", "wrongshard", "wrongsize", "privatefield", "extra_metadata", "badindex", "unsafe", "broken"} {
		t.Run(mode, func(t *testing.T) {
			files := map[string]string{"README.md": "private-guide"}
			kind, flags, stem := "train", "", "model"
			switch mode {
			case "abliterate":
				kind = mode
			case "adapter", "inkling", "fullweights":
				kind = "abliterate"
				flags = `,"adapter":true`
				stem = "adapter_model"
			case "finetune", "scoped", "wrongtarget":
				kind = "finetune"
				stem = "adapter_model"
			case "int8", "nvfp4", "fp8", "awq", "gptq":
				kind = "quantize"
				flags = `,"quantization":"` + mode + `"`
				if mode == "int8" {
					stem = "int8"
				}
			}
			spec := `{"kind":"` + kind + `"` + flags + `}`
			files["report.json"] = spec
			files[stem+".safetensors"] = weights
			expected := `['config.json','` + stem + `.safetensors','tokenizer.json']`
			if stem == "adapter_model" {
				expected = `['adapter_config.json','adapter_model.safetensors']`
				files["adapter_config.json"] = sampleAdapterConfig
				if mode != "fullweights" {
					files["adapter_model.safetensors"] = fixtureWeights(sampleAdapterHeader)
				}
				if mode == "scoped" || mode == "wrongtarget" {
					module := "model.language_model.layers.1.self_attn.q_proj"
					files["adapter_model.safetensors"] = fixtureWeights(strings.ReplaceAll(sampleAdapterHeader, "layers.1.q_proj", module))
					if mode == "wrongtarget" {
						module = "model.language_model.layers.2.self_attn.q_proj"
					}
					files["adapter_config.json"] = strings.ReplaceAll(sampleAdapterConfig, "q_proj", module)
				}
				if mode == "inkling" {
					files["adapter_model.safetensors"] = fixtureWeights(strings.ReplaceAll(sampleAdapterHeader, "q_proj", "wo_ud"))
					files["adapter_config.json"] = strings.ReplaceAll(sampleAdapterConfig, "q_proj", "wo_ud")
				}
			} else {
				files["config.json"] = `{"model_type":"llama"}`
				files["tokenizer.json"] = `{"model":{"type":"BPE"}}`
			}
			switch mode {
			case "fp8":
				files["config.json"] = `{"model_type":"llama","quantization_config":{"quant_method":"fp8","fmt":"e4m3","weight_block_size":[128,128]}}`
			case "awq", "gptq":
				files["config.json"] = `{"model_type":"llama","quantization_config":{"quant_method":"compressed-tensors","format":"pack-quantized","config_groups":{"W4A16":{"weights":{"num_bits":4,"group_size":128}}}}}`
			case "nvfp4":
				files["config.json"] = `{"model_type":"llama","quantization_config":{"quant_algo":"W4A16_NVFP4","quant_method":"modelopt"}}`
			case "shards", "wrongshard", "wrongsize":
				delete(files, "model.safetensors")
				expected = `['config.json','model-00001-of-00002.safetensors','model-00002-of-00002.safetensors','model.safetensors.index.json','tokenizer.json']`
				files["model-00001-of-00002.safetensors"] = weights
				files["model-00002-of-00002.safetensors"] = fixtureWeights(strings.ReplaceAll(header, "linear", "second"))
				index := `{"metadata":{"total_size":8},"weight_map":{"linear.weight":"model-00001-of-00002.safetensors","second.weight":"model-00002-of-00002.safetensors"}}`
				if mode == "wrongshard" {
					index = strings.ReplaceAll(index, "second.weight", "different")
				}
				if mode == "wrongsize" {
					index = strings.ReplaceAll(index, ":8", ":9")
				}
				files["model.safetensors.index.json"] = index
			case "privatefield":
				files["config.json"] = `{"model_type":"llama","dataset":"private training data"}`
			case "extra_metadata":
				files["model.safetensors"] = fixtureWeights(strings.Replace(header, "{", `{"__metadata__":{"training_data":"private"},`, 1))
			case "badindex":
				files["model.safetensors.index.json"] = `{"weight_map":{"linear.weight":"../other"}}`
			case "unsafe":
				files["config.json"] = `{"model_type":"llama","auto_map":{"model":"bad"}}`
			case "broken":
				files["model.safetensors"] = "broken"
			}
			gpuPublishScript = "mode='ok'\nexpected=" + expected + "\n" + mockHub + original
			out, err := publishRequest(t, spec, publishArchive(t, files, ""))
			wantErr := mode == "wrongtarget" || mode == "fullweights" || mode == "badindex" || mode == "unsafe" || mode == "broken" || mode == "wrongsize" || mode == "wrongshard" || mode == "privatefield" || mode == "extra_metadata"
			if (err != nil) != wantErr {
				t.Fatalf("unexpected result %q %v", out, err)
			}
		})
	}
}

// When the official client is installed, check its real HTTP contract. All
// requests terminate in MockTransport and OS socket access is disabled.
const mockHubTransport = `
import os, sys
def deny_socket(event, args):
    if event.startswith("socket."):
        raise ValueError("network disabled")
sys.addaudithook(deny_socket)
try:
    import httpx2 as httpx
except ImportError:
    import httpx
import base64, json, hashlib, io
from huggingface_hub import set_client_factory
assert os.environ["HF_HUB_DISABLE_TELEMETRY"]=="1"
assert not {"HF_TOKEN","NAN_TOKEN","HF_ENDPOINT","HTTP_PROXY"}.intersection(os.environ)
request_json = sys.stdin.read()
sys.stdin = io.StringIO(request_json)
probe = json.loads(request_json)["CheckBytes"] > 0
files={}
created=False
def respond(request):
    global created
    if probe:
        assert request.method=="GET" and request.url.path in ("/api/whoami-v2", "/api/models/test/new")
    assert request.url.host=="huggingface.co"
    assert request.headers.get("authorization")=="Bearer fixture-write"
    assert b"private-report" not in request.content and b"private-guide" not in request.content
    assert b"fixture-write" not in request.content
    path=request.url.path
    if path=="/api/whoami-v2":
        print("private-report fixture-write")
        result={"name":"test","type":"user"}
    elif path=="/api/repos/create":
        body=json.loads(request.content)
        assert body["name"]=="new" and body["organization"]=="test" and body["type"]=="model"
        assert body.get("visibility")=="private" or body.get("private") is True
        if conflict: return httpx.Response(409,json={"error":"fixture-write private-report"})
        created=True
        result={"url":"https://huggingface.co/test/new"}
    elif path=="/api/models/test/new":
        if not created:
            return httpx.Response(404,headers={"X-Error-Code":"RepoNotFound"},json={"error":"Repository not found"})
        result={"id":"test/new","sha":("b" if files else "a")*40,"private":True,"siblings":list(files.values())}
    elif path=="/api/models/test/new/preupload/main":
        paths=[row["path"] for row in json.loads(request.content)["files"]]
        assert sorted(paths)==["adapter_config.json","adapter_model.safetensors"]
        result={"files":[{"path":p,"uploadMode":"regular","shouldIgnore":False} for p in paths]}
    elif path=="/api/models/test/new/commit/main":
        rows=[json.loads(line) for line in request.content.splitlines()]
        assert rows[0]["value"]["parentCommit"]=="a"*40
        for row in rows[1:]:
            item=row["value"]
            data=base64.b64decode(item["content"])
            assert b"private-" not in data
            blob=hashlib.sha1(f"blob {len(data)}\0".encode()+data,usedforsecurity=False).hexdigest()
            files[item["path"]]={"rfilename":item["path"],"size":len(data),"blobId":blob}
        assert sorted(files)==["adapter_config.json","adapter_model.safetensors"]
        result={"commitUrl":"https://huggingface.co/test/new/commit/"+"b"*40,"commitOid":"b"*40}
    else:
        raise ValueError("unexpected Hub endpoint")
    return httpx.Response(200,json=result)
set_client_factory(lambda:httpx.Client(transport=httpx.MockTransport(respond)))
`

func TestGPUPublishOfficialSDK(t *testing.T) {
	probe := exec.CommandContext(t.Context(), "python3", "-I", "-c", "from importlib.util import find_spec; exit(0 if find_spec('huggingface_hub') and (find_spec('httpx2') or find_spec('httpx')) else 1)")
	probe.Env = []string{"HOME=" + t.TempDir()}
	if probe.Run() != nil {
		t.Skip("optional isolated Python integration requires huggingface_hub and httpx")
	}
	t.Setenv("HF_TOKEN", "fixture-write")
	t.Setenv("NAN_TOKEN", "fixture")
	t.Setenv("HF_ENDPOINT", "https://invalid.example")
	original := gpuPublishScript
	t.Cleanup(func() { gpuPublishScript = original })
	gpuPublishScript = "conflict=False\n" + mockHubTransport + original
	header := sampleAdapterHeader
	files := map[string]string{
		"report.json":               `{"kind":"finetune","loss":"private-report"}`,
		"README.md":                 "private-guide",
		"adapter_model.safetensors": fixtureWeights(header),
		"adapter_config.json":       sampleAdapterConfig,
	}
	out, err := publishRequest(t, `{"kind":"finetune"}`, publishArchive(t, files, ""))
	if err != nil || !strings.Contains(out, strings.Repeat("b", 40)) || strings.Contains(out, "fixture-write") || strings.Contains(out, "private-report") {
		t.Fatalf("official Hub transport: %v %s", err, out)
	}
	gpuPublishScript = "conflict=True\n" + mockHubTransport + original
	out, err = publishRequest(t, `{"kind":"finetune"}`, publishArchive(t, files, ""))
	if err == nil || out != "" || gpuFailure(err).Code != "repository_exists" || strings.Contains(err.Error(), "fixture-write") {
		t.Fatalf("Hub conflict: %v %q", err, out)
	}
}

func TestGPUPublishArchiveBoundaries(t *testing.T) {
	for _, mode := range []string{"duplicate", "hardlink", "traversal", "nested", "tail", "missing end", "missing report", "big report", "extra metadata"} {
		t.Run(mode, func(t *testing.T) {
			var buf bytes.Buffer
			writer := tar.NewWriter(&buf)
			names := []string{"report.json", "model.gguf"}
			switch mode {
			case "duplicate":
				names = append(names, "model.gguf")
			case "traversal":
				names[1] = "../model.gguf"
			case "nested":
				names[1] = "folder/model.gguf"
			case "missing report":
				names = names[1:]
			}
			for _, name := range names {
				h := &tar.Header{Name: name, Size: 1, Mode: 0o600}
				if mode == "hardlink" {
					h.Typeflag = tar.TypeLink
					h.Linkname = "../outside"
					h.Size = 0
				}
				if mode == "big report" && name == "report.json" {
					h.Size = 1<<20 + 1
				}
				if mode == "extra metadata" {
					h.PAXRecords = map[string]string{"custom": "forbidden"}
				}
				if err := writer.WriteHeader(h); err != nil {
					t.Fatal(err)
				}
				if _, err := writer.Write(make([]byte, h.Size)); err != nil {
					t.Fatal(err)
				}
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "tail":
				buf.WriteString("not padding")
			case "missing end":
				buf.Truncate(buf.Len() - 1024)
			}
			if stageModel(&buf, t.TempDir(), make(map[string]string)) == nil {
				t.Fatalf("accepted %s", mode)
			}
		})
	}
}

func TestGPUPublishDownloadFailure(t *testing.T) {
	mockPublication(t, "ok")
	for _, tc := range []struct {
		mode, want string
	}{
		{"expired", "download_failed"},
		{"cancel", "publication_not_started"},
		{"truncated", "download_failed"},
		{"malformed", "invalid_artifact"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.RequestURI() {
				case "/api/gpu/jobs/" + gpuID:
					_, _ = fmt.Fprintf(w, `{"job":{"id":"%s","model":"test/base","job":{"kind":"train"},"job_state":"done","artifact_bytes":2048}}`, gpuID)
				case "/api/gpu/jobs/" + gpuID + "/artifact?part=0":
					w.Header().Set("Content-Type", "application/octet-stream")
					switch tc.mode {
					case "expired":
						http.Error(w, "private login detail", http.StatusUnauthorized)
					case "cancel":
						_, _ = w.Write([]byte("GGUF"))
						w.(http.Flusher).Flush()
						cancel()
					case "truncated":
						_, _ = w.Write([]byte("GGUF"))
					case "malformed":
						_, _ = w.Write(bytes.Repeat([]byte{1}, 2048))
					}
				default:
					t.Error("unexpected request")
				}
			}))
			defer server.Close()
			a := &app{client: api.New("session", api.WithBaseURL(server.URL))}
			_, err := publishModel(ctx, a, gpuID, "test/new", "fixture-write")
			if err == nil || gpuFailure(err).Code != tc.want || strings.Contains(err.Error(), "private login detail") ||
				(tc.want != "invalid_artifact" && (!strings.Contains(err.Error(), "No repository was created") || strings.Contains(err.Error(), "disk space"))) {
				t.Fatalf("want %s, got %v", tc.want, err)
			}
		})
	}
}

func TestGPUPublishJobBoundaries(t *testing.T) {
	mockPublication(t, "ok")
	t.Setenv("HF_TOKEN", "fixture-write")
	for _, response := range []string{
		`{"id":"other","job":{"kind":"train"},"job_state":"done","artifact_bytes":1024}`,
		`{"id":"` + gpuID + `","job":{"kind":"train"},"job_state":"running","artifact_bytes":1024}`,
		`{"id":"` + gpuID + `","job":{"kind":"train"},"job_state":"done","artifact_bytes":0}`,
		`{"id":"` + gpuID + `","job":{"kind":"quantize","quantization":"unknown"},"job_state":"done","artifact_bytes":1024}`,
		`{"id":"` + gpuID + `","job":{"kind":"quantize"},"job_state":"done","artifact_bytes":68719477248}`,
		`{"id":"` + gpuID + `","job":{"kind":"finetune","quantization":"nvfp4"},"job_state":"done","artifact_bytes":1024}`,
		`{"id":"` + gpuID + `","job":{"kind":"train","adapter":true},"job_state":"done","artifact_bytes":1024}`,
	} {
		out, err := runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.RequestURI() != "/api/gpu/jobs/"+gpuID {
				t.Error("downloaded an ineligible artifact")
			}
			_, _ = fmt.Fprintf(w, `{"job":%s}`, response)
		}, "jobs", "publish", gpuID, "--confirm", "--private-repo", "test/new")
		if err == nil || out != "" {
			t.Fatal("invalid job accepted")
		}
	}
}

func TestGPUPublishCleanup(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("requires Python 3")
	}
	mockPublication(t, "ok")
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	t.Setenv("TMP", dir)
	t.Setenv("TEMP", dir)
	t.Setenv("HF_TOKEN", "fixture-write")
	_, err := publishRequest(t, `{"kind":"train"}`, publishArchive(t, map[string]string{"report.json": "{}", "config.json": "{}"}, ""))
	if err == nil {
		t.Fatal("incomplete export accepted")
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatal("temporary export leaked")
	}
}

func runGPUContext(ctx context.Context, t *testing.T, token string, handler http.HandlerFunc, args ...string) (string, error) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	var out bytes.Buffer
	a := &app{session: &session.Session{Token: token, APIKey: "other"}, client: api.New(token, api.WithBaseURL(srv.URL)), p: &Printer{out: &out, errOut: &out, width: 100}}
	cmd := newGPUCmd(func() *app { return a })
	cmd.PersistentFlags().BoolVar(&a.p.asJSON, "json", false, "")
	cmd.SetArgs(args)
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	err := cmd.ExecuteContext(ctx)
	return out.String(), err
}

func stubPublishTiming(t *testing.T, timeout time.Duration, sleep func(context.Context, time.Duration) error) *atomic.Int32 {
	t.Helper()
	originalSleep, originalInterval, originalTimeout := publishSleep, publishPollInterval, publishWaitTimeout
	t.Cleanup(func() {
		publishSleep, publishPollInterval, publishWaitTimeout = originalSleep, originalInterval, originalTimeout
	})
	publishPollInterval = 5 * time.Millisecond
	publishWaitTimeout = timeout
	var calls atomic.Int32
	publishSleep = func(ctx context.Context, d time.Duration) error {
		calls.Add(1)
		if sleep == nil {
			return nil
		}
		return sleep(ctx, d)
	}
	return &calls
}

func mockPublishMode(t *testing.T, mode, expected string) {
	t.Helper()
	original := gpuPublishScript
	t.Cleanup(func() { gpuPublishScript = original })
	gpuPublishScript = fmt.Sprintf("mode=%q\nexpected=%s\n", mode, expected) + mockHub + original
}

func makePublishArchive(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for name, body := range files {
		h := &tar.Header{Name: name, Size: int64(len(body)), Mode: 0o600}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func waitPublishArchive(t *testing.T) (string, []byte) {
	t.Helper()
	const spec = `{"kind":"quantize","quantization":"gguf-q4_k_m"}`
	model := "GGUF\x03\x00\x00\x00\x01" + strings.Repeat("\x00", 7) + "\x01" + strings.Repeat("\x00", 111)
	return spec, makePublishArchive(t, map[string]string{
		"model.gguf":  model,
		"report.json": `{"kind":"quantize","quantization":"gguf-q4_k_m","gguf_bytes":128,"tensor_types":{"Q4_K":1},"quantized_matrices":1}`,
	})
}

func TestGPUPublishWaitCompletes(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("requires Python 3")
	}
	mockPublishMode(t, "ok", "['model.gguf']")
	t.Setenv("HF_TOKEN", "fixture-write")
	spec, archive := waitPublishArchive(t)
	var gets, artifacts atomic.Int32
	sleeps := stubPublishTiming(t, 3*time.Hour, nil)
	states := []string{"queued", "loading", "running", "running", "done"}
	statuses := []string{"queued", "starting", "ready", "stopping", "stopped"}
	out, err := runGPUContext(t.Context(), t, "session", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer session" || strings.Contains(fmt.Sprint(r.Header), "fixture-write") {
			t.Error("credentials crossed API boundary")
		}
		switch r.URL.RequestURI() {
		case "/api/gpu/jobs/" + gpuID:
			if r.Method != http.MethodGet {
				t.Error("unexpected method")
			}
			n := int(gets.Add(1)) - 1
			if n >= len(states) {
				n = len(states) - 1
			}
			state := states[n]
			bytesValue := 0
			if state == "done" {
				bytesValue = len(archive)
			}
			_, _ = fmt.Fprintf(w, `{"job":{"id":"%s","model":"test/base","job":%s,"job_state":%q,"status":%q,"artifact_bytes":%d}}`, gpuID, spec, state, statuses[n], bytesValue)
		case "/api/gpu/jobs/" + gpuID + "/artifact?part=0":
			artifacts.Add(1)
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(archive)
		default:
			t.Error("unexpected request")
		}
	}, "jobs", "publish", gpuID, "--wait", "--private-repo", "test/new", "--confirm", "--json")
	if err != nil || gets.Load() != 5 || artifacts.Load() != 1 || sleeps.Load() != 4 {
		t.Fatalf("wait publish: out=%q err=%v gets=%d artifacts=%d sleeps=%d", out, err, gets.Load(), artifacts.Load(), sleeps.Load())
	}
	var result map[string]any
	if !json.Valid([]byte(out)) || json.Unmarshal([]byte(out), &result) != nil || len(result) != 4 ||
		result["id"] != gpuID || result["repo"] != "test/new" || result["private"] != true || result["sha"] != strings.Repeat("b", 40) {
		t.Fatalf("unexpected JSON stdout %q", out)
	}
	if strings.Contains(out, "fixture-write") || strings.Contains(out, "pending") || strings.Contains(out, "loading") {
		t.Fatalf("leaked wait state or credential: %q", out)
	}
}

func TestGPUPublishWaitPreflight(t *testing.T) {
	mockPublication(t, "ok")
	t.Setenv("HF_TOKEN", "")
	out, err := runGPU(t, "session", func(http.ResponseWriter, *http.Request) {
		t.Error("contacted API before local credential preflight")
	}, "jobs", "publish", gpuID, "--wait", "--private-repo", "test/new", "--confirm", "--json")
	if err == nil || out != "" || !strings.Contains(err.Error(), "HF_TOKEN") {
		t.Fatalf("wait preflight: out=%q err=%v", out, err)
	}
}

func TestGPUPublishWaitTerminalStates(t *testing.T) {
	mockPublication(t, "ok")
	t.Setenv("HF_TOKEN", "fixture-write")
	for _, state := range []string{"failed", "stopped", "aborted", "interrupted", "cancelled"} {
		t.Run(state, func(t *testing.T) {
			var gets, artifacts atomic.Int32
			sleeps := stubPublishTiming(t, 3*time.Hour, nil)
			out, err := runGPUContext(t.Context(), t, "session", func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.RequestURI() {
				case "/api/gpu/jobs/" + gpuID:
					gets.Add(1)
					_, _ = fmt.Fprintf(w, `{"job":{"id":"%s","model":"test/base","job":{"kind":"train"},"job_state":%q,"artifact_bytes":0}}`, gpuID, state)
				case "/api/gpu/jobs/" + gpuID + "/artifact?part=0":
					artifacts.Add(1)
				default:
					t.Error("unexpected request")
				}
			}, "jobs", "publish", gpuID, "--wait", "--private-repo", "test/new", "--confirm", "--json")
			if err == nil || out != "" || gets.Load() != 1 || artifacts.Load() != 0 || sleeps.Load() != 0 || !strings.Contains(err.Error(), state) {
				t.Fatalf("state %s: out=%q err=%v gets=%d artifacts=%d sleeps=%d", state, out, err, gets.Load(), artifacts.Load(), sleeps.Load())
			}
		})
	}
}

func TestGPUPublishWaitTerminalStatus(t *testing.T) {
	mockPublication(t, "ok")
	t.Setenv("HF_TOKEN", "fixture-write")
	for _, status := range []string{"failed", "stopped", "aborted", "interrupted"} {
		t.Run(status, func(t *testing.T) {
			var gets, artifacts atomic.Int32
			sleeps := stubPublishTiming(t, 3*time.Hour, func(context.Context, time.Duration) error {
				return context.Canceled
			})
			out, err := runGPUContext(t.Context(), t, "session", func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.RequestURI() {
				case "/api/gpu/jobs/" + gpuID:
					gets.Add(1)
					_, _ = fmt.Fprintf(w, `{"job":{"id":"%s","model":"test/base","status":%q,"job":{"kind":"train"},"job_state":"running","artifact_bytes":0}}`, gpuID, status)
				case "/api/gpu/jobs/" + gpuID + "/artifact?part=0":
					artifacts.Add(1)
				default:
					t.Error("unexpected request")
				}
			}, "jobs", "publish", gpuID, "--wait", "--private-repo", "test/new", "--confirm", "--json")
			if err == nil || out != "" || gets.Load() != 1 || artifacts.Load() != 0 || sleeps.Load() != 0 || !strings.Contains(err.Error(), status) {
				t.Fatalf("status %s: out=%q err=%v gets=%d artifacts=%d sleeps=%d", status, out, err, gets.Load(), artifacts.Load(), sleeps.Load())
			}
		})
	}
}

func TestGPUPublishWaitRejectsInvalidResponses(t *testing.T) {
	mockPublication(t, "ok")
	t.Setenv("HF_TOKEN", "fixture-write")
	for _, tc := range []struct {
		name, body string
		status     int
	}{
		{"identity mismatch", `{"job":{"id":"other","model":"test/base","status":"ready","job":{"kind":"train"},"job_state":"running","artifact_bytes":0}}`, 0},
		{"missing spec", `{"job":{"id":"` + gpuID + `","job_state":"running","artifact_bytes":0}}`, 0},
		{"simulation pending", `{"job":{"id":"` + gpuID + `","model":"test/base","status":"ready","job":{"kind":"simulation"},"job_state":"running","artifact_bytes":0}}`, 0},
		{"unknown kind pending", `{"job":{"id":"` + gpuID + `","model":"test/base","status":"ready","job":{"kind":"other"},"job_state":"running","artifact_bytes":0}}`, 0},
		{"secret in unknown state", `{"job":{"id":"` + gpuID + `","model":"test/base","status":"ready","job":{"kind":"train"},"job_state":"private-marker"}}`, 0},
		{"unknown rental status", `{"job":{"id":"` + gpuID + `","model":"test/base","status":"private-marker","job":{"kind":"train"},"job_state":"running"}}`, 0},
		{"failure during completion", `{"job":{"id":"` + gpuID + `","model":"test/base","status":"failed","job":{"kind":"train"},"job_state":"done","artifact_bytes":1024}}`, 0},
		{"unexpected state", `{"job":{"id":"` + gpuID + `","model":"test/base","status":"ready","job":{"kind":"train"},"job_state":"paused","artifact_bytes":0}}`, 0},
		{"missing artifact", `{"job":{"id":"` + gpuID + `","model":"test/base","status":"ready","job":{"kind":"train"},"job_state":"done","artifact_bytes":0}}`, 0},
		{"bad artifact size", `{"job":{"id":"` + gpuID + `","model":"test/base","status":"ready","job":{"kind":"train"},"job_state":"done","artifact_bytes":1000}}`, 0},
		{"invalid done kind", `{"job":{"id":"` + gpuID + `","model":"test/base","status":"ready","job":{"kind":"simulation"},"job_state":"done","artifact_bytes":1024}}`, 0},
		{"bad json", `{"job":`, 0},
		{"auth failure", `{"error":"session_expired"}`, http.StatusUnauthorized},
		{"not found", `{"error":"not_found"}`, http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gets, artifacts atomic.Int32
			sleeps := stubPublishTiming(t, 3*time.Hour, func(context.Context, time.Duration) error { return context.Canceled })
			out, err := runGPUContext(t.Context(), t, "session", func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.RequestURI() {
				case "/api/gpu/jobs/" + gpuID:
					gets.Add(1)
					if tc.status != 0 {
						w.WriteHeader(tc.status)
					}
					_, _ = fmt.Fprint(w, tc.body)
				case "/api/gpu/jobs/" + gpuID + "/artifact?part=0":
					artifacts.Add(1)
				default:
					t.Error("unexpected request")
				}
			}, "jobs", "publish", gpuID, "--wait", "--private-repo", "test/new", "--confirm", "--json")
			if err == nil || strings.Contains(err.Error(), "private-marker") || out != "" || gets.Load() != 1 || artifacts.Load() != 0 || sleeps.Load() != 0 {
				t.Fatalf("%s: out=%q err=%v gets=%d artifacts=%d sleeps=%d", tc.name, out, err, gets.Load(), artifacts.Load(), sleeps.Load())
			}
		})
	}
}

func TestGPUPublishWaitCancellationAndTimeout(t *testing.T) {
	mockPublication(t, "ok")
	t.Setenv("HF_TOKEN", "fixture-write")
	t.Run("cancel during wait", func(t *testing.T) {
		var gets, artifacts atomic.Int32
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		sleeps := stubPublishTiming(t, 3*time.Hour, func(ctx context.Context, _ time.Duration) error {
			cancel()
			return ctx.Err()
		})
		out, err := runGPUContext(ctx, t, "session", func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.RequestURI() {
			case "/api/gpu/jobs/" + gpuID:
				gets.Add(1)
				_, _ = fmt.Fprintf(w, `{"job":{"id":"%s","model":"test/base","status":"ready","job":{"kind":"train"},"job_state":"running","artifact_bytes":0}}`, gpuID)
			case "/api/gpu/jobs/" + gpuID + "/artifact?part=0":
				artifacts.Add(1)
			default:
				t.Error("unexpected request")
			}
		}, "jobs", "publish", gpuID, "--wait", "--private-repo", "test/new", "--confirm", "--json")
		if err == nil || out != "" || gets.Load() != 1 || artifacts.Load() != 0 || sleeps.Load() != 1 || !strings.Contains(err.Error(), "cancelled") {
			t.Fatalf("cancel wait: out=%q err=%v gets=%d artifacts=%d sleeps=%d", out, err, gets.Load(), artifacts.Load(), sleeps.Load())
		}
	})
	t.Run("fixed timeout", func(t *testing.T) {
		var gets, artifacts atomic.Int32
		sleeps := stubPublishTiming(t, 250*time.Millisecond, func(ctx context.Context, d time.Duration) error {
			timer := time.NewTimer(d)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-timer.C:
				return nil
			}
		})
		out, err := runGPUContext(t.Context(), t, "session", func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.RequestURI() {
			case "/api/gpu/jobs/" + gpuID:
				gets.Add(1)
				_, _ = fmt.Fprintf(w, `{"job":{"id":"%s","model":"test/base","status":"ready","job":{"kind":"train"},"job_state":"running","artifact_bytes":0}}`, gpuID)
			case "/api/gpu/jobs/" + gpuID + "/artifact?part=0":
				artifacts.Add(1)
			default:
				t.Error("unexpected request")
			}
		}, "jobs", "publish", gpuID, "--wait", "--private-repo", "test/new", "--confirm", "--json")
		if err == nil || out != "" || gets.Load() < 1 || artifacts.Load() != 0 || sleeps.Load() < 1 || !strings.Contains(err.Error(), "timed out") || !strings.Contains(err.Error(), "No repository was created") {
			t.Fatalf("timeout wait: out=%q err=%v gets=%d artifacts=%d sleeps=%d", out, err, gets.Load(), artifacts.Load(), sleeps.Load())
		}
	})
}

func TestGPUPublishWaitPublicationFailureDoesNotRetry(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("requires Python 3")
	}
	mockPublishMode(t, "exists", "['model.gguf']")
	t.Setenv("HF_TOKEN", "fixture-write")
	spec, archive := waitPublishArchive(t)
	var gets, artifacts atomic.Int32
	sleeps := stubPublishTiming(t, 3*time.Hour, nil)
	out, err := runGPUContext(t.Context(), t, "session", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.RequestURI() {
		case "/api/gpu/jobs/" + gpuID:
			gets.Add(1)
			_, _ = fmt.Fprintf(w, `{"job":{"id":"%s","model":"test/base","status":"ready","job":%s,"job_state":"done","artifact_bytes":%d}}`, gpuID, spec, len(archive))
		case "/api/gpu/jobs/" + gpuID + "/artifact?part=0":
			artifacts.Add(1)
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(archive)
		default:
			t.Error("unexpected request")
		}
	}, "jobs", "publish", gpuID, "--wait", "--private-repo", "test/new", "--confirm", "--json")
	if err == nil || out != "" || gpuFailure(err).Code != "repository_exists" || gets.Load() != 1 || artifacts.Load() != 1 || sleeps.Load() != 0 {
		t.Fatalf("publication failure retried: out=%q err=%v gets=%d artifacts=%d sleeps=%d", out, err, gets.Load(), artifacts.Load(), sleeps.Load())
	}
}
