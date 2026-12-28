package cli

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/helmcode/nan-cli/internal/api"
)

//go:embed gpu_unreal_editor_pack.py
var mrqLauncher string

type mrqPlan struct {
	TimeoutSeconds int64    `json:"timeout_seconds"`
	Project        string   `json:"project"`
	Arguments      []string `json:"arguments"`
	Runtime        string   `json:"runtime"`
	unrealSettings
}

type mrqManifest struct {
	machineManifest
	Settings mrqPlan `json:"settings"`
	Plan     string  `json:"plan"`
}

func (g gpuCommands) unrealEditorPack() *cobra.Command {
	var out string
	var opts editorOptions
	s := unrealSettings{Mode: "movie", Storage: machineLargeStorage}
	c := &cobra.Command{
		Use: "editor-pack PROJECT.uproject", Short: "Prepare an editable UE 5.9 project for remote Movie Render Queue offline",
		Long: `Pack a trusted UE 5.9 asset-only project on Linux or macOS. Include a
descriptor with MovieRenderPipeline enabled, Config INIs and Content assets.
Keep secrets out of the project. Scanning cannot find every credential.
The editor, Plugins, C++ modules and caches are excluded. Nothing runs or
uploads here. Remote execution requires large-v1 and a private installation
of your licensed Linux editor preconfigured by an operator for your account.
Check unreal_editor in capabilities. The external host can read the engine
and project and run project code.

--timeout limits editor runtime including shader compilation (45m by
default, up to 6h). A 240-minute rental also covers staging and collection.
The rental deadline can stop the job sooner. Allow time for both transfers.

Save the preset with 8-bit PNG output under {project_dir}/Saved/Renders,
one prefix and consecutive frame numbers starting at zero. Set the frame
rate and dimensions in Unreal. --fps declares the expected rate. It does
not change or measure timing. Render one pass of distinct frames.

Keep the --json result. Use sha256 to upload the archive and plan for
nan gpu machines unreal verify capture.zip --plan PLAN_SHA256 --distinct --json.
To recover plan, rerun editor-pack on identical inputs with the same CLI
and a fresh --out path. Verify the archive digest still matches.`,
		Example:     `  nan gpu machines unreal editor-pack Hall.uproject --map /Game/Hall --sequence /Game/Signal.Signal --preset /Game/Film.Film --width 1280 --height 720 --frames 60 --fps 24 --out hall.tar --json`,
		Annotations: map[string]string{"local-only": "true"}, Args: cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			if runtime.GOOS == "windows" {
				return gpuProblem("unsupported_platform", "pack projects on Linux or macOS", nil)
			}
			if out == "" || strings.HasPrefix(out, "-") {
				return gpuInvalid("provide --out NEW.tar outside the project")
			}
			if opts.timeout < time.Second || opts.timeout > 6*time.Hour || opts.timeout%time.Second != 0 {
				return gpuInvalid("use --timeout between 1s and 6h in whole seconds")
			}
			if !editorPackage.MatchString(opts.level) || !editorObject(opts.sequence) || !editorObject(opts.preset) {
				return gpuInvalid("provide --map /Game/Map, --sequence /Game/Sequence.Sequence and --preset /Game/Film.Film")
			}
			s.Batch = s.Total
			if err := s.validate(); err != nil {
				return err
			}
			var m mrqManifest
			if err := gpuSave(out, func(f *os.File) error {
				var err error
				m, err = packMRQ(args[0], opts, s, f)
				return err
			}); err != nil {
				return err
			}
			p := g().p
			if p.JSONMode() {
				return p.JSON(m)
			}
			for _, name := range m.Files {
				p.Line("  " + name)
			}
			p.Success("Packed %d bytes, SHA-256 %s", m.Bytes, m.SHA256)
			p.Line("Plan SHA-256 " + m.Plan)
			p.Note("Review all files before upload. Nothing uploaded or executed. Quote with --storage large-v1 --runtime %s --editor-sha256 EDITOR_SHA256.", m.Settings.Runtime)
			return nil
		},
	}
	f := c.Flags()
	f.StringVar(&out, "out", "", "New private tar archive outside the project")
	f.StringVar(&opts.level, "map", "", "Map package such as /Game/Hall")
	f.StringVar(&opts.sequence, "sequence", "", "Level sequence such as /Game/Signal.Signal")
	f.StringVar(&opts.preset, "preset", "", "Movie Render Queue preset such as /Game/Film.Film")
	f.DurationVar(&opts.timeout, "timeout", 45*time.Minute, "Editor time limit in whole seconds, 1s to 6h. Does not extend a rental")
	f.IntVar(&s.Total, "frames", 0, "Expected distinct frames, 1-4096 within the output budget")
	f.IntVar(&s.Width, "width", 0, "Expected frame width in pixels")
	f.IntVar(&s.Height, "height", 0, "Expected frame height in pixels")
	f.IntVar(&s.FPS, "fps", 0, "Declared frame rate in Unreal, 1-120")
	return c
}

