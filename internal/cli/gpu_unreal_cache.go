package cli

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path"
	"runtime"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/spf13/cobra"
)

const maxEditorArchive = 48 << 30

type editorCacheManifest struct {
	LocalOnly      bool   `json:"local_only"`
	SHA256         string `json:"sha256"`
	Bytes          int64  `json:"bytes"`
	SourceBytes    int64  `json:"source_bytes"`
	ExpandedBytes  uint64 `json:"expanded_bytes"`
	KeptEntries    int    `json:"kept_entries"`
	SkippedEntries int    `json:"skipped_entries"`
}

func (g gpuCommands) unrealEditorCache() *cobra.Command {
	var out string
	c := &cobra.Command{
		Use: "editor-cache ZIP", Short: "Make a smaller private Linux UE 5.9 ZIP for precompiled Movie Render Queue",
		Long: `Make an optional offline copy of your trusted, licensed Linux x86-64 UE 5.9
ZIP on macOS or Linux. Keep the original for development and debugging.
Only Engine/ is copied. The copy omits .debug and .sym symbols and .o
objects under Intermediate/Build. It keeps runtime plugins and DDC packs.

Use a new private destination with enough space for the copy. The command
checks the archive layout, version and editor header. It copies compressed
payloads without testing every CRC. Nothing runs, extracts to disk or uploads.
Keep both archives private. The copy has its own SHA-256 for provisioning.`,
		Example:     "  nan gpu machines unreal editor-cache Linux_Unreal_Engine_5.9.0.zip --out editor-mrq.zip --json",
		Annotations: map[string]string{"local-only": "true"}, Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if runtime.GOOS == "windows" {
				return gpuProblem("unsupported_platform", "build editor caches on Linux or macOS", nil)
			}
			if out == "" || strings.HasPrefix(out, "-") {
				return gpuInvalid("provide --out NEW.zip")
			}
			var m editorCacheManifest
			err := gpuSave(out, func(dst *os.File) error {
				return makeEditorCache(cmd.Context(), args[0], dst, &m)
			})
			if err != nil {
				if errors.Is(err, zip.ErrFormat) {
					return gpuInvalid("expected a safe, unmodified Linux x86-64 UE 5.9 ZIP with Engine/ at its root")
				}
				return gpuInvalid("could not create editor cache, check the input, free space and an unused --out path")
			}
			p := g().p
			if p.JSONMode() {
				return p.JSON(m)
			}
			p.Success("Saved %d bytes, SHA-256 %s", m.Bytes, m.SHA256)
			p.Note("Kept %d entries (%d bytes expanded), skipped %d. Nothing uploaded.", m.KeptEntries, m.ExpandedBytes, m.SkippedEntries)
			return nil
		},
	}
	c.Flags().StringVar(&out, "out", "", "New private editor ZIP")
	return c
}

func makeEditorCache(ctx context.Context, source string, dst *os.File, m *editorCacheManifest) error {
	info, err := os.Lstat(source)
	if err != nil || !info.Mode().IsRegular() || !machineSingleLink(info) || info.Size() < 22 || info.Size() > maxEditorArchive {
		return zip.ErrFormat
	}
	src, err := os.Open(source) // #nosec G304 -- user-selected local archive, checked before and after open
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	current, err := src.Stat()
	if err != nil || !os.SameFile(info, current) || !machineSingleLink(current) {
		return zip.ErrFormat
	}
	z, err := readEditorArchive(src, info.Size())
	if err != nil {
		return err
	}
	m.LocalOnly = true
	m.SourceBytes = info.Size()
	digest := sha256.New()
	w := zip.NewWriter(io.MultiWriter(dst, digest))
	buf := make([]byte, 256<<10)
	for _, f := range z.File {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !keepEditorEntry(f.Name) {
			m.SkippedEntries++
			continue
		}
		raw, err := f.OpenRaw()
		if err != nil {
			return err
		}
		// The input ZIP64 extras contain offsets into the original archive.
		// CreateRaw rebuilds them at close using the new file layout.
		h := f.FileHeader
		h.Extra = nil
		h.Comment = ""
		out, err := w.CreateRaw(&h)
		if err != nil {
			return err
		}
		n, err := io.CopyBuffer(out, raw, buf)
		if err != nil {
			return err
		}
		if n < 0 || uint64(n) != f.CompressedSize64 {
			return zip.ErrFormat
		}
		m.KeptEntries++
		m.ExpandedBytes += f.UncompressedSize64
	}
	if err := w.Close(); err != nil {
		return err
	}
	end, err := src.Stat()
	if err != nil || end.Size() != info.Size() || !end.ModTime().Equal(info.ModTime()) {
		return zip.ErrFormat
	}
	written, err := dst.Stat()
	if err != nil || written.Size() > maxEditorArchive {
		return zip.ErrFormat
	}
	m.Bytes = written.Size()
	m.SHA256 = hex.EncodeToString(digest.Sum(nil))
	return ctx.Err()
}

