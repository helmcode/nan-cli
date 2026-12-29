package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/helmcode/nan-cli/internal/api"
)

const (
	volumePath        = machinePath + "/volumes"
	volumeLimit int64 = 64 << 30
)

var volumeName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,62}$`)

func safeVolumeName(name string) bool {
	return volumeName.MatchString(name) && machinePathSafe(name) && !machineCredential.MatchString(name)
}

type volumeUsage struct {
	UsedBytes      int64 `json:"used_bytes"`
	AvailableBytes int64 `json:"available_bytes"`
	SessionBytes   int64 `json:"session_bytes"`
	LimitBytes     int64 `json:"limit_bytes"`
	Versions       int   `json:"versions"`
	Drafts         int   `json:"drafts"`
	LimitVersions  int   `json:"limit_versions"`
	LimitDrafts    int   `json:"limit_drafts"`
}

func (u volumeUsage) valid(listed int) bool {
	return u.LimitBytes == 100<<30 && u.UsedBytes >= 0 && u.UsedBytes <= u.LimitBytes &&
		u.SessionBytes >= 0 && u.SessionBytes <= u.UsedBytes && u.AvailableBytes == u.LimitBytes-u.UsedBytes &&
		u.LimitVersions == 128 && u.LimitDrafts == 8 && u.Versions >= listed && u.Versions <= u.LimitVersions &&
		u.Drafts >= 0 && u.Drafts <= min(u.Versions, u.LimitDrafts)
}

type volumeProfile struct {
	SnapshotBytes int64 `json:"snapshot_bytes"`
	TotalBytes    int64 `json:"total_bytes"`
	PartBytes     int   `json:"part_bytes"`
	RetentionDays int   `json:"retention_days"`
}

func (p volumeProfile) valid() bool {
	return p.SnapshotBytes == volumeLimit && p.TotalBytes == 100<<30 && p.PartBytes == api.GPUChunkSize && p.RetentionDays == 30
}

type volumeSnapshot struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	SHA256    string `json:"sha256"`
	Bytes     int64  `json:"bytes"`
	Uploaded  *int64 `json:"uploaded_bytes"`
	Complete  *bool  `json:"complete"`
	ExpiresAt string `json:"expires_at"`
}

func (v volumeSnapshot) valid(id string) bool {
	if v.Uploaded == nil || v.Complete == nil || !safeVolumeName(v.Name) || !machineTime(v.ExpiresAt) || !gpuIsolatedSHA.MatchString(v.SHA256) || v.Bytes <= 0 || v.Bytes > volumeLimit {
		return false
	}
	p := machineProject{ID: v.ID, Bytes: v.Bytes, SHA256: v.SHA256, Uploaded: *v.Uploaded, Complete: *v.Complete}
	return p.valid(id, v.SHA256, v.Bytes)
}

func (v volumeSnapshot) render(p *Printer) {
	state := "uploading"
	if *v.Complete {
		state = "complete"
	}
	p.Line(fmt.Sprintf("%s  %s  %s  %d/%d bytes  expires %s", v.ID, v.Name, state, *v.Uploaded, v.Bytes, v.ExpiresAt))
	p.Line("SHA-256 " + v.SHA256)
}

func readVolume(ctx context.Context, a *app, id string) (volumeSnapshot, error) {
	var v volumeSnapshot
	if err := a.client.GPU(ctx, http.MethodGet, volumePath+"/"+id, nil, &v); err != nil {
		return v, err
	}
	if !v.valid(id) {
		return v, machineInvalid()
	}
	return v, nil
}

func (g gpuCommands) machineVolume() *cobra.Command {
	cmd := &cobra.Command{
		Use: "volume", Short: "Keep immutable file snapshots between GPU rentals",
		Long: `Save one opaque file per snapshot. Each version has a unique ID.
