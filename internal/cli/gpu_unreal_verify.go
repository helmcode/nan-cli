package cli

import (
	"archive/zip"
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/draw"
	"image/png"
	"io"
	"os"
	"slices"

	"github.com/spf13/cobra"

	"github.com/helmcode/nan-cli/internal/api"
)

// archive/zip reads the entire central directory before returning. Bound
// both the declared and actual space for it before parsing untrusted ZIPs.
// The Machines limits fit the classic fields. Python may append a 76-byte
// ZIP64 footer above 2 GiB even when the classic fields still fit.
func openUnrealZIP(src io.ReaderAt, size int64, maxEntries int) (*zip.Reader, error) {
	const footer = 22
	if size < footer || size > api.GPUMachineLargeBytes {
		return nil, zip.ErrFormat
	}
	tail := make([]byte, min(size, footer+65535))
	if _, err := src.ReadAt(tail, size-int64(len(tail))); err != nil {
		return nil, zip.ErrFormat
	}
	i := bytes.LastIndex(tail[:len(tail)-footer+4], []byte("PK\x05\x06"))
	if i < 0 {
		return nil, zip.ErrFormat
	}
	end := tail[i:]
	u16, u32 := binary.LittleEndian.Uint16, binary.LittleEndian.Uint32
	entries := int(u16(end[10:]))
	length, offset := int64(u32(end[12:])), int64(u32(end[16:]))
	gap := size - int64(len(end)) - offset - length
	if u32(end[4:]) != 0 || int(u16(end[8:])) != entries || entries > maxEntries ||
		footer+int(u16(end[20:])) != len(end) || length > int64(maxEntries)*1280 || (gap != 0 && gap != 76) {
		return nil, zip.ErrFormat
	}
	if gap == 76 {
		var ext [76]byte
		u64 := binary.LittleEndian.Uint64
		if _, err := src.ReadAt(ext[:], offset+length); err != nil ||
			u32(ext[:]) != 0x06064b50 || u64(ext[4:]) != 44 || u64(ext[16:]) != 0 ||
			u64(ext[24:]) != uint64(u16(end[8:])) || u64(ext[32:]) != uint64(u16(end[10:])) ||
			u64(ext[40:]) != uint64(u32(end[12:])) || u64(ext[48:]) != uint64(u32(end[16:])) ||
			u32(ext[56:]) != 0x07064b50 || u32(ext[60:]) != 0 ||
			u64(ext[64:]) != uint64(u32(end[12:]))+uint64(u32(end[16:])) || u32(ext[72:]) != 1 {
			return nil, zip.ErrFormat
		}
	} else if length == 65535 && (i < 20 || u32(tail[i-20:]) == 0x07064b50) {
		// Go treats this classic size as a potential ZIP64 sentinel.
		return nil, zip.ErrFormat
	}
	if !validUnrealIndex(io.NewSectionReader(src, offset, length), entries) {
		return nil, zip.ErrFormat
	}
	z, err := zip.NewReader(src, size)
	if err != nil || len(z.File) != entries {
		return nil, zip.ErrFormat
	}
	// Multiple records sharing the same payload could multiply work
	// far beyond the size of the selected file.
	type span struct{ start, end int64 }
	spans := make([]span, 0, len(z.File))
	for _, f := range z.File {
		pos, err := f.DataOffset()
		if err != nil || pos < 0 || f.CompressedSize64 > 4<<30 || pos+int64(f.CompressedSize64) > offset {
			return nil, zip.ErrFormat
		}
		spans = append(spans, span{pos, pos + int64(f.CompressedSize64)})
	}
	slices.SortFunc(spans, func(a, b span) int { return cmp.Compare(a.start, b.start) })
	for i := 1; i < len(spans); i++ {
		if spans[i].start < spans[i-1].end || spans[i].start == spans[i-1].start {
			return nil, zip.ErrFormat
		}
	}
	return z, nil
}

// archive/zip compares only the low 16 bits of the entry count. Require
// exactly the declared number of records before allocating file metadata.
func validUnrealIndex(src io.Reader, entries int) bool {
	r := bufio.NewReader(src)
	u16 := binary.LittleEndian.Uint16
	for range entries {
		var h [46]byte
		if _, err := io.ReadFull(r, h[:]); err != nil || binary.LittleEndian.Uint32(h[:]) != 0x02014b50 {
			return false
		}
		// Skip the variable-length filename, extra field and comment.
		if _, err := r.Discard(int(u16(h[28:])) + int(u16(h[30:])) + int(u16(h[32:]))); err != nil {
			return false
		}
	}
	_, err := r.ReadByte()
	return errors.Is(err, io.EOF)
}

