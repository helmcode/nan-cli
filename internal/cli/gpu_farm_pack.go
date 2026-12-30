package cli

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/helmcode/nan-cli/internal/api"
)

type farmRange struct {
	Plan    string `json:"plan"`
	Index   int    `json:"index"`
	Frames  []int  `json:"frames"`
	Width   int    `json:"width"`
	Height  int    `json:"height"`
	Samples int    `json:"samples"`
	Minutes int    `json:"minutes"`
}

var (
	//go:embed farmassets/main.py
	farmMain []byte
	//go:embed farmassets/render.py
	farmRender      []byte
	farmPlanPattern = regexp.MustCompile(`^[a-f0-9]{32}$`)
)

// Allow a filter byte per scanline and headroom for PNG and zlib overhead.
func farmFrameBytes(spec farmRange) int64 {
	return (3*int64(spec.Width)+1)*int64(spec.Height) + (128 << 10)
}

func farmRangeFits(s farmRange) bool {
	if !farmPlanPattern.MatchString(s.Plan) || s.Index < 0 || s.Index >= 4 ||
		len(s.Frames) == 0 || len(s.Frames) > 2000 ||
		s.Width < 64 || s.Width > 4096 || s.Height < 64 || s.Height > 4096 ||
		s.Samples < 1 || s.Samples > 4096 || s.Minutes < 37 || s.Minutes > 480 {
		return false
	}
	prev := 0
	for _, n := range s.Frames {
		if n <= prev || n > 999999 {
			return false
		}
		prev = n
	}
	_, limit := machineFileLimits(machineMediumStorage)
	return int64(len(s.Frames))*farmFrameBytes(s)+(1<<20) <= limit
}

// Only recognize the container here. Opening a scene on the user's machine
// would execute a local Blender parser on unreviewed content.
func farmBlendHeader(f *os.File) bool {
	var header [12]byte
	if _, err := f.ReadAt(header[:], 0); err != nil {
		return false
	}
	return string(header[:7]) == "BLENDER" || string(header[:4]) == "\x28\xb5\x2f\xfd" || string(header[:3]) == "\x1f\x8b\x08"
}

func farmPack(scene, dest string, spec farmRange, expectedScene string) (string, error) {
	if !farmRangeFits(spec) {
		return "", gpuInvalid("choose a valid frame range that fits the 256 MiB checkpoint")
	}
	info, err := os.Lstat(scene)
	if err != nil || !info.Mode().IsRegular() || !machineSingleLink(info) || info.Size() > api.GPUMachineLargeBytes || !strings.EqualFold(filepath.Ext(scene), ".blend") {
		return "", gpuInvalid("choose one regular, unlinked .blend file with packed assets")
	}
	src, err := os.Open(scene) //nolint:gosec // G304: the caller selects a local scene.
	if err != nil {
		return "", gpuInvalid("cannot open the scene")
	}
	defer func() { _ = src.Close() }()
	opened, err := src.Stat()
	if err != nil || !os.SameFile(info, opened) || !machineSingleLink(opened) || opened.Size() != info.Size() || !farmBlendHeader(src) {
		return "", gpuInvalid("check the Blender scene and keep it unchanged during planning")
	}
	manifest, err := json.Marshal(spec)
	if err != nil {
		return "", err
	}
	total := int64(1024)
	for _, n := range []int64{int64(len(farmMain)), int64(len(manifest)), int64(len(farmRender)), opened.Size()} {
		total += 512 + (n+511)/512*512
	}
	if total > api.GPUMachineLargeBytes {
		return "", gpuInvalid("the packed Blender project exceeds 4 GiB")
	}
	parts := (total + api.GPUChunkSize - 1) / api.GPUChunkSize
	minMinutes := (1908 + machineExtraReserve + 8*parts + 59) / 60
	if int64(spec.Minutes) < minMinutes {
		return "", gpuInvalid(fmt.Sprintf("this scene needs at least %d minutes for staging, one minute of rendering and collection", minMinutes))
	}
	hash := sha256.New()
	err = gpuSave(dest, func(out *os.File) error {
		tw := tar.NewWriter(io.MultiWriter(out, hash))
		for _, asset := range []struct {
			name string
			data []byte
		}{
			{"main.py", farmMain}, {"range.json", manifest}, {"render.py", farmRender},
		} {
			if err := machineEntry(tw, asset.name, int64(len(asset.data)), bytes.NewReader(asset.data)); err != nil {
				return err
			}
		}
		sourceHash := sha256.New()
		if err := machineEntry(tw, "scene.blend", opened.Size(), io.TeeReader(src, sourceHash)); err != nil {
			return err
		}
		if hex.EncodeToString(sourceHash.Sum(nil)) != expectedScene {
			return gpuInvalid("the scene changed during planning. Start a new plan with a stable file")
		}
		if err := tw.Close(); err != nil {
			return err
		}
		return out.Sync()
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}