Uploads and downloads run without renting a GPU. A snapshot is not a
mounted filesystem. Review files and permissions before sharing them.
Keep a local copy and the snapshot ID. Losing volume access prevents
retrieval even before expiry. Use a private directory on Windows.
Never store credentials or upload private editor installations here.`,
	}
	list := g.command("list", "List private snapshots and unfinished uploads", cobra.NoArgs, func(a *app, c *cobra.Command, _ []string) error {
		var result struct {
			Volumes []volumeSnapshot `json:"volumes"`
			Usage   *volumeUsage     `json:"usage,omitempty"`
		}
		if err := a.client.GPU(c.Context(), http.MethodGet, volumePath, nil, &result); err != nil {
			return err
		}
		if result.Volumes == nil || len(result.Volumes) > 128 || result.Usage != nil && !result.Usage.valid(len(result.Volumes)) {
			return machineInvalid()
		}
		seen := make(map[string]bool, len(result.Volumes))
		for _, v := range result.Volumes {
			if !v.valid("") || seen[v.ID] {
				return machineInvalid()
			}
			seen[v.ID] = true
		}
		if a.p.JSONMode() {
			return a.p.JSON(result)
		}
		if u := result.Usage; u != nil {
			a.p.Line(fmt.Sprintf("Private quota: %s available, %s in session snapshots. Versions %d/%d, drafts %d/%d.", machineBytes(u.AvailableBytes), machineBytes(u.SessionBytes), u.Versions, u.LimitVersions, u.Drafts, u.LimitDrafts))
		}
		if len(result.Volumes) == 0 {
			a.p.Line("No volume snapshots.")
		}
		for _, v := range result.Volumes {
			v.render(a.p)
		}
		return nil
	})
	get := g.command("get ID", "Inspect one snapshot or check upload progress", gpuIDArg, func(a *app, c *cobra.Command, args []string) error {
		v, err := readVolume(c.Context(), a, args[0])
		if err != nil {
			return err
		}
		if a.p.JSONMode() {
			return a.p.JSON(v)
		}
		v.render(a.p)
		return nil
	})
	var confirm string
	del := g.command("delete ID", "Expire one snapshot or cancel one incomplete upload", gpuIDArg, func(a *app, c *cobra.Command, args []string) error {
		if confirm != args[0] {
			return gpuInvalid("review volume get ID and repeat the same snapshot ID in --confirm ID")
		}
		var v volumeSnapshot
		if err := a.client.GPU(c.Context(), http.MethodDelete, volumePath+"/"+confirm, nil, &v); err != nil {
			return err
		}
		if !v.valid(confirm) {
			return machineInvalid()
		}
		if a.p.JSONMode() {
			return a.p.JSON(v)
		}
		a.p.Success("Expired volume snapshot %s", v.ID)
		return nil
	})
	del.Flags().StringVar(&confirm, "confirm", "", "repeat the exact ID to confirm removal")
	cmd.AddCommand(list, get, del, g.volumePush(), g.volumePull(), g.volumeStage())
	return cmd
}

// A short key or token fragment is common in multi-GiB binary snapshots.
// Use stricter evidence here only. Project archives and labels retain their
// existing checks. JWT headers must begin with the exact base64 prefix.
var volumeCredential = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(?:bearer[[:space:]]+|nan_session=|nan_pat_|hf_[a-z0-9]{20,}|sk-[a-z0-9_-]{20,}|(?-i:eyJ)[a-z0-9_-]{10,}\.[a-z0-9_-]{10,}\.)|ngpu_[a-f0-9]{16,}`)

