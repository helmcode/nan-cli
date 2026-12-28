package cli

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"runtime"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/spf13/cobra"

	unreal "github.com/helmcode/nan-cli/examples/gpu-machine-unreal"
	"github.com/helmcode/nan-cli/internal/api"
)

type unrealSettings struct {
	NoRayTracing bool   `json:"no_ray_tracing,omitempty"`
	Mode         string `json:"mode"`
	Storage      string `json:"storage"`
	Width        int    `json:"width"`
	Height       int    `json:"height"`
	FPS          int    `json:"fps"`
	Seed         uint32 `json:"seed"`
	Total        int    `json:"total"`
	Batch        int    `json:"batch"`
	Build        string `json:"build"`
	Launcher     string `json:"launcher"`
}
type unrealManifest struct {
	machineManifest
	Settings unrealSettings `json:"settings"`
	Plan     string         `json:"plan"`
}

func (s unrealSettings) validate() error {
	if s.Storage != machineMediumStorage && s.Storage != machineLargeStorage {
		return gpuInvalid("choose medium-v1 or large-v1 storage")
	}
	if s.Width < 64 || s.Width > 3840 || s.Height < 64 || s.Height > 2160 || s.FPS < 1 || s.FPS > 120 {
		return gpuInvalid("use 64-3840 pixels wide, 64-2160 high and 1-120 fps")
	}
	if s.Total < 1 || s.Total > 1000000 || s.Batch < 1 || s.Batch > 4096 || s.Batch > s.Total {
		return gpuInvalid("use 1-1000000 frames, with 1-4096 frames per batch up to the total")
	}
	if s.Mode != "sequence" && (s.Mode != "still" || s.Total != 1) && (s.Mode != "movie" || s.Batch != s.Total) {
		return gpuInvalid("choose still for one frame, movie for one pass, or sequence for a compatible build")
	}
	output, limit := machineFileLimits(s.Storage)
	if s.Mode != "sequence" {
		limit = output
	}
	// Budget one RGBA8 scanline filter byte per row and PNG encoding overhead.
	if int64(s.Batch)*(int64(s.Width*s.Height)*4+int64(s.Height)+(128<<10))+(2<<20) > limit {
		return gpuInvalid("capture could exceed storage, reduce frames per rental or use large-v1")
	}
	return nil
}

func (g gpuCommands) unrealPack() *cobra.Command {
	var s unrealSettings
	var out string
	c := &cobra.Command{
		Use: "pack BUILD.zip", Short: "Prepare a Linux Vulkan build offline for a still, movie or resumable frame batches",
		Long: `Inspect and pack a trusted Linux x86-64 build without running or uploading it.
Still capture requires HighResShot support. Movie uses -dumpmovie in one pass.
Sequence mode requires an application
that implements the NaN frame contract. Each rental renders one batch.
Review the ZIP and nested assets for credentials. Scanning cannot find every secret.`,
		Annotations: map[string]string{"local-only": "true"}, Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if s.Mode != "sequence" && (cmd.Flags().Changed("batch-frames") || cmd.Flags().Changed("seed")) {
				return gpuInvalid("--batch-frames and --seed require sequence mode")
			}
			if s.Mode == "movie" {
				s.Batch = s.Total
			}
			if runtime.GOOS == "windows" {
				return gpuProblem("unsupported_platform", "pack projects on Linux or macOS", nil)
			}
			if err := s.validate(); err != nil {
				return err
			}
			var m unrealManifest
			err := gpuSave(out, func(f *os.File) error {
				var e error
				m, e = packUnreal(args[0], s, f)
				return e
			})
			if err != nil {
				return err
			}
			a := g()
			if a.p.JSONMode() {
				return a.p.JSON(m)
			}
			a.p.Success("Packed %d bytes, SHA-256 %s", m.Bytes, m.SHA256)
			a.p.Line("Plan SHA-256 " + m.Plan)
			a.p.Note("Review build.zip, main.py and render.json. Use quote --runtime unreal-linux-v1 --storage %s. %s", s.Storage, machineWarning)
			return nil
		},
	}
	f := c.Flags()
	f.BoolVar(&s.NoRayTracing, "no-ray-tracing", false, "request -noraytracing for builds with a raster path")
	f.StringVar(&out, "out", "", "new private tar archive")
	f.StringVar(&s.Mode, "mode", "still", "still, movie or sequence")
	f.StringVar(&s.Storage, "storage", machineMediumStorage, "medium-v1 or large-v1. Repeat on quote")
	f.IntVar(&s.Width, "width", 1920, "frame width")
	f.IntVar(&s.Height, "height", 1080, "frame height")
	f.IntVar(&s.Total, "frames", 1, "total sequence length")
	f.IntVar(&s.Batch, "batch-frames", 1, "frames per rental")
	f.IntVar(&s.FPS, "fps", 24, "fixed sequence frame rate")
	f.Uint32Var(&s.Seed, "seed", 1, "sequence seed")
	return c
}

