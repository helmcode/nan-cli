package cli

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/helmcode/nan-cli/internal/api"
)

const maxMachineFiles = 4096

type machineManifest struct {
	LocalOnly bool     `json:"local_only"`
	Files     []string `json:"files"`
	Bytes     int64    `json:"bytes"`
	SHA256    string   `json:"sha256"`
}

type machineProject struct {
	ID       string `json:"id"`
	SHA256   string `json:"sha256"`
	Bytes    int64  `json:"bytes"`
	Uploaded int64  `json:"uploaded_bytes"`
	Complete bool   `json:"complete"`
}

func machineProjectError() error {
	return gpuProblem("invalid_project", "use a reviewed project with a nonempty main.py, safe paths and no hidden files, links or credentials (4096 files, 512 MiB packed by default, 4 GiB with --storage medium-v1, --storage large-v1 or --storage xlarge-v1)", nil)
}

var (
	// Compressed assets may contain a bare marker. Match a substantial
	// prefix of a GPU key even when it follows another binary byte.
	machineCredential = regexp.MustCompile(gpuRedactionPattern + `|ngpu_[a-f0-9]{16,}`)
	machineName       = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]*$`)
	machineSecretName = regexp.MustCompile(`(?i)^(id_(rsa|dsa|ecdsa|ed25519)|credentials|secrets?|tokens?|passwords?|service[_-]?account|kubeconfig)([.\-_]|$)|[.](pem|key|p12|pfx|env|kdbx)$`)
	machineSecretText = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----|(?:AKIA|ASIA)[A-Z0-9]{16}|gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}`)
)

func machinePathSafe(name string) bool {
	if len(name) > 100 || gpuCredential.MatchString(name) || machineSecretText.MatchString(name) {
		return false
	}
	for part := range strings.SplitSeq(name, "/") {
		if !machineName.MatchString(part) || machineSecretName.MatchString(part) {
			return false
		}
	}
	return true
}

// Only run the more expensive regular expressions on blocks with a matching
// prefix. Binary datasets may occupy hundreds of MiB.
func machineHasSecret(data []byte) bool {
	for _, prefix := range []string{"-----BEGIN ", "AKIA", "ASIA", "ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_"} {
		if bytes.Contains(data, []byte(prefix)) && machineSecretText.Match(data) {
			return true
		}
	}
	lower := bytes.ToLower(data)
	for _, prefix := range []string{"bearer", "nan_session=", "nan_pat_", "ngpu_", "hf_", "sk-", "eyj"} {
		if bytes.Contains(lower, []byte(prefix)) && machineCredential.Match(data) {
			return true
		}
	}
	return false
}

// Pack and verify uploads using the exact same canonical USTAR encoding.
// Fixed metadata also keeps local usernames, timestamps and modes private.
func machineEntry(tw *tar.Writer, name string, size int64, src io.Reader) error {
	if name == "main.py" && size == 0 {
		return machineProjectError()
	}
	return machineTarEntry(tw, name, size, api.GPUMachineLargeBytes, src, machineProjectError(), true)
}

// machineTarEntry writes one canonical USTAR record. Projects are scanned for
// recognizable credentials; reusable datasets may hold arbitrary binary data.
func machineTarEntry(tw *tar.Writer, name string, size, limit int64, src io.Reader, invalid error, scan bool) error {
	if !machinePathSafe(name) || size < 0 || size > limit {
		return invalid
	}
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Typeflag: tar.TypeReg, Format: tar.FormatUSTAR, Size: size}); err != nil {
		return invalid
	}
	if !scan {
		return copyMachineEntry(tw, size, src, invalid)
	}
	return scanMachineEntry(tw, name, size, src, machineHasSecret)
}

func copyMachineEntry(dst io.Writer, size int64, src io.Reader, invalid error) error {
	if n, err := io.CopyN(dst, src, size); err != nil || n != size {
		return invalid
	}
	if n, err := src.Read(make([]byte, 1)); n != 0 || err != io.EOF {
		return invalid
	}
	return nil
}

const (
	machineScanSize    = 64 << 10
	machineScanOverlap = 256
)

// Carry enough context to detect credentials split across scan windows
// and upload parts. Each file starts with an empty scanner.
type machineSecretScan struct {
	buf  [machineScanSize + machineScanOverlap + 2]byte
	tail int
}