func volumeHasSecret(data []byte) bool {
	for _, prefix := range []string{"-----BEGIN ", "AKIA", "ASIA", "ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_"} {
		if bytes.Contains(data, []byte(prefix)) && machineSecretText.Match(data) {
			return true
		}
	}
	// Check three ASCII bytes first. Lowercasing arbitrary binary as UTF-8
	// would allocate a second (potentially expanded) buffer for each window.
	for i := 2; i < len(data); i++ {
		prev := data[i-2 : i]
		switch data[i] {
		case '_': // nan_, ngpu_, hf_
			if !bytes.EqualFold(prev, []byte("an")) && !bytes.EqualFold(prev, []byte("pu")) && !bytes.EqualFold(prev, []byte("hf")) {
				continue
			}
		case '-':
			if !bytes.EqualFold(prev, []byte("sk")) {
				continue
			}
		case 'A', 'a':
			if !bytes.EqualFold(prev, []byte("be")) {
				continue
			}
		case 'J':
			if !bytes.Equal(prev, []byte("ey")) {
				continue
			}
		default:
			continue
		}
		return volumeCredential.Match(data)
	}
	return false
}

// Only interactive terminals see periodic byte counts. Never print a path,
// a snapshot label or unverified contents in progress messages.
type volumeProgress struct {
	out         io.Writer
	phase       string
	done, total int64
	next        time.Time
}

func newVolumeProgress(p *Printer, phase string, total, initial int64) *volumeProgress {
	v := &volumeProgress{phase: phase, total: total}
	if total > api.GPUChunkSize && initial < total && p.Interactive() && !p.JSONMode() && p.errOut != nil && toTerminal(p.errOut) {
		v.out = p.errOut
		v.update(initial)
	}
	return v
}

func (v *volumeProgress) update(done int64) {
	v.done = done
	if v.out == nil || time.Now().Before(v.next) {
		return
	}
	_, _ = fmt.Fprintf(v.out, "%s snapshot %d%% (%s of %s)\n", v.phase, 100*done/v.total, machineBytes(done), machineBytes(v.total))
	v.next = time.Now().Add(10 * time.Second)
}

func (v *volumeProgress) Write(data []byte) (int, error) {
	v.update(v.done + int64(len(data)))
	return len(data), nil
}

// Keep one digest per block (at most 256 KiB) and verify each block again
// just before sending. A second 64 GiB copy is unnecessary. A local change
// cannot upload bytes outside the file the caller approved.
func indexVolume(ctx context.Context, f *os.File, size int64, digest string, buf []byte, progress *volumeProgress) ([][sha256.Size]byte, error) {
	hashes := make([][sha256.Size]byte, 0, (size+api.GPUChunkSize-1)/api.GPUChunkSize)
	var scan machineSecretScan
	all := sha256.New()
	for start := int64(0); start < size; start += api.GPUChunkSize {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		part := buf[:min(int64(len(buf)), size-start)]
		if _, err := f.ReadAt(part, start); err != nil {
			return nil, gpuInvalid("cannot read the full snapshot")
		}
		if scan.contains(part, volumeHasSecret) {
			return nil, gpuProblem("possible_secret", "possible credentials in snapshot, nothing uploaded. Remove secrets and review the file before retrying", nil)
		}
		_, _ = all.Write(part)
		hashes = append(hashes, sha256.Sum256(part))
		progress.update(start + int64(len(part)))
	}
	if hex.EncodeToString(all.Sum(nil)) != digest {
		return nil, gpuProblem("digest_mismatch", "file differs from the reviewed SHA-256, nothing uploaded", nil)
	}
	return hashes, nil
}

func volumeInterrupted(err error, id string) error {
	if !api.MachineReadTransient(err) && !errors.Is(err, api.ErrSessionExpired) && !errors.Is(err, context.Canceled) {
		return err
	}
	d := gpuFailure(err)
	d.Message += ". Retry the original volume push on the same account with --resume " + id
	return &gpuReportedError{diagnostic: d, cause: fmt.Errorf("%w. Retry volume push with --resume %s", err, id)}
}