func keepEditorEntry(name string) bool {
	return strings.HasPrefix(name, "Engine/") && !strings.HasSuffix(name, ".debug") && !strings.HasSuffix(name, ".sym") &&
		(!strings.HasSuffix(name, ".o") || !strings.Contains(name, "/Intermediate/Build/"))
}

// Check both the declared and actual central directory bounds before
// archive/zip allocates one File per record. Epic's distribution uses ZIP64,
// a single disk and no comment. Reject prefixed or trailing data.
func readEditorArchive(src io.ReaderAt, size int64) (*zip.Reader, error) {
	var footer [22]byte
	end := size - 22
	u16, u32, u64 := binary.LittleEndian.Uint16, binary.LittleEndian.Uint32, binary.LittleEndian.Uint64
	if end < 0 || size > maxEditorArchive {
		return nil, zip.ErrFormat
	}
	if _, err := src.ReadAt(footer[:], end); err != nil || u32(footer[:]) != 0x06054b50 || u32(footer[4:]) != 0 || u16(footer[8:]) != u16(footer[10:]) || u16(footer[20:]) != 0 {
		return nil, zip.ErrFormat
	}
	count, length, offset := uint64(u16(footer[10:])), uint64(u32(footer[12:])), uint64(u32(footer[16:]))
	if count == math.MaxUint16 || offset == math.MaxUint32 {
		var ext [76]byte
		end -= 76
		if end < 0 {
			return nil, zip.ErrFormat
		}
		if _, err := src.ReadAt(ext[:], end); err != nil || u32(ext[:]) != 0x06064b50 || u64(ext[4:]) != 44 || u64(ext[16:]) != 0 || u64(ext[24:]) != u64(ext[32:]) ||
			u32(ext[56:]) != 0x07064b50 || u32(ext[60:]) != 0 || u64(ext[64:]) != uint64(end) || u32(ext[72:]) != 1 {
			return nil, zip.ErrFormat
		}
		if (count != math.MaxUint16 && count != u64(ext[32:])) ||
			(length != math.MaxUint32 && length != u64(ext[40:])) ||
			(offset != math.MaxUint32 && offset != u64(ext[48:])) {
			return nil, zip.ErrFormat
		}
		count, length, offset = u64(ext[32:]), u64(ext[40:]), u64(ext[48:])
	} else if length == math.MaxUint16 {
		// archive/zip also looks for a ZIP64 locator at this classic size.
		return nil, zip.ErrFormat
	}
	if count == 0 || count > 500000 || length > 128<<20 || offset > maxEditorArchive || int64(offset)+int64(length) != end ||
		!validUnrealIndex(io.NewSectionReader(src, int64(offset), int64(length)), int(count)) {
		return nil, zip.ErrFormat
	}
	z, err := zip.NewReader(src, size)
	if err != nil || len(z.File) != int(count) || !validEditorEntries(src, z, offset) {
		return nil, zip.ErrFormat
	}
	return z, nil
}

