package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
	"unicode"

	"github.com/spf13/cobra"
)

type unrealEditorPlan struct {
	TimeoutSeconds  int64    `json:"timeout_seconds"`
	LocalOnly       bool     `json:"local_only"`
	EditorAvailable bool     `json:"editor_available"`
	Executed        bool     `json:"executed"`
	FramesVerified  bool     `json:"frames_verified"`
	Argv            []string `json:"argv"`
}

type editorOptions struct {
	timeout                                time.Duration
	editor, level, sequence, preset, queue string
	execute                                bool
}

func (g gpuCommands) unrealEditor() *cobra.Command {
	var opts editorOptions
	cmd := &cobra.Command{
		Use: "editor PROJECT.uproject", Short: "Plan or run Movie Render Queue locally with an installed Unreal Editor",
		Long: `Plan a local UE5 Movie Render Queue invocation. Supply a local project and
an absolute editor path. The editor may be absent when planning. Use either
a saved --queue or a --map with --sequence and --preset. The project's Movie
Render Queue plugin must be enabled. Output paths and frame ranges come
from the saved Unreal settings. JSON includes local paths.

Only use --execute with an installed, licensed editor and trusted projects,
plugins and presets. They run as your user, outside the Machines sandbox,
and may overwrite files. The CLI starts no GPU rental and uploads nothing.
On Windows only planning is supported. Linux and macOS can run the
editor with a timeout. The CLI discards stdout and stderr. Check the
project logs in Saved/Logs and the rendered files
even after a clean exit. This command does not verify output frames.`,
		Example: `  nan gpu machines unreal editor Hall.uproject --editor /opt/UE/Engine/Binaries/Linux/UnrealEditor --map /Game/Maps/Hall --sequence /Game/Seq/Shot.Shot --preset /Game/Presets/Film.Film --json
  nan gpu machines unreal editor Hall.uproject --editor /opt/UE/Engine/Binaries/Linux/UnrealEditor --queue /Game/Queues/Hall.Hall --execute`,
		Annotations: map[string]string{"local-only": "true"},
		Args:        cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			plan, err := opts.plan(args[0])
			if err != nil {
				return err
			}
			if opts.execute {
				if !plan.EditorAvailable {
					return gpuInvalid("install Unreal Editor and supply its executable with --editor")
				}
				if err := runUnrealEditor(c.Context(), plan.Argv, opts.timeout); err != nil {
					return err
				}
				plan.Executed = true
			}
			p := g().p
			if p.JSONMode() {
				return p.JSON(plan)
			}
			if plan.Executed {
				p.Line("Unreal Editor exited successfully. Verify the frames in your preset's output directory.")
			} else {
				p.Line("Local plan only. Review the project and preset before using --execute.")
				if !plan.EditorAvailable {
					p.Note("Editor not found. Install it or change --editor before executing.")
				}
			}
			p.Line(fmt.Sprintf("Arguments: %q", plan.Argv))
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&opts.editor, "editor", "", "Absolute path to UnrealEditor or UnrealEditor-Cmd")
	f.StringVar(&opts.level, "map", "", "Map package path such as /Game/Maps/Hall")
	f.StringVar(&opts.sequence, "sequence", "", "Level Sequence object path such as /Game/Seq/Shot.Shot")
	f.StringVar(&opts.preset, "preset", "", "Movie Render Queue preset object path")
	f.StringVar(&opts.queue, "queue", "", "Saved queue object path for one or more jobs")
	f.DurationVar(&opts.timeout, "timeout", 8*time.Hour, "Maximum local editor run time, 1s to 168h in whole seconds")
	f.BoolVar(&opts.execute, "execute", false, "Run the trusted project in your local editor and wait for exit")
	return cmd
}

var editorPackage = regexp.MustCompile(`^/Game(/[a-zA-Z0-9_]+)+$`)

func editorObject(path string) bool {
	pkg, name, ok := strings.Cut(path, ".")
	return ok && editorPackage.MatchString(pkg) && strings.HasSuffix(pkg, "/"+name)
}

func (o editorOptions) plan(path string) (unrealEditorPlan, error) {
	var p unrealEditorPlan
	if o.timeout < time.Second || o.timeout > 7*24*time.Hour || o.timeout%time.Second != 0 {
		return p, gpuInvalid("use --timeout between 1s and 168h in whole seconds")
	}
	p.TimeoutSeconds = int64(o.timeout / time.Second)
	project, err := filepath.Abs(path)
	if err != nil || !strings.EqualFold(filepath.Ext(path), ".uproject") || !editorPath(project) {
		return p, gpuInvalid("provide a local .uproject file")
	}
	raw, err := readGPURegularFile(project, 1<<20)
	var desc struct {
		FileVersion int
		Plugins     []struct {
			Name    string
			Enabled *bool
		}
	}
	if err != nil || json.Unmarshal(bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf")), &desc) != nil || desc.FileVersion <= 0 {
		return p, gpuInvalid("use a regular .uproject JSON descriptor up to 1 MiB with a positive FileVersion")
	}
	for _, plugin := range desc.Plugins {
		if strings.EqualFold(plugin.Name, "MovieRenderPipeline") && plugin.Enabled != nil && !*plugin.Enabled {
			return p, gpuInvalid("enable Movie Render Queue in the project and restart the editor")
		}
	}
	name := filepath.Base(o.editor)
	if runtime.GOOS == "windows" {
		if !strings.HasSuffix(name, ".exe") {
			return p, gpuInvalid("use the Unreal Editor .exe file")
		}
		name = strings.TrimSuffix(name, ".exe")
	}
	if !filepath.IsAbs(o.editor) || !editorPath(o.editor) || (name != "UnrealEditor" && name != "UnrealEditor-Cmd") {
		return p, gpuInvalid("set --editor to an absolute path to UnrealEditor or UnrealEditor-Cmd")
	}
	info, err := os.Lstat(o.editor)
	switch {
	case err == nil:
		if !info.Mode().IsRegular() || runtime.GOOS != "windows" && info.Mode().Perm()&0o111 == 0 {
			return p, gpuInvalid("select the regular editor executable directly, without a symlink")
		}
		p.EditorAvailable = true
	case !errors.Is(err, os.ErrNotExist):
		return p, gpuInvalid("cannot inspect --editor")
	}
	p.LocalOnly = true
	p.Argv = []string{o.editor, project}
	switch {
	case editorObject(o.queue) && o.level == "" && o.sequence == "" && o.preset == "":
		p.Argv = append(p.Argv, "-game", "-MoviePipelineConfig="+o.queue)
	case o.queue == "" && editorPackage.MatchString(o.level) && editorObject(o.sequence) && editorObject(o.preset):
		p.Argv = append(p.Argv, o.level, "-game", "-LevelSequence="+o.sequence, "-MoviePipelineConfig="+o.preset)
	default:
		return p, gpuInvalid("use --queue alone or --map /Game/Maps/Hall with --sequence and --preset. Use /Game/Folder/Name.Name for object paths")
	}
	p.Argv = append(p.Argv, "-RenderOffscreen", "-unattended", "-nosplash", "-NoCrashDialog")
	return p, nil
}

func editorPath(path string) bool {
	return filepath.Clean(path) == path && !strings.ContainsAny(path, "\"?#") && !strings.ContainsFunc(path, unicode.IsControl)
}