func pushVolume(ctx context.Context, a *app, path, name, digest, resume string) (volumeSnapshot, error) {
	var v volumeSnapshot
	if base := filepath.Base(path); !machinePathSafe(base) || machineCredential.MatchString(base) {
		return v, gpuInvalid("select a non-hidden file with a safe filename. Review it for private data before upload")
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() < 1 || info.Size() > volumeLimit {
		return v, gpuInvalid("select a regular file from 1 byte to 64 GiB, without symlinks")
	}
	f, err := os.Open(path) //nolint:gosec // G304: the caller selects a reviewed file. Check its identity and every byte before upload.
	if err != nil {
		return v, gpuInvalid("cannot open the snapshot")
	}
	defer func() { _ = f.Close() }()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) || !volumeSingleLink(f, opened) || info.Size() != opened.Size() {
		return v, gpuInvalid("select a regular snapshot file without links and keep it unchanged during upload")
	}
	caps, err := gpuMachineCaps(ctx, a)
	if err != nil {
		return v, err
	}
	if !*caps.Available || caps.VolumeStorage == nil {
		return v, gpuProblem("storage_unavailable", "volume storage unavailable. Check nan gpu machines capabilities", nil)
	}
	size := info.Size()
	buf := make([]byte, min(int64(api.GPUChunkSize), size))
	hashes, err := indexVolume(ctx, f, size, digest, buf, newVolumeProgress(a.p, "Scanning", size, 0))
	if err != nil {
		return v, err
	}
	if resume == "" {
		err = a.client.GPU(ctx, http.MethodPost, volumePath, map[string]any{"name": name, "sha256": digest, "bytes": size, "accept_external": true}, &v)
	} else {
		v, err = readVolume(ctx, a, resume)
	}
	if err != nil {
		return v, err
	}
	matches := func(s volumeSnapshot, id string) bool {
		return s.valid(id) && s.SHA256 == digest && s.Name == name && s.Bytes == size
	}
	if !matches(v, resume) {
		return v, machineInvalid()
	}
	prefix := volumePath + "/" + v.ID
	progress := newVolumeProgress(a.p, "Uploading", size, *v.Uploaded)
	for *v.Uploaded < size {
		offset := *v.Uploaded
		index := offset / api.GPUChunkSize
		part := buf[:min(int64(len(buf)), size-offset)]
		if _, err = f.ReadAt(part, offset); err != nil || sha256.Sum256(part) != hashes[index] {
			return v, gpuProblem("digest_mismatch", "file changed during upload. Restore the reviewed file and resume with --resume "+v.ID, nil)
		}
		var next volumeSnapshot
		if err = a.client.GPU(ctx, http.MethodPut, prefix+"/parts/"+strconv.FormatInt(index, 10), part, &next); err != nil {
			return v, volumeInterrupted(err, v.ID)
		}
		if !matches(next, v.ID) || *next.Uploaded != offset+int64(len(part)) {
			return v, machineInvalid()
		}
		v = next
		progress.update(*v.Uploaded)
	}
	if *v.Complete {
		return v, nil
	}
	var final volumeSnapshot
	if err = a.client.GPU(ctx, http.MethodPost, prefix+"/finish", struct{}{}, &final); err != nil {
		return v, volumeInterrupted(err, v.ID)
	}
	if !matches(final, v.ID) || !*final.Complete {
		return v, machineInvalid()
	}
	return final, nil
}

func (g gpuCommands) volumePush() *cobra.Command {
	var name, digest, resume string
	var accept bool
	cmd := g.command("push FILE", "Save a reviewed file as a private snapshot without renting a GPU", cobra.ExactArgs(1), func(a *app, c *cobra.Command, args []string) error {
		if !accept || !gpuIsolatedSHA.MatchString(digest) || !safeVolumeName(name) {
			return gpuInvalid("supply a safe --name, --sha256 HEX and --accept-external. Review the file for secrets before upload")
		}
		if c.Flags().Changed("resume") && !validGPUID(resume) {
			return gpuInvalid("--resume requires a snapshot ID")
		}
		v, err := pushVolume(c.Context(), a, args[0], name, digest, resume)
		if err != nil {
			return err
		}
		if a.p.JSONMode() {
			return a.p.JSON(v)
		}
		v.render(a.p)
		return nil
	})
	cmd.Flags().StringVar(&name, "name", "", "1 to 63 ASCII letters, digits, hyphens or underscores, starting with a letter or digit")
	cmd.Flags().StringVar(&digest, "sha256", "", "required lowercase SHA-256 of the reviewed file")
	cmd.Flags().BoolVar(&accept, "accept-external", false, "approve storage outside your device after reviewing the file and your rights to share it")
	cmd.Flags().StringVar(&resume, "resume", "", "continue an upload by snapshot ID with the original name and digest")
	return cmd
}