func (s *machineSecretScan) contains(data []byte, hasSecret func([]byte) bool) bool {
	for len(data) > 0 {
		n := min(machineScanSize, len(data))
		copy(s.buf[s.tail:], data[:n])
		window := s.buf[:s.tail+n]
		if hasSecret(window) {
			return true
		}
		// Once we cut away the start of the file, keep the real byte
		// before the overlap. Prefix that byte with a non-delimiter
		// that starts no marker, so ^ cannot turn "mask-" into "sk-".
		const keep = machineScanOverlap + 1
		s.tail = len(window)
		if len(window) > keep {
			s.tail = 1 + copy(s.buf[1:], window[len(window)-keep:])
			s.buf[0] = 'x'
		}
		data = data[n:]
	}
	return false
}

func scanMachineEntry(dst io.Writer, name string, size int64, src io.Reader, hasSecret func([]byte) bool) error {
	buf := make([]byte, machineScanSize)
	var scan machineSecretScan
	for size > 0 {
		block := buf[:min(int64(len(buf)), size)]
		if _, err := io.ReadFull(src, block); err != nil {
			return machineProjectError()
		}
		if scan.contains(block, hasSecret) {
			return gpuProblem("possible_secret", "possible credentials in "+name+". Remove secrets and review all files before packing or uploading", nil)
		}
		if _, err := dst.Write(block); err != nil {
			return machineProjectError()
		}
		size -= int64(len(block))
	}
	if n, err := src.Read(buf[:1]); n != 0 || err != io.EOF {
		return machineProjectError()
	}
	return nil
}

// machinePackOptions selects what an archive must contain and whether its
// contents are scanned. Datasets hold raw data and never require main.py.
type machinePackOptions struct {
	invalid error
	limit   int64
	main    bool
	scan    bool
	// explain names the rule a dataset archive broke. A project keeps the
	// single generic error because its caller reviews the tree first.
	explain bool
}

func (o machinePackOptions) reject(name, rule string) error {
	if !o.explain {
		return o.invalid
	}
	return gpuProblem("invalid_dataset", rule+": "+name, nil)
}

// rejectPath names the rule a rejected dataset path broke, so pack can say
// which file to rename, hide or remove instead of returning one vague error.
func (o machinePackOptions) rejectPath(name string) error {
	if !o.explain {
		return o.invalid
	}
	if len(name) > 100 {
		return o.reject(name, "path longer than 100 bytes is not allowed in dataset archive")
	}
	for part := range strings.SplitSeq(name, "/") {
		if strings.HasPrefix(part, ".") {
			return o.reject(name, "hidden path not allowed in dataset archive")
		}
		if !machineName.MatchString(part) {
			return o.reject(name, "path contains unsupported characters (use ASCII letters, digits, _, ., -)")
		}
	}
	return o.reject(name, "path is not allowed in dataset archive (names that resemble credentials are rejected)")
}

func packMachine(root *os.Root, f *os.File, limit int64) (machineManifest, error) {
	return packMachineTree(root, f, machinePackOptions{invalid: machineProjectError(), limit: limit, main: true, scan: true})
}