func packMRQ(project string, opts editorOptions, s unrealSettings, dst *os.File) (mrqManifest, error) {
	var result mrqManifest
	dir, base := filepath.Dir(project), filepath.Base(project)
	if !machinePathSafe(base) || filepath.Ext(base) != ".uproject" || !machineName.MatchString(strings.TrimSuffix(base, ".uproject")) {
		return result, gpuInvalid("use a regular UE 5.9 .uproject with a safe ASCII filename")
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return result, machineProjectError()
	}
	src, err := os.OpenRoot(dir)
	if err != nil {
		return result, machineProjectError()
	}
	defer func() { _ = src.Close() }()
	opened, err := src.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		return result, machineProjectError()
	}
	// Stage the selected files privately. Plan validation, credential scans and
	// packing all see exactly the same bytes, even if the user saves an asset.
	tmp, err := os.MkdirTemp("", "nan-editor-pack-*")
	if err != nil {
		return result, gpuInvalid("cannot create a temporary project snapshot")
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	stage, err := os.OpenRoot(tmp)
	if err != nil {
		return result, machineProjectError()
	}
	defer func() { _ = stage.Close() }()
	// Resolve package names with exact case even on macOS, where an
	// ordinary Stat may find an asset that the Linux editor cannot load.
	required := map[string]bool{base: true}
	for name, ext := range map[string]string{opts.level: ".umap", opts.sequence: ".uasset", opts.preset: ".uasset"} {
		pkg, _, _ := strings.Cut(name, ".")
		required["Content/"+strings.TrimPrefix(pkg, "/Game/")+ext] = true
	}
	s.Build, err = snapshotMRQ(src, stage, base, required)
	if err != nil {
		return result, err
	}
	// Reuse the local planner's argument validation without probing an editor
	// on the user's machine or forwarding either of the local paths.
	opts.editor = filepath.Join(tmp, "UnrealEditor")
	plan, err := opts.plan(filepath.Join(tmp, base))
	if err != nil {
		return result, err
	}
	s.Launcher = fmt.Sprintf("%x", sha256.Sum256([]byte(mrqLauncher)))
	result.Settings = mrqPlan{
		Project: base, Runtime: machineEditorRuntime, unrealSettings: s, TimeoutSeconds: plan.TimeoutSeconds,
		Arguments: append(plan.Argv[2:], "-vulkan", "-nosound", "-DDC=(ProjectPak,InstalledEnginePak,Local)", "-stdout", "-FullStdOutLogOutput", "-NODEFAULTLOG"),
	}
	data, err := json.Marshal(result.Settings)
	if err != nil {
		return result, err
	}
	result.Plan = fmt.Sprintf("%x", sha256.Sum256(data))
	if err = stage.WriteFile("main.py", []byte(mrqLauncher), 0o600); err != nil {
		return result, err
	}
	if err = stage.WriteFile("render.json", data, 0o600); err != nil {
		return result, err
	}
	result.machineManifest, err = packMachine(stage, dst, api.GPUMachineLargeBytes)
	return result, err
}

var mrqSecret = regexp.MustCompile(`(?i)(?:secret|password|token|(?:api|access|private|secret)[_-]?key)[\x20\t"]*[:=][\x20\t"]*[^"\s,)]`)

func mrqInputError(name, message string) error {
	if machinePathSafe(name) {
		message = name + ": " + message
	}
	return gpuInvalid(message)
}