// A retry reads contiguous private segments. The destination is still a new
// file. Never append to, replace or unlink an existing path, even a partial.
func volumeSegment(out, id string, start int64) string {
	return out + "." + id + ".part-" + strconv.FormatInt(start, 10)
}

func replayVolume(ctx context.Context, out string, v volumeSnapshot, dst io.Writer) (int64, error) {
	var offset int64
	for {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		path := volumeSegment(out, v.ID, offset)
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			return offset, nil
		}
		if err != nil || !info.Mode().IsRegular() || runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 || info.Size() < 1 || info.Size()%api.GPUChunkSize != 0 || info.Size() >= v.Bytes-offset {
			return 0, gpuInvalid("unsafe or incomplete volume segment. Retry without --resume")
		}
		f, err := os.Open(path) //nolint:gosec // G304: read-only private segment beside the requested destination.
		if err != nil {
			return 0, gpuInvalid("cannot open volume segment")
		}
		opened, err := f.Stat()
		if err != nil || !os.SameFile(info, opened) || !volumeSingleLink(f, opened) || opened.Size() != info.Size() {
			_ = f.Close()
			return 0, gpuInvalid("volume segment changed. Retry without --resume")
		}
		_, err = io.CopyN(dst, f, info.Size())
		_ = f.Close()
		if err != nil {
			return 0, gpuInvalid("cannot copy volume segment")
		}
		offset += info.Size()
	}
}

func pullVolume(ctx context.Context, a *app, f *os.File, out string, v volumeSnapshot, resume bool) error {
	h := sha256.New()
	dst := io.MultiWriter(f, h)
	var offset int64
	if resume {
		start, err := replayVolume(ctx, out, v, dst)
		if err != nil {
			return err
		}
		offset = start
	}
	if err := a.client.GPUMachineVolume(ctx, v.ID, v.Bytes, offset, io.MultiWriter(dst, newVolumeProgress(a.p, "Downloading", v.Bytes, offset))); err != nil {
		if !resume || !api.MachineReadTransient(err) && !errors.Is(err, api.ErrSessionExpired) && !errors.Is(err, context.Canceled) {
			return err
		}
		end, seekErr := f.Seek(0, io.SeekCurrent)
		if seekErr != nil || end <= offset || end >= v.Bytes || end%api.GPUChunkSize != 0 {
			return err
		}
		segment := volumeSegment(out, v.ID, offset)
		if saveErr := gpuSave(segment, func(part *os.File) error {
			_, e := io.CopyN(part, io.NewSectionReader(f, offset, end-offset), end-offset)
			return e
		}); saveErr != nil {
			return saveErr
		}
		d := gpuFailure(err)
		d.Message += ". Saved complete parts beside --out. Repeat the same volume pull with --resume"
		return &gpuReportedError{diagnostic: d, cause: fmt.Errorf("%w. Saved complete parts. Retry with --resume", err)}
	}
	if hex.EncodeToString(h.Sum(nil)) != v.SHA256 {
		return gpuProblem("digest_mismatch", "snapshot integrity check failed. Retry without --resume", nil)
	}
	return nil
}