type unrealReceipt struct {
	Version  int      `json:"version"`
	Captured bool     `json:"captured"`
	Mode     string   `json:"mode"`
	Width    int      `json:"width"`
	Height   int      `json:"height"`
	FPS      int      `json:"fps"`
	Start    int      `json:"start"`
	Next     int      `json:"next"`
	Total    int      `json:"total"`
	Plan     string   `json:"plan"`
	Frames   []string `json:"frames"`
}

func (g gpuCommands) unrealVerify() *cobra.Command {
	var plan string
	var distinct bool
	c := &cobra.Command{
		Use: "verify CAPTURE.zip", Short: "Check an Unreal render batch offline without extracting files",
		Long: `Verify the version 1 manifest, frame range, SHA-256 digests and decoded
PNG dimensions from an Unreal pack result. Pass --plan with the digest
returned by pack to check the declared plan. A complete batch reaches
the final frame. Verify earlier batches separately for full coverage.
This checks file integrity only. It cannot prove the host rendered the
intended scene. The CLI never prints project logs or extracts files.`,
		Annotations: map[string]string{"local-only": "true"},
		Args:        cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			if c.Flags().Changed("plan") && !gpuIsolatedSHA.MatchString(plan) {
				return gpuInvalid("use the lowercase 64-character plan digest from unreal pack")
			}
			m, err := verifyUnreal(c.Context(), args[0], plan, distinct)
			if err != nil {
				return err
			}
			p := g().p
			if p.JSONMode() {
				return p.JSON(struct {
					unrealReceipt
					LocalOnly bool `json:"local_only"`
					Verified  bool `json:"verified"`
					Complete  bool `json:"complete"`
				}{m, true, true, m.Next == m.Total})
			}
			p.Line(fmt.Sprintf("Verified %d frames from %d through %d at %dx%d, %d fps.", len(m.Frames), m.Start, m.Next-1, m.Width, m.Height, m.FPS))
			p.Line("Plan SHA-256 " + m.Plan)
			if m.Next < m.Total {
				p.Note("Keep this batch and resume from its confirmed checkpoint.")
			}
			return nil
		},
	}
	c.Flags().BoolVar(&distinct, "distinct", false, "Reject duplicate decoded RGBA8 frames within this batch")
	c.Flags().StringVar(&plan, "plan", "", "Expected plan SHA-256 returned by unreal pack")
	return c
}

func invalidUnrealCapture() error {
	return gpuProblem("invalid_capture", "use a complete version 1 Unreal capture ZIP with matching PNG frames and hashes", nil)
}

