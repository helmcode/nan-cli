package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/spf13/cobra"
	"golang.org/x/text/unicode/norm"

	"github.com/helmcode/nan-cli/internal/api"
)

type sessionSnapshot struct {
	Format    string `json:"format"`
	Bytes     int64  `json:"bytes"`
	SHA256    string `json:"sha256"`
	PartBytes int    `json:"part_bytes"`
	ExpiresAt string `json:"expires_at"`
}

const snapshotOverhead = 11 + sha256.Size

func (g gpuCommands) sessionDownload() *cobra.Command {
	var out, dest string
	cmd := g.command("download RENTAL_ID", "Verify and save the session's latest snapshot without renting a GPU", gpuIDArg, func(a *app, c *cobra.Command, args []string) error {
		if c.Flags().Changed("extract") {
			if _, err := os.Lstat(dest); !os.IsNotExist(err) || !safeBundlePath(dest) || filepath.Clean(dest) == filepath.Clean(out) {
				return gpuInvalid("--extract must name a new directory separate from --out")
			}
			dest = filepath.Clean(dest)
		}
		ctx := c.Context()
		var m sessionSnapshot
		var stage string
		defer func() {
			if stage != "" {
				_ = os.RemoveAll(stage)
			}
		}()
		err := gpuSave(out, func(f *os.File) error {
			if err := a.client.GPU(ctx, http.MethodGet, gpuSessionPath+"/"+args[0]+"/snapshot", nil, &m); err != nil {
				return err
			}
			if m.Format != "NANSNAP1" || m.Bytes < snapshotOverhead || m.Bytes > machineMaxCheckpoint || !gpuIsolatedSHA.MatchString(m.SHA256) || m.PartBytes != api.GPUChunkSize || !machineTime(m.ExpiresAt) {
				return machineInvalid()
			}
			h := sha256.New()
			if err := a.client.GPUSessionSnapshot(ctx, args[0], m.SHA256, m.Bytes, io.MultiWriter(f, h)); err != nil {
				return err
			}
			if hex.EncodeToString(h.Sum(nil)) != m.SHA256 {
				return gpuProblem("digest_mismatch", "session snapshot integrity check failed", nil)
			}
			var root *os.Root
			if dest != "" {
				var err error
				stage, err = os.MkdirTemp(filepath.Dir(dest), ".nan-session-*")
				if err != nil {
					return snapshotExtractError()
				}
				root, err = os.OpenRoot(stage)
				if err != nil {
					return snapshotExtractError()
				}
				defer func() { _ = root.Close() }()
			}
			return decodeSessionSnapshot(ctx, io.NewSectionReader(f, 0, m.Bytes), m.Bytes, root)
		})
		if err != nil {
			return err
		}
		if stage != "" {
			// Never replace a directory, even one created during the download.
			if publishSessionDirectory(stage, dest) != nil {
				return gpuProblem("snapshot_publish_failed", "Verified archive saved to --out. Cannot publish --extract. Choose a new directory on a filesystem supporting exclusive rename", nil)
			}
			stage = ""
		}
		if a.p.JSONMode() {
			return a.p.JSON(m)
		}
		a.p.Success("Saved untrusted session snapshot (%d bytes), SHA-256 %s", m.Bytes, m.SHA256)
		if dest != "" {
			a.p.Note("Extracted untrusted files. Review them before use.")
		}
		return nil
	})
	cmd.Long = `Download the latest published NANSNAP1 copy for this session, even from
an earlier rental ID. Verify both SHA-256 digests and the archive structure.
Optional extraction requires a new directory on Linux, macOS or Windows.
Use private parent directories. The CLI never runs or displays file contents
and does not restore executable bits. Review all files before use.`
	cmd.Flags().StringVar(&out, "out", "", "required new private archive file")
	cmd.Flags().StringVar(&dest, "extract", "", "also extract into a new directory without replacing existing files")
	return cmd
}

func snapshotExtractError() error {
	return gpuProblem("snapshot_extract_failed", "cannot extract snapshot. Check disk space, permissions and filesystem naming rules", nil)
}

var errInvalidSnapshot = gpuProblem("snapshot_invalid", "invalid NANSNAP1 structure or checksum. No snapshot was published", nil)

// The guest emits UTF-8 NFC paths in byte order. Explicit parent entries,
// exclusive creation and os.Root keep all files in the private staging tree.
func validSnapshotPath(name string) bool {
	if !utf8.ValidString(name) || !norm.NFC.IsNormalString(name) || strings.Contains(name, "\\") || strings.Count(name, "/") >= 32 {
		return false
	}
	for part := range strings.SplitSeq(name, "/") {
		if part == "" || part == "." || part == ".." || len(part) > 255 {
			return false
		}
	}
	for _, r := range name {
		if !unicode.IsGraphic(r) {
			return false
		}
	}
	return true
}

func decodeSessionSnapshot(ctx context.Context, src io.Reader, size int64, root *os.Root) error {
	if size < snapshotOverhead || size > machineMaxCheckpoint {
		return errInvalidSnapshot
	}
	remaining := &io.LimitedReader{R: src, N: size - sha256.Size}
	h := sha256.New()
	body := io.TeeReader(remaining, h)
	var header [11]byte
	if _, err := io.ReadFull(body, header[:]); err != nil || string(header[:8]) != "NANSNAP1" || header[8] > 7 || header[8]&5 != 5 {
		return errInvalidSnapshot
	}
	count := binary.BigEndian.Uint16(header[9:])
	if count > 4096 {
		return errInvalidSnapshot
	}
	directories := map[string]bool{".": true}
	var previous string
	for range count {
		if err := ctx.Err(); err != nil {
			return err
		}
		var entry [8]byte
		if _, err := io.ReadFull(body, entry[:]); err != nil {
			return errInvalidSnapshot
		}
		dir := entry[0] == 'd'
		mode := entry[1]
		length := binary.BigEndian.Uint16(entry[2:4])
		n := int64(binary.BigEndian.Uint32(entry[4:]))
		if (!dir && entry[0] != 'f') || mode > 7 || mode&4 == 0 || dir && (mode&1 == 0 || n != 0) || length > 1024 || int64(length)+n > remaining.N {
			return errInvalidSnapshot
		}
		raw := make([]byte, length)
		if _, err := io.ReadFull(body, raw); err != nil {
			return errInvalidSnapshot
		}
		name := string(raw)
		if name <= previous || !validSnapshotPath(name) || !directories[path.Dir(name)] {
			return errInvalidSnapshot
		}
		previous = name
		if dir {
			directories[name] = true
		}
		if root == nil {
			if _, err := io.CopyN(io.Discard, body, n); err != nil {
				return errInvalidSnapshot
			}
			continue
		}
		local, err := filepath.Localize(name)
		if err != nil {
			return snapshotExtractError()
		}
		if dir {
			if root.Mkdir(local, 0o700) != nil {
				return snapshotExtractError()
			}
			continue
		}
		f, err := root.OpenFile(local, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
		if err != nil {
			return snapshotExtractError()
		}
		_, writeErr := io.CopyN(f, body, n)
		if err := f.Close(); err != nil || writeErr != nil {
			return snapshotExtractError()
		}
	}
	var trailer [sha256.Size]byte
	if _, err := io.ReadFull(src, trailer[:]); err != nil || remaining.N != 0 || !bytes.Equal(trailer[:], h.Sum(nil)) {
		return errInvalidSnapshot
	}
	return ctx.Err()
}