func (g gpuCommands) volumePull() *cobra.Command {
	var out string
	var resume bool
	cmd := g.command("pull ID", "Verify and save a snapshot without unpacking it", gpuIDArg, func(a *app, c *cobra.Command, args []string) error {
		if strings.HasPrefix(out, "-") {
			return gpuInvalid("--out must name a new file")
		}
		var v volumeSnapshot
		err := gpuSave(out, func(f *os.File) error {
			var err error
			v, err = readVolume(c.Context(), a, args[0])
			if err != nil {
				return err
			}
			if !*v.Complete {
				return gpuProblem("incomplete_upload", "finish the upload before downloading this snapshot", nil)
			}
			return pullVolume(c.Context(), a, f, out, v, resume)
		})
		if err != nil {
			return err
		}
		if a.p.JSONMode() {
			return a.p.JSON(v)
		}
		a.p.Success("Saved untrusted snapshot %s (%d bytes), SHA-256 %s", v.ID, v.Bytes, v.SHA256)
		if resume {
			a.p.Note("After verification, remove any OUT.ID.part-OFFSET files from interrupted transfers.")
		}
		return nil
	})
	cmd.Flags().StringVar(&out, "out", "", "a new private file in a trusted directory")
	cmd.Flags().BoolVar(&resume, "resume", false, "keep complete blocks after a network interruption and reuse private OUT.ID.part-OFFSET files")
	return cmd
}

// Stage a canonical Machines project without downloading the snapshot. Its
// digest must come from the original reviewed pack, never from volume get.
func (g gpuCommands) volumeStage() *cobra.Command {
	var digest, resume string
	var accept bool
	cmd := g.command("stage ID", "Copy a reviewed Machines archive to a project without downloading or renting", gpuIDArg, func(a *app, c *cobra.Command, args []string) error {
		if !accept || !gpuIsolatedSHA.MatchString(digest) {
			return gpuInvalid("review the original pack and supply --sha256 HEX and --accept-external. " + machineWarning)
		}
		if c.Flags().Changed("resume") && !validGPUID(resume) {
			return gpuInvalid("--resume requires the destination project ID")
		}
		ctx := c.Context()
		caps, err := gpuMachineCaps(ctx, a)
		if err != nil {
			return machineTransferAuth(err, resume, "volume stage")
		}
		if !*caps.Available || caps.VolumeStorage == nil {
			return gpuProblem("storage_unavailable", "volume storage unavailable. Check nan gpu machines capabilities", nil)
		}
		v, err := readVolume(ctx, a, args[0])
		if err != nil {
			return machineTransferAuth(err, resume, "volume stage")
		}
		if !*v.Complete || v.SHA256 != digest || v.Bytes < 2048 || v.Bytes%512 != 0 || v.Bytes > caps.projectLimit() {
			return gpuInvalid("use a complete snapshot of an approved Machines pack within the project size limit and its original SHA-256")
		}
		project, err := transferMachine(ctx, a, v.Bytes, digest, resume, "volume stage", func(p machineProject, index string, _ int64, next *machineProject) error {
			return a.client.GPU(ctx, http.MethodPut, volumePath+"/"+v.ID+"/projects/"+p.ID+"/parts/"+index, nil, next)
		})
		if err != nil {
			if resume == "" {
				resume = project.ID
			}
			return machineTransferAuth(err, resume, "volume stage")
		}
		if a.p.JSONMode() {
			return a.p.JSON(project)
		}
		a.p.Success("Staged project %s (%d bytes), SHA-256 %s", project.ID, project.Bytes, project.SHA256)
		a.p.Note("No rental yet. Review the project ID, digest, runtime and storage before requesting a quote.")
		return nil
	})
	cmd.Flags().StringVar(&resume, "resume", "", "continue staging by destination project ID")
	cmd.Flags().StringVar(&digest, "sha256", "", "required lowercase SHA-256 of the original reviewed Machines pack")
	cmd.Flags().BoolVar(&accept, "accept-external", false, machineWarning)
	return cmd
}