func packMachineTree(root *os.Root, f *os.File, o machinePackOptions) (machineManifest, error) {
	var result machineManifest
	var total int64 = 1024
	err := fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return o.invalid
		}
		if name == "." {
			return nil
		}
		if !machinePathSafe(name) {
			return o.rejectPath(name)
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return o.invalid
		}
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			return o.reject(name, "symlinks are not allowed in dataset archive")
		case !info.Mode().IsRegular():
			return o.reject(name, "only regular files are allowed in dataset archive")
		case !machineSingleLink(info):
			return o.reject(name, "hard links are not allowed in dataset archive")
		case info.Size() > o.limit:
			return o.reject(name, "dataset entry exceeds the "+machineBytes(o.limit)+" archive limit")
		case len(result.Files) >= maxMachineFiles:
			return o.reject(name, "dataset archive is limited to 4096 files")
		}
		total += 512 + (info.Size()+511)/512*512
		if total > o.limit {
			return o.reject(name, "dataset archive is limited to "+machineBytes(o.limit)+" including headers")
		}
		result.Files = append(result.Files, name)
		return nil
	})
	if err != nil {
		return result, err
	}
	if len(result.Files) == 0 {
		if o.explain {
			return result, gpuProblem("invalid_dataset", "dataset archive has no files: add at least one regular file", nil)
		}
		return result, o.invalid
	}
	if o.main && !slices.Contains(result.Files, "main.py") {
		return result, o.invalid
	}
	slices.Sort(result.Files)
	h := sha256.New()
	tw := tar.NewWriter(io.MultiWriter(f, h))
	remaining := total - 1024
	for _, name := range result.Files {
		info, err := root.Lstat(filepath.FromSlash(name))
		if err != nil || !info.Mode().IsRegular() {
			return result, o.invalid
		}
		src, err := root.Open(filepath.FromSlash(name))
		if err != nil {
			return result, o.invalid
		}
		opened, err := src.Stat()
		if err != nil || !os.SameFile(info, opened) || !machineSingleLink(opened) || opened.Size() > remaining-512 ||
			o.main && name == "main.py" && opened.Size() == 0 {
			_ = src.Close()
			return result, o.invalid
		}
		remaining -= 512 + (opened.Size()+511)/512*512
		err = machineTarEntry(tw, name, opened.Size(), o.limit, src, o.invalid, o.scan)
		_ = src.Close()
		if err != nil {
			return result, err
		}
	}
	if err := tw.Close(); err != nil {
		return result, o.invalid
	}
	info, err := f.Stat()
	if err != nil || info.Size() != total {
		return result, o.invalid
	}
	result.LocalOnly = true
	result.Bytes = total
	result.SHA256 = hex.EncodeToString(h.Sum(nil))
	return result, nil
}

func (g gpuCommands) machinePack() *cobra.Command {
	var out, storage string
	cmd := &cobra.Command{
		Use: "pack DIRECTORY", Short: "Prepare a private machine project offline, without uploading or executing files",
		Long: `Package every regular file in a trusted, isolated directory containing main.py.
Review the manifest and source before upload. Common credential patterns are
rejected but this cannot detect every secret. Use Linux or macOS and choose
an output path outside the source directory. The default limit is 512 MiB.
Use --storage medium-v1, --storage large-v1 or --storage xlarge-v1 for up to
4 GiB. Check capabilities before upload and repeat the storage option when
requesting a quote.`,
		Annotations: map[string]string{"local-only": "true"},
		Args: func(c *cobra.Command, args []string) error {
			if err := validateMachineStorage(c, storage); err != nil {
				return err
			}
			if len(args) != 1 || out == "" || strings.HasPrefix(out, "-") {
				return gpuInvalid("provide a trusted project directory and --out NEW.tar outside the project")
			}
			return nil
		},
		RunE: func(_ *cobra.Command, args []string) error {
			if runtime.GOOS == "windows" {
				return gpuProblem("unsupported_platform", "pack projects on Linux or macOS", nil)
			}
			info, err := os.Lstat(filepath.Clean(args[0]))
			if err != nil || !info.IsDir() {
				return machineProjectError()
			}
			root, err := os.OpenRoot(filepath.Clean(args[0]))
			if err != nil {
				return machineProjectError()
			}
			defer func() { _ = root.Close() }()
			opened, err := root.Stat(".")
			if err != nil || !os.SameFile(info, opened) {
				return machineProjectError()
			}
			limit := int64(machineMaxBytes)
			if storage != "" {
				limit = api.GPUMachineLargeBytes
			}
			var result machineManifest
			if err := gpuSave(out, func(f *os.File) error {
				result, err = packMachine(root, f, limit)
				return err
			}); err != nil {
				return err
			}
			a := g()
			if a.p.JSONMode() {
				return a.p.JSON(result)
			}
			a.p.Line("Files in this local project:")
			for _, name := range result.Files {
				a.p.Line("  " + name)
			}
			a.p.Success("Packed %d bytes, SHA-256 %s", result.Bytes, result.SHA256)
			a.p.Note("Nothing uploaded or executed. Review all files before upload. %s", machineWarning)
			return nil
		},
	}
	cmd.Flags().StringVar(&storage, "storage", "", "opt into medium-v1, large-v1 or xlarge-v1 for projects up to 4 GiB. Repeat on quote")
	cmd.Flags().StringVar(&out, "out", "", "a new private archive outside the directory")
	return cmd
}

