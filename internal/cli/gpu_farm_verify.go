package cli

import (
	"archive/zip"
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
)

func farmCaptureError() error {
	return gpuProblem("invalid_farm_capture", "check the farm plan, archive integrity and PNG frames for this range", nil)
}

func farmPublishError() error {
	return gpuProblem("farm_publish_failed", "check the private frame directory, free space and existing frames. Conflicting files cannot be replaced", nil)
}

// A checkpoint may contain any subset of the range. Bind even an empty
// checkpoint to the complete range before inspecting individual frames.
func farmEntries(src *os.File, size int64, spec farmRange) (map[string]*zip.File, error) {
	_, limit := machineFileLimits(machineMediumStorage)
	if size > limit || !farmRangeFits(spec) {
		return nil, farmCaptureError()
	}
	z, err := openUnrealZIP(src, size, len(spec.Frames)+2)
	if err != nil {
		return nil, farmCaptureError()
	}
	files := make(map[string]*zip.File, len(z.File))
	for _, f := range z.File {
		if files[f.Name] != nil || !f.Mode().IsRegular() || f.Flags&^0x808 != 0 || f.Method != zip.Store || f.UncompressedSize64 != f.CompressedSize64 {
			return nil, farmCaptureError()
		}
		files[f.Name] = f
	}
	raw, err := captureEntry(files["manifest.json"], 64<<10)
	got := farmRange{Index: -1}
	if err != nil || !decodeGPUJSON(raw, &got, true, true) || !reflect.DeepEqual(got, spec) {
		return nil, farmCaptureError()
	}
	delete(files, "manifest.json")
	if log := files["render.log"]; log != nil {
		if _, err := captureEntry(log, 64<<10); err != nil {
			return nil, farmCaptureError()
		}
		delete(files, "render.log")
	}
	return files, nil
}

func farmRGB(data []byte, spec farmRange) bool {
	// DecodeConfig bounds the allocation. Enforce RGB8 in IHDR as Go
	// can convert other input formats to the same output color model.
	if len(data) < 33 || string(data[12:16]) != "IHDR" || data[24] != 8 || data[25] != 2 {
		return false
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width != spec.Width || cfg.Height != spec.Height {
		return false
	}
	reader := bytes.NewReader(data)
	if _, err := png.Decode(reader); err != nil || reader.Len() != 0 {
		return false
	}
	// The standard decoder ignores unknown critical chunks, animation
	// and extra IDAT bytes after the zlib stream. Check the exact stream.
	var compressed bytes.Buffer
	compressed.Grow(len(data))
	ended := false
	for body := data[33:]; len(body) >= 12; {
		size := binary.BigEndian.Uint32(body)
		if int64(size)+12 > int64(len(body)) {
			return false
		}
		switch string(body[4:8]) {
		case "IDAT":
			if ended {
				return false
			}
			compressed.Write(body[8 : 8+size])
		case "IEND", "PLTE":
		case "tRNS", "acTL", "fcTL", "fdAT":
			return false
		default:
			if body[4]&0x20 == 0 {
				return false
			}
			ended = compressed.Len() != 0
		}
		body = body[12+size:]
	}
	stream, err := zlib.NewReader(&compressed)
	if err != nil {
		return false
	}
	_, err = io.CopyN(io.Discard, stream, farmFrameBytes(spec))
	return stream.Close() == nil && errors.Is(err, io.EOF) && compressed.Len() == 0
}

func farmFrameExists(path string, data []byte) (bool, error) {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() != int64(len(data)) {
		return false, farmPublishError()
	}
	f, err := os.Open(path) //nolint:gosec // G304: the basename is generated from a validated frame number.
	if err != nil {
		return false, farmPublishError()
	}
	defer func() { _ = f.Close() }()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) || !volumeSingleLink(f, opened) {
		return false, farmPublishError()
	}
	existing, err := io.ReadAll(io.LimitReader(f, int64(len(data))+1))
	if err != nil || !bytes.Equal(existing, data) {
		return false, farmPublishError()
	}
	return true, nil
}

func farmVerify(archive, dest string, spec farmRange) ([]int, error) {
	info, err := os.Lstat(archive)
	if err != nil || !info.Mode().IsRegular() {
		return nil, farmCaptureError()
	}
	src, err := os.Open(archive) //nolint:gosec // G304: the caller selects the downloaded archive.
	if err != nil {
		return nil, farmCaptureError()
	}
	defer func() { _ = src.Close() }()
	opened, err := src.Stat()
	if err != nil || !os.SameFile(info, opened) || !volumeSingleLink(src, opened) {
		return nil, farmCaptureError()
	}
	files, err := farmEntries(src, opened.Size(), spec)
	if err != nil {
		return nil, err
	}
	dest = filepath.Clean(dest)
	dir, err := os.Lstat(dest)
	if err != nil || !dir.IsDir() || runtime.GOOS != "windows" && dir.Mode().Perm()&0o077 != 0 {
		return nil, farmPublishError()
	}
	stage, err := os.MkdirTemp(dest, ".nan-frames-*")
	if err != nil {
		return nil, farmPublishError()
	}
	defer func() { _ = os.RemoveAll(stage) }()
	frames := make([]int, 0, len(files))
	pending := make([]string, 0, len(files))
	for _, number := range spec.Frames {
		name := farmFrameName(number)
		f := files[name]
		if f == nil {
			continue
		}
		delete(files, name)
		data, err := captureEntry(f, uint32(farmFrameBytes(spec))) //nolint:gosec // G115: farmRangeFits caps each frame below 256 MiB.
		if err != nil || !farmRGB(data, spec) {
			return nil, farmCaptureError()
		}
		exists, err := farmFrameExists(filepath.Join(dest, name), data)
		if err != nil {
			return nil, err
		}
		if !exists {
			if err := os.WriteFile(filepath.Join(stage, name), data, 0o600); err != nil {
				return nil, farmPublishError()
			}
			pending = append(pending, name)
		}
		frames = append(frames, number)
	}
	if len(files) != 0 {
		return nil, farmCaptureError()
	}
	// Exclusive rename also works for regular files. An interrupted publish
	// can safely resume by comparing the already published bytes above.
	for _, name := range pending {
		if err := publishSessionDirectory(filepath.Join(stage, name), filepath.Join(dest, name)); err != nil {
			return nil, farmPublishError()
		}
	}
	return frames, nil
}