func validEditorEntries(src io.ReaderAt, z *zip.Reader, index uint64) bool {
	var header [30 + 1024]byte
	seen := make(map[string]bool, len(z.File))
	var expanded, lastEnd uint64
	var version, editor *zip.File
	for _, f := range z.File {
		name := strings.TrimSuffix(f.Name, "/")
		if len(f.Name) > 1024 || !utf8.ValidString(f.Name) || strings.ContainsAny(name, "\\:") || strings.IndexFunc(name, unicode.IsControl) >= 0 || strings.Count(name, "/") >= 64 {
			return false
		}
		for part := range strings.SplitSeq(name, "/") {
			if part == "" || len(part) > 255 || strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") {
				return false
			}
		}
		key := strings.ToLower(name)
		if _, ok := seen[key]; ok {
			return false
		}
		dir := strings.HasSuffix(f.Name, "/")
		kind := (f.ExternalAttrs >> 16) & 0o170000
		if dir {
			if (kind != 0 && kind != 0o040000) || f.UncompressedSize64 != 0 || f.CompressedSize64 != 0 {
				return false
			}
		} else if (kind != 0 && kind != 0o100000) || !f.Mode().IsRegular() {
			return false
		}
		seen[key] = !dir
		// Require ordered, non-overlapping payloads. ZIP64 is needed for the
		// whole archive, but individual Epic members fit classic local headers.
		pos, err := f.DataOffset()
		if err != nil || pos < 0 || uint64(pos) < lastEnd+30+uint64(len(f.Name)) || uint64(pos) > index || f.CompressedSize64 > index-uint64(pos) ||
			f.CompressedSize64 >= math.MaxUint32 || f.UncompressedSize64 >= math.MaxUint32 ||
			f.Flags&^0x080e != 0 || (f.Method != zip.Store && f.Method != zip.Deflate) || (f.Method == zip.Store && f.CompressedSize64 != f.UncompressedSize64) {
			return false
		}
		// Do not silently normalize a conflicting local name or encryption
		// flag into a different archive. Support signed data descriptors.
		h := header[:30+len(f.Name)]
		u16, u32 := binary.LittleEndian.Uint16, binary.LittleEndian.Uint32
		if lastEnd > maxEditorArchive {
			return false
		}
		if _, err := src.ReadAt(h, int64(lastEnd)); err != nil || u32(h) != 0x04034b50 ||
			u16(h[6:]) != f.Flags || u16(h[8:]) != f.Method || int(u16(h[26:])) != len(f.Name) ||
			string(h[30:]) != f.Name || lastEnd+uint64(len(h))+uint64(u16(h[28:])) != uint64(pos) {
			return false
		}
		lastEnd = uint64(pos) + f.CompressedSize64
		if f.Flags&8 != 0 {
			lastEnd += 16
		} else if u32(h[14:]) != f.CRC32 {
			return false
		}
		expanded += f.UncompressedSize64
		if expanded > 90<<30 {
			return false
		}
		switch f.Name {
		case "Engine/Build/Build.version":
			version = f
		case "Engine/Binaries/Linux/UnrealEditor":
			editor = f
		}
	}
	for name := range seen {
		for parent := path.Dir(name); parent != "."; parent = path.Dir(parent) {
			if seen[parent] {
				return false
			}
		}
	}
	return lastEnd == index && version != nil && editor != nil && validEditorVersion(version, editor)
}

func validEditorVersion(version, editor *zip.File) bool {
	if version.UncompressedSize64 > 65536 || editor.UncompressedSize64 > 256<<20 {
		return false
	}
	r, err := version.Open()
	if err != nil {
		return false
	}
	defer func() { _ = r.Close() }()
	data, err := io.ReadAll(io.LimitReader(r, 65537))
	var v struct{ MajorVersion, MinorVersion int }
	if err != nil || json.Unmarshal(data, &v) != nil || v.MajorVersion != 5 || v.MinorVersion != 9 {
		return false
	}
	b, err := editor.Open()
	if err != nil {
		return false
	}
	defer func() { _ = b.Close() }()
	var hdr [20]byte
	if _, err := io.ReadFull(b, hdr[:]); err != nil || string(hdr[:6]) != "\x7fELF\x02\x01" || string(hdr[18:]) != "\x3e\x00" {
		return false
	}
	_, err = io.Copy(io.Discard, io.LimitReader(b, 256<<20))
	return err == nil
}
