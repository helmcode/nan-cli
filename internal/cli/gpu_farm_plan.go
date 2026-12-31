package cli

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type farmPart struct {
	Spec farmRange `json:"range"`
	SHA  string    `json:"sha256"`
}

// An omitted runtime identifies every legacy farm plan. Keep its exact
// serialization so existing approvals and verified frame digests still work.
type farmRuntime string

const farmLeanRuntime farmRuntime = "blender-farm-4.5-v1"

func (r farmRuntime) name() string {
	if r == "" {
		return machineBlenderRuntime
	}
	return string(r)
}

type farmPlan struct {
	Runtime farmRuntime    `json:"runtime,omitempty"`
	Damaged []int          `json:"damaged_previous_range_indices,omitempty"`
	ID      string         `json:"id"`
	Scene   string         `json:"scene_sha256"`
	First   int            `json:"first"`
	Last    int            `json:"last"`
	Parts   []farmPart     `json:"parts"`
	Carried map[int]string `json:"previous,omitempty"`
}

func (p farmPlan) digest() string {
	data, _ := json.Marshal(p)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func farmFrames(first, last int) []int {
	if first < 1 || last > 999999 || last < first || last-first >= 2000 {
		return nil
	}
	frames := make([]int, last-first+1)
	for i := range frames {
		frames[i] = first + i
	}
	return frames
}

func farmSplit(frames []int, workers int) [][]int {
	if workers < 1 || workers > 4 || workers > len(frames) {
		return nil
	}
	ranges := make([][]int, workers)
	for i := range ranges {
		n := (len(frames) + workers - i - 1) / (workers - i)
		ranges[i], frames = frames[:n], frames[n:]
	}
	return ranges
}

func (p farmPlan) pending() []int {
	frames := farmFrames(p.First, p.Last)
	return slices.DeleteFunc(frames, func(f int) bool { _, done := p.Carried[f]; return done })
}

func (p farmPlan) valid() bool {
	if p.Runtime != "" && p.Runtime != farmLeanRuntime {
		return false
	}
	if id, e := hex.DecodeString(p.ID); e != nil || len(id) != 16 || !gpuIsolatedSHA.MatchString(p.Scene) {
		return false
	}
	for f, sha := range p.Carried {
		if f < p.First || f > p.Last || !gpuIsolatedSHA.MatchString(sha) {
			return false
		}
	}
	ranges := farmSplit(p.pending(), len(p.Parts))
	if len(ranges) == 0 {
		return false
	}
	base := p.Parts[0].Spec
	for i, r := range p.Parts {
		s := r.Spec
		if !gpuIsolatedSHA.MatchString(r.SHA) || s.Plan != p.ID || s.Index != i || !slices.Equal(s.Frames, ranges[i]) || !farmRangeFits(s) || s.Width != base.Width || s.Height != base.Height || s.Samples != base.Samples || s.Minutes != base.Minutes {
			return false
		}
	}
	return true
}

func farmFrameName(n int) string      { return fmt.Sprintf("frame-%06d.png", n) }
func (j *farmJournal) frames() string { return j.path("frames") }
func (j *farmJournal) checkFrames() error {
	st, err := j.root.Lstat("frames")
	if err != nil || !st.IsDir() || st.Mode().Perm()&0o077 != 0 {
		return farmInvalid()
	}
	return nil
}

func (j *farmJournal) load() (farmPlan, error) {
	var p farmPlan
	if j.read("plan.json", &p) != nil || !p.valid() || j.checkFrames() != nil {
		return p, farmInvalid()
	}
	for n, want := range p.Carried {
		if sha, err := farmHash(filepath.Join(j.frames(), farmFrameName(n))); err != nil || sha != want {
			return p, farmInvalid()
		}
	}
	return p, nil
}

func farmPrepare(scene, out string, p farmPlan, base farmRange, workers int, prior *farmJournal) (farmPlan, error) {
	if out == "" || strings.HasPrefix(out, "-") || !strings.EqualFold(filepath.Ext(scene), ".blend") {
		return p, gpuInvalid("supply a packed .blend and --out NEW_DIRECTORY")
	}
	sha, err := farmHash(scene)
	if err != nil || prior != nil && p.Scene != sha {
		return p, gpuInvalid("use the original packed scene, unchanged")
	}
	p.Scene = sha
	p.Parts = nil
	var id [16]byte
	rand.Read(id[:])
	p.ID = hex.EncodeToString(id[:])
	ranges := farmSplit(p.pending(), workers)
	if len(ranges) == 0 {
		return p, gpuInvalid("use 1 to 4 workers, at most one per pending frame, with 1 to 2000 frames in 1..999999")
	}
	for i, frames := range ranges {
		base.Plan, base.Index, base.Frames = p.ID, i, frames
		if !farmRangeFits(base) {
			return p, gpuInvalid("each range must fit a 256 MiB checkpoint. Try more workers, fewer frames or a lower resolution. Check dimensions, samples and minutes")
		}
		p.Parts = append(p.Parts, farmPart{Spec: base})
	}
	if os.Mkdir(out, 0o700) != nil {
		return p, gpuInvalid("choose a new private farm directory")
	}
	j, err := openFarm(out)
	if err != nil {
		return p, err
	}
	defer j.close()
	if j.root.Mkdir("frames", 0o700) != nil {
		return p, farmInvalid()
	}
	for n, want := range p.Carried {
		name := farmFrameName(n)

		if prior == nil {
			return p, farmInvalid()
		}
		src := filepath.Join(prior.frames(), name)
		data, e := os.ReadFile(src) // #nosec G304 -- verified frame from a private farm
		if e != nil || fmt.Sprintf("%x", sha256.Sum256(data)) != want {
			return p, farmInvalid()
		}
		file, e := j.root.OpenFile(filepath.Join("frames", name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if e != nil {
			return p, farmInvalid()
		}
		_, e = file.Write(data)
		if e == nil {
			e = file.Sync()
		}
		if closeErr := file.Close(); closeErr != nil || e != nil {
			return p, farmInvalid()
		}
	}
	for i, r := range p.Parts {
		p.Parts[i].SHA, err = farmPack(scene, j.archive(i), r.Spec, p.Scene)
		if err != nil {
			return p, err
		}
	}
	if check, e := farmHash(scene); e != nil || check != p.Scene || !p.valid() {
		return p, farmInvalid()
	}
	return p, j.write("plan.json", p)
}