func verifyUnreal(ctx context.Context, path, plan string, distinct bool) (unrealReceipt, error) {
	var m unrealReceipt
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return m, invalidUnrealCapture()
	}
	src, err := os.Open(path) //nolint:gosec // G304: only the explicit local input is opened. ZIP entries are never extracted.
	if err != nil {
		return m, invalidUnrealCapture()
	}
	defer func() { _ = src.Close() }()
	opened, err := src.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return m, invalidUnrealCapture()
	}
	z, err := openUnrealZIP(src, opened.Size(), 4096+2)
	if err != nil {
		return m, invalidUnrealCapture()
	}
	files := map[string]*zip.File{}
	for _, f := range z.File {
		if files[f.Name] != nil || !f.Mode().IsRegular() || f.Flags&1 != 0 || f.Method != zip.Store || f.UncompressedSize64 != f.CompressedSize64 {
			return m, invalidUnrealCapture()
		}
		files[f.Name] = f
	}
	raw, err := captureEntry(files["result.json"], 1<<20)
	if err != nil {
		return m, err
	}
	if err = m.read(raw); err != nil {
		return m, err
	}
	if plan != "" && m.Plan != plan {
		return m, gpuProblem("plan_mismatch", "capture plan differs from --plan", nil)
	}
	delete(files, "result.json")
	if log := files["engine.log"]; log != nil {
		if _, err = captureEntry(log, 128<<10); err != nil {
			return m, err
		}
		delete(files, "engine.log")
	}
	if len(files) != len(m.Frames) {
		return m, invalidUnrealCapture()
	}
	seen := make(map[[sha256.Size]byte]bool)
	for i, want := range m.Frames {
		if ctx.Err() != nil {
			return m, ctx.Err()
		}
		name := fmt.Sprintf("frames/%08d.png", m.Start+i)
		if m.Mode == "still" {
			name = "frame.png"
		}
		data, e := captureEntry(files[name], 40<<20)
		if e != nil || fmt.Sprintf("%x", sha256.Sum256(data)) != want {
			return m, invalidUnrealCapture()
		}
		config, e := png.DecodeConfig(bytes.NewReader(data))
		if e != nil || config.Width != m.Width || config.Height != m.Height {
			return m, invalidUnrealCapture()
		}
		reader := bytes.NewReader(data)
		frame, e := png.Decode(reader)
		if e != nil || reader.Len() != 0 {
			return m, invalidUnrealCapture()
		}
		if distinct {
			// Compare visible pixels independently of PNG metadata and filters.
			pixels := image.NewRGBA(frame.Bounds())
			draw.Draw(pixels, pixels.Bounds(), frame, frame.Bounds().Min, draw.Src)
			digest := sha256.Sum256(pixels.Pix)
			if seen[digest] {
				return m, gpuProblem("duplicate_frame", "repeated decoded frame in batch. Omit --distinct for intentional holds", nil)
			}
			seen[digest] = true
		}
	}
	return m, nil
}

func captureEntry(f *zip.File, limit uint32) ([]byte, error) {
	if f == nil || f.UncompressedSize64 > uint64(limit) {
		return nil, invalidUnrealCapture()
	}
	rc, err := f.Open()
	if err != nil {
		return nil, invalidUnrealCapture()
	}
	defer func() { _ = rc.Close() }()
	data, err := io.ReadAll(io.LimitReader(rc, int64(limit)+1))
	if err != nil || int64(len(data)) > int64(limit) || crc32.ChecksumIEEE(data) != f.CRC32 {
		return nil, invalidUnrealCapture()
	}
	return data, nil
}

// Require every key exactly once. In particular a missing or null start
// must not be interpreted as the first frame of a valid batch.
func (m *unrealReceipt) read(raw []byte) error {
	fields := map[string]any{
		"version": &m.Version, "captured": &m.Captured, "mode": &m.Mode,
		"width": &m.Width, "height": &m.Height, "fps": &m.FPS,
		"start": &m.Start, "next": &m.Next, "total": &m.Total,
		"plan": &m.Plan, "frames": &m.Frames,
	}
	var diagnostic string
	fields["error"] = &diagnostic
	d := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return invalidUnrealCapture()
	}
	for d.More() {
		key, err := d.Token()
		k, ok := key.(string)
		dst := fields[k]
		var value json.RawMessage
		if err != nil || !ok || dst == nil || d.Decode(&value) != nil || bytes.Equal(value, []byte("null")) || json.Unmarshal(value, dst) != nil {
			return invalidUnrealCapture()
		}
		delete(fields, k)
	}
	if tok, err := d.Token(); err != nil || tok != json.Delim('}') || !errors.Is(d.Decode(new(json.RawMessage)), io.EOF) {
		return invalidUnrealCapture()
	}
	if !m.Captured && fields["captured"] == nil {
		return gpuProblem("capture_failed", "no successful capture reported. Inspect engine.log privately", nil)
	}
	if len(fields) != 1 || fields["error"] == nil || m.Version != 1 || !gpuIsolatedSHA.MatchString(m.Plan) ||
		m.Width < 64 || m.Width > 3840 || m.Height < 64 || m.Height > 2160 || m.FPS < 1 || m.FPS > 120 ||
		m.Total < 1 || m.Total > 1000000 || m.Start < 0 || m.Start >= m.Next || m.Next > m.Total || len(m.Frames) > 4096 || len(m.Frames) != m.Next-m.Start {
		return invalidUnrealCapture()
	}
	switch m.Mode {
	case "sequence":
	case "still", "movie":
		if m.Start != 0 || m.Next != m.Total || (m.Mode == "still" && m.Total != 1) {
			return invalidUnrealCapture()
		}
	default:
		return invalidUnrealCapture()
	}
	return nil
}