// Re-encode into a private snapshot. Comparing both digests rejects links,
// alternate metadata, hidden extra records and any changes since review.
// The upload never reopens the caller's path after verification.
func snapshotMachine(path, digest string, f *os.File, limit int64) (int64, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > api.GPUMachineLargeBytes {
		return 0, machineProjectError()
	}
	if info.Size() > limit {
		return 0, gpuProblem("storage_unavailable", "this project exceeds the available size limit. Over 512 MiB requires medium-v1, large-v1 or xlarge-v1. Check nan gpu machines capabilities", nil)
	}
	src, err := os.Open(path) //nolint:gosec // G304: the caller selects a reviewed archive.
	if err != nil {
		return 0, machineProjectError()
	}
	defer func() { _ = src.Close() }()
	opened, err := src.Stat()
	if err != nil || !os.SameFile(info, opened) || opened.Size() != info.Size() {
		return 0, machineProjectError()
	}
	original, canonical := sha256.New(), sha256.New()
	limited := &io.LimitedReader{R: src, N: info.Size() + 1}
	tr := tar.NewReader(io.TeeReader(limited, original))
	tw := tar.NewWriter(io.MultiWriter(f, canonical))
	var previous string
	var main bool
	for count := 0; ; count++ {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil || count >= maxMachineFiles || h.Typeflag != tar.TypeReg || h.Format != tar.FormatUSTAR || h.Name <= previous {
			return 0, machineProjectError()
		}
		if err := machineEntry(tw, h.Name, h.Size, tr); err != nil {
			return 0, err
		}
		previous = h.Name
		main = main || h.Name == "main.py"
	}
	if !main || limited.N != 1 || tw.Close() != nil || !bytes.Equal(original.Sum(nil), canonical.Sum(nil)) || hex.EncodeToString(canonical.Sum(nil)) != digest {
		return 0, machineProjectError()
	}
	return info.Size(), nil
}

func (p machineProject) valid(id, digest string, size int64) bool {
	return validGPUID(p.ID) && (id == "" || id == p.ID) && p.SHA256 == digest && p.Bytes == size && p.Uploaded >= 0 && p.Uploaded <= size &&
		(p.Uploaded == size || !p.Complete && p.Uploaded%api.GPUChunkSize == 0)
}

func machineTransferAuth(err error, projectID, command string) error {
	if !errors.Is(err, api.ErrSessionExpired) || !validGPUID(projectID) {
		return err
	}
	d := gpuFailure(err)
	d.ProjectID = projectID
	d.Message = "session expired. Run nan auth login for the same account, then retry the original " + command + " with --resume " + projectID
	return &gpuReportedError{diagnostic: d, cause: fmt.Errorf("%w. Resume the original %s for the same account with --resume %s", err, command, projectID)}
}

func uploadMachine(ctx context.Context, a *app, f *os.File, size int64, digest, resume string) (machineProject, error) {
	buf := make([]byte, api.GPUChunkSize)
	return transferMachine(ctx, a, size, digest, resume, "upload", func(p machineProject, index string, n int64, next *machineProject) error {
		part := buf[:n]
		if _, err := f.ReadAt(part, p.Uploaded); err != nil {
			return err
		}
		return a.client.GPU(ctx, http.MethodPut, machinePath+"/projects/"+p.ID+"/parts/"+index, part, next)
	})
}