func mrqText(name string, data []byte) error {
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 || mrqSecret.Match(data) {
		return mrqInputError(name, "use UTF-8 project and configuration files without keys, tokens or passwords, including Android File Server tokens")
	}
	if !strings.HasSuffix(name, ".uproject") {
		return nil
	}
	var d struct {
		EngineAssociation string
		Modules           []json.RawMessage
		Plugins           []struct {
			Name    string
			Enabled bool
		}
	}
	if json.Unmarshal(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")), &d) != nil || d.EngineAssociation != "5.9" || len(d.Modules) > 0 {
		return mrqInputError(name, "use a UE 5.9 asset-only descriptor without C++ modules")
	}
	for _, p := range d.Plugins {
		if strings.EqualFold(p.Name, "MovieRenderPipeline") && p.Enabled {
			return nil
		}
	}
	return mrqInputError(name, "enable MovieRenderPipeline explicitly in the project descriptor")
}

// Copy only the selected descriptor, INIs and UE assets. Reject links and
// unexpected file types inside the two user-controlled input directories.
func snapshotMRQ(src, stage *os.Root, base string, required map[string]bool) (string, error) {
	hash := sha256.New()
	var total int64
	count := 0
	err := fs.WalkDir(src.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return mrqInputError(name, "cannot read project entry")
		}
		if name == "." {
			return nil
		}
		top, _, _ := strings.Cut(name, "/")
		if strings.EqualFold(top, "Plugins") || strings.EqualFold(top, "Source") {
			return gpuInvalid("use an asset-only project without Source or project Plugins")
		}
		if top != base && top != "Content" && top != "Config" {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.Name() == ".DS_Store" {
			info, err := d.Info()
			if err == nil && info.Mode().IsRegular() && machineSingleLink(info) {
				return nil
			}
			return gpuInvalid("only .DS_Store entries that are regular files without links can be skipped")
		}
		if !machinePathSafe(name) {
			return gpuInvalid("use safe ASCII paths up to 100 bytes without hidden files or credential names")
		}
		if d.IsDir() {
			if top == base {
				return mrqInputError(name, "expected a regular project descriptor")
			}
			if err := stage.Mkdir(name, 0o700); err != nil {
				return mrqInputError(name, "cannot stage project directory")
			}
			return nil
		}
		text := top == "Config" || name == base
		switch top {
		case "Config":
			if filepath.Ext(name) != ".ini" {
				return mrqInputError(name, "only .ini files are supported in Config")
			}
		case "Content":
			switch filepath.Ext(name) {
			case ".umap", ".uasset", ".ubulk", ".uexp", ".uptnl":
			default:
				return mrqInputError(name, "Content must contain only UE maps, assets and bulk data")
			}
		}
		info, err := d.Info()
		if err != nil || !info.Mode().IsRegular() || !machineSingleLink(info) {
			return mrqInputError(name, "use a regular file without symbolic or hard links")
		}
		if text && info.Size() > 1<<20 {
			return mrqInputError(name, "project descriptors and INIs must each fit in 1 MiB")
		}
		if info.Size() > api.GPUMachineLargeBytes {
			return mrqInputError(name, "file exceeds the 4 GiB project limit")
		}
		total += 512 + (info.Size()+511)/512*512
		count++
		if total > api.GPUMachineLargeBytes || count > maxMachineFiles-2 {
			return mrqInputError(name, "project exceeds 4 GiB or 4096 files including launcher and plan")
		}
		in, err := src.Open(name)
		if err != nil {
			return mrqInputError(name, "cannot open project file")
		}
		defer func() { _ = in.Close() }()
		opened, err := in.Stat()
		if err != nil || !os.SameFile(info, opened) || !machineSingleLink(opened) || info.Size() != opened.Size() {
			return mrqInputError(name, "file changed while packing")
		}
		out, err := stage.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return mrqInputError(name, "cannot create snapshot file")
		}
		_, _ = fmt.Fprintf(hash, "%s %d\n", name, info.Size())
		n, copyErr := io.Copy(io.MultiWriter(out, hash), io.LimitReader(in, info.Size()+1))
		if closeErr := out.Close(); copyErr != nil || closeErr != nil || n != info.Size() {
			return mrqInputError(name, "could not copy file, check free space and avoid edits while packing")
		}
		if n > 0 {
			delete(required, name)
		}
		if text {
			data, err := stage.ReadFile(name)
			if err != nil {
				return mrqInputError(name, "cannot read snapshot file")
			}
			return mrqText(name, data)
		}
		return nil
	})
	if err == nil && len(required) != 0 {
		return "", mrqInputError(slices.Sorted(maps.Keys(required))[0], "missing or empty file, check the exact case of the descriptor, map, sequence and preset")
	}
	return hex.EncodeToString(hash.Sum(nil)), err
}
