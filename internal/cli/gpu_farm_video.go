package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"image"
	"image/draw"
	"image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
)

type farmVerified struct {
	Digest string         `json:"plan_sha256"`
	Frames map[int]string `json:"frames"`
}

func (j *farmJournal) saveVerified(p farmPlan, v farmReport) error {
	if !v.Complete {
		return nil
	}
	if j.exists("verified.json") {
		var prior farmVerified
		if j.read("verified.json", &prior) != nil || prior.Digest != p.digest() {
			return farmInvalid()
		}
		for n, s := range v.hashes {
			if prior.Frames[n] != s {
				return farmInvalid()
			}
		}
		return nil
	}
	return j.write("verified.json", farmVerified{p.digest(), v.hashes})
}

// Pipe fixed-size pixels to the encoder. No file names, compressed media,
// process flags or metadata from a remote host are passed to FFmpeg.
func (j *farmJournal) pixels(w io.Writer, s farmRange, n int, sha string) error {
	name := filepath.Join("frames", farmFrameName(n))
	st, err := j.root.Lstat(name)
	if err != nil || !st.Mode().IsRegular() || !machineSingleLink(st) || st.Size() > farmFrameBytes(s) {
		return farmInvalid()
	}
	data, err := j.root.ReadFile(name)
	if err != nil || fmt.Sprintf("%x", sha256.Sum256(data)) != sha || !farmRGB(data, s) {
		return farmInvalid()
	}
	frame, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return farmInvalid()
	}
	raw := image.NewRGBA(frame.Bounds())
	draw.Draw(raw, raw.Bounds(), frame, image.Point{}, draw.Src)
	_, err = w.Write(raw.Pix)
	return err
}

func (j *farmJournal) assemble(ctx context.Context, p farmPlan, out string, fps int) error {
	var done farmVerified
	if j.read("verified.json", &done) != nil || done.Digest != p.digest() || len(done.Frames) != p.Last-p.First+1 {
		return gpuInvalid("run farm wait and verify every frame before assembly")
	}
	s := p.Parts[0].Spec
	if fps < 1 || fps > 120 || !strings.EqualFold(filepath.Ext(out), ".mp4") || s.Width%2 != 0 || s.Height%2 != 0 {
		return gpuInvalid("use --out NEW.mp4 with even frame dimensions and --fps 1 to 120")
	}
	return gpuSave(out, func(f *os.File) error {
		// #nosec G204 -- constant binary and flags, variable arguments are only bounded integer dimensions and fps.
		cmd := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-nostdin", "-f", "rawvideo", "-pix_fmt", "rgba", "-video_size", fmt.Sprintf("%dx%d", s.Width, s.Height), "-framerate", strconv.Itoa(fps), "-i", "pipe:0", "-an", "-c:v", "libx264", "-crf", "16", "-pix_fmt", "yuv420p", "-movflags", "frag_keyframe+empty_moov", "-f", "mp4", "pipe:1")
		cmd.Stdout = f
		input, err := cmd.StdinPipe()
		if err != nil {
			return err
		}
		if err = cmd.Start(); err != nil {
			_ = input.Close()
			return gpuInvalid("install FFmpeg with libx264 on your PATH to assemble video")
		}
		for n := p.First; n <= p.Last; n++ {
			if err = j.pixels(input, s, n, done.Frames[n]); err != nil {
				break
			}
		}
		_ = input.Close()
		if e := cmd.Wait(); err != nil || e != nil {
			return gpuInvalid("frame check or FFmpeg failed. Check the original frames and libx264 support")
		}
		return f.Sync()
	})
}

func (g gpuCommands) farmAssemble() *cobra.Command {
	var out string
	var fps int
	cmd := &cobra.Command{
		Use: "assemble DIRECTORY", Short: "Encode verified frames offline with local FFmpeg and libx264", Annotations: map[string]string{"local-only": "true"}, Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			j, err := openFarm(args[0])
			if err != nil {
				return err
			}
			defer j.close()
			p, err := j.load()
			if err != nil {
				return err
			}
			if err = j.assemble(c.Context(), p, out, fps); err != nil {
				return err
			}
			pr := g().p
			if pr.JSONMode() {
				return pr.JSON(map[string]int{"frames": p.Last - p.First + 1, "fps": fps})
			}
			pr.Success("Saved %d frames at %d fps", p.Last-p.First+1, fps)
			return nil
		},
	}
	cmd.Flags().StringVar(&out, "out", "", "New local MP4 path")
	cmd.Flags().IntVar(&fps, "fps", 24, "Playback frames per second")
	return cmd
}