// A local upload and a server-side snapshot copy must agree on every
// acknowledged offset and on the identity of the finished project.
func transferMachine(ctx context.Context, a *app, size int64, digest, resume, command string, put func(machineProject, string, int64, *machineProject) error) (machineProject, error) {
	var p machineProject
	path := machinePath + "/projects"
	var err error
	if resume == "" {
		err = a.client.GPU(ctx, http.MethodPost, path, map[string]any{"sha256": digest, "bytes": size, "accept_external": true}, &p)
	} else {
		err = a.client.GPU(ctx, http.MethodGet, path+"/"+resume, nil, &p)
	}
	if err != nil {
		return p, err
	}
	if !p.valid(resume, digest, size) {
		return p, machineInvalid()
	}
	path += "/" + p.ID
	fail := func(err error) error {
		if !gpuOutcomeUnknown(err) && gpuFailure(err).Status != http.StatusTooManyRequests {
			return err
		}
		msg := "transfer interrupted. Retry the same " + command + " with --resume " + p.ID + " and the original SHA-256"
		return &gpuReportedError{diagnostic: gpuDiagnostic{Code: "upload_interrupted", Message: msg, ProjectID: p.ID}, cause: errors.New(msg)}
	}
	for p.Uploaded < size {
		n := min(int64(api.GPUChunkSize), size-p.Uploaded)
		var next machineProject
		if err := put(p, strconv.FormatInt(p.Uploaded/api.GPUChunkSize, 10), n, &next); err != nil {
			return p, fail(err)
		}
		if !next.valid(p.ID, digest, size) || next.Uploaded != p.Uploaded+n {
			return p, machineInvalid()
		}
		p = next
	}
	if p.Complete {
		return p, nil
	}
	var final machineProject
	if err := a.client.GPU(ctx, http.MethodPost, path+"/finish", struct{}{}, &final); err != nil {
		return p, fail(err)
	}
	if !final.valid(p.ID, digest, size) || !final.Complete {
		return p, machineInvalid()
	}
	return final, nil
}

func (caps machineCapabilities) projectLimit() int64 {
	limit := int64(machineMaxBytes)
	for _, profile := range []*machineStorageProfile{caps.MediumStorage, caps.LargeStorage, caps.XLargeStorage} {
		if profile != nil {
			limit = max(limit, profile.ProjectBytes)
		}
	}
	return limit
}

func (g gpuCommands) machineUpload() *cobra.Command {
	var resume, digest string
	var accept bool
	cmd := g.command("upload PROJECT.tar", "Upload an approved project without starting a GPU", cobra.ExactArgs(1), func(a *app, c *cobra.Command, args []string) error {
		if !accept || !gpuIsolatedSHA.MatchString(digest) {
			return gpuInvalid("review pack output and supply --sha256 HEX and --accept-external. " + machineWarning)
		}
		if c.Flags().Changed("resume") && !validGPUID(resume) {
			return gpuInvalid("--resume requires a project ID")
		}
		caps, err := gpuMachineCaps(c.Context(), a)
		if err != nil {
			return machineTransferAuth(err, resume, "upload")
		}
		if !*caps.Available {
			return gpuProblem("machines_unavailable", "GPU Machines unavailable, nothing uploaded", nil)
		}
		f, err := os.CreateTemp("", "nan-project-*")
		if err != nil {
			return machineProjectError()
		}
		defer func() { _ = f.Close(); _ = os.Remove(f.Name()) }()
		size, err := snapshotMachine(args[0], digest, f, caps.projectLimit())
		if err != nil {
			return err
		}
		project, err := uploadMachine(c.Context(), a, f, size, digest, resume)
		if err != nil {
			if resume != "" {
				return machineTransferAuth(err, resume, "upload")
			}
			return machineTransferAuth(err, project.ID, "upload")
		}
		if a.p.JSONMode() {
			return a.p.JSON(project)
		}
		a.p.Success("Uploaded %d bytes, SHA-256 %s", project.Bytes, project.SHA256)
		storageFlag := ""
		if project.Bytes > machineMaxBytes {
			switch {
			case caps.MediumStorage != nil && project.Bytes <= caps.MediumStorage.ProjectBytes:
				storageFlag = " --storage medium-v1"
			case caps.LargeStorage != nil && project.Bytes <= caps.LargeStorage.ProjectBytes:
				storageFlag = " --storage large-v1"
			case caps.XLargeStorage != nil:
				storageFlag = " --storage xlarge-v1"
			default:
				storageFlag = " --storage large-v1"
			}
		}
		a.p.Note("No rental yet. Price with nan gpu machines quote %s --minutes N%s", project.ID, storageFlag)
		return nil
	})
	cmd.Flags().StringVar(&resume, "resume", "", "continue an interrupted upload by project ID")
	cmd.Flags().StringVar(&digest, "sha256", "", "required lowercase SHA-256 of the reviewed archive")
	cmd.Flags().BoolVar(&accept, "accept-external", false, machineWarning)
	return cmd
}