func packUnreal(name string, s unrealSettings, dst *os.File) (unrealManifest, error) {
	var m unrealManifest
	info, err := os.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || !machineSingleLink(info) || info.Size() <= 0 || info.Size() > api.GPUMachineLargeBytes {
		return m, machineProjectError()
	}
	src, err := os.Open(name) // #nosec G304 -- explicitly selected local build, checked again after opening.
	if err != nil {
		return m, machineProjectError()
	}
	defer func() { _ = src.Close() }()
	opened, err := src.Stat()
	if err != nil || !os.SameFile(info, opened) || !machineSingleLink(opened) {
		return m, machineProjectError()
	}
	h, bh := sha256.New(), sha256.New()
	tw := tar.NewWriter(io.MultiWriter(dst, h))
	if err = machineEntry(tw, "build.zip", info.Size(), io.TeeReader(src, bh)); err != nil {
		return m, err
	}
	// Inspect the exact private bytes already in the USTAR, never reopen the input.
	if err = inspectUnreal(io.NewSectionReader(dst, 512, info.Size()), info.Size()); err != nil {
		return m, err
	}
	s.Build = hex.EncodeToString(bh.Sum(nil))
	s.Launcher = fmt.Sprintf("%x", sha256.Sum256([]byte(unreal.Launcher)))
	plan, err := json.Marshal(s)
	if err != nil {
		return m, err
	}
	if err = machineEntry(tw, "main.py", int64(len(unreal.Launcher)), strings.NewReader(unreal.Launcher)); err != nil {
		return m, err
	}
	if err = machineEntry(tw, "render.json", int64(len(plan)), bytes.NewReader(plan)); err != nil {
		return m, err
	}
	if err = tw.Close(); err != nil {
		return m, err
	}
	file, err := dst.Stat()
	if err != nil || file.Size() > api.GPUMachineLargeBytes {
		return m, machineProjectError()
	}
	m.Settings = s
	m.Plan = fmt.Sprintf("%x", sha256.Sum256(plan))
	m.machineManifest = machineManifest{LocalOnly: true, Files: []string{"build.zip", "main.py", "render.json"}, Bytes: file.Size(), SHA256: hex.EncodeToString(h.Sum(nil))}
	return m, nil
}

func unrealBuildError() error {
	return gpuInvalid("use one Linux x86-64 Unreal executable under PROJECT/Binaries/Linux in a regular ZIP without hidden files, links, credentials or conflicting paths, up to 32768 entries and 3.5 GiB expanded")
}

func inspectUnreal(src io.ReaderAt, size int64) error {
	z, err := openUnrealZIP(src, size, 32768)
	if err != nil || len(z.File) > 32768 {
		return unrealBuildError()
	}
	seen := map[string]bool{}
	remaining := uint64(3584 << 20)
	executables := 0
	for _, f := range z.File {
		n := strings.TrimSuffix(f.Name, "/")
		_, duplicate := seen[n]
		if n == "" || len(n) > 1024 || strings.Count(n, "/") > 64 || !utf8.ValidString(n) || strings.IndexFunc(n, unicode.IsControl) >= 0 || strings.Contains(n, "\\") || path.Clean(n) != n || strings.HasPrefix(n, "/") || duplicate || f.Flags&1 != 0 || f.UncompressedSize64 > remaining {
			return unrealBuildError()
		}
		seen[n] = !strings.HasSuffix(f.Name, "/")
		for component := range strings.SplitSeq(n, "/") {
			if strings.HasPrefix(component, ".") || len(component) > 255 || strings.Contains(strings.ToLower(component), ".env.") || machineSecretName.MatchString(component) || machineHasSecret([]byte(component)) {
				return unrealBuildError()
			}
		}
		if f.FileInfo().IsDir() && strings.HasSuffix(f.Name, "/") && f.UncompressedSize64 == 0 {
			continue
		}
		if !f.Mode().IsRegular() || strings.HasSuffix(f.Name, "/") {
			return unrealBuildError()
		}
		remaining -= f.UncompressedSize64
		ok, e := inspectUnrealFile(f)
		if e != nil {
			return e
		}
		if ok {
			executables++
		}
	}
	// Every parent must be an implicit or explicit directory, in any ZIP order.
	for name := range seen {
		for parent := path.Dir(name); parent != "."; parent = path.Dir(parent) {
			if seen[parent] {
				return unrealBuildError()
			}
		}
	}
	if executables != 1 {
		return unrealBuildError()
	}
	return nil
}

func inspectUnrealFile(f *zip.File) (bool, error) {
	size := f.UncompressedSize64
	if size > 3584<<20 {
		return false, unrealBuildError()
	}
	r, err := f.Open()
	if err != nil {
		return false, unrealBuildError()
	}
	defer func() { _ = r.Close() }()
	var hdr [20]byte
	n, err := io.ReadFull(r, hdr[:])
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return false, unrealBuildError()
	}
	// Use the canonical credential scanner on decompressed content, including the header.
	hasSecret := func(data []byte) bool {
		if !machineHasSecret(data) {
			return false
		}
		// UE HTTP format strings and ICU Slovak locale IDs are not API keys.
		// Match only the full, delimited literals inside those components.
		if strings.Contains(f.Name, "/Binaries/Linux/") {
			data = bytes.ReplaceAll(data, []byte("=Bearer %s\x01\x01\x00"), []byte{0})
			data = bytes.ReplaceAll(data, []byte("Bearer %s\r\n"), []byte{0})
		}
		if strings.HasSuffix(f.Name, "/translit/root.res") {
			for _, id := range []string{"sk-fonipa-t-sk", "sk-sk_FONIPA"} {
				data = bytes.ReplaceAll(data, []byte("\x00"+id+"\x00"), []byte{0})
			}
		}
		return machineHasSecret(data)
	}
	if err = scanMachineEntry(io.Discard, "asset", int64(size), io.MultiReader(bytes.NewReader(hdr[:n]), r), hasSecret); err != nil {
		return false, err
	}
	base := path.Base(f.Name)
	project := path.Base(path.Dir(path.Dir(path.Dir(f.Name))))
	return project != "Engine" && strings.HasSuffix(path.Dir(f.Name), "/Binaries/Linux") && (base == project || base == project+"-Linux-Shipping" || base == project+"-Linux-Development") && string(hdr[:6]) == "\x7fELF\x02\x01" && hdr[18] == 62 && hdr[19] == 0, nil
}
