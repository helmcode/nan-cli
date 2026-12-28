package cli

import (
	"encoding/json"
	"fmt"
	"os"
)

// Only validated Unreal object paths can reach the planner. Never forward raw
// flags or filenames from the local shot list to the editor.
type mrqShotInput struct {
	options editorOptions
	frames  int
}

type mrqShotPlan struct {
	Arguments []string `json:"arguments"`
	Frames    int      `json:"frames"`
}

func readMRQShots(path string) ([]mrqShotInput, int, error) {
	// Go's struct decoder folds Unicode field names. Check the exact names
	// with maps so even escaped aliases cannot overwrite a field.
	var manifest map[string][]map[string]json.RawMessage
	info, err := os.Lstat(path)
	if err != nil || !machineSingleLink(info) {
		return nil, 0, gpuInvalid("use a regular --shots JSON file without links")
	}
	raw, err := readGPURegularFile(path, 64<<10)
	if err != nil || !decodeGPUJSON(raw, &manifest, true, true) || len(manifest) != 1 || len(manifest["shots"]) < 1 || len(manifest["shots"]) > 32 {
		return nil, 0, gpuInvalid("provide a JSON object with 1-32 entries in shots, up to 64 KiB, without extra or duplicate keys")
	}
	shots := make([]mrqShotInput, len(manifest["shots"]))
	total := 0
	for i, s := range manifest["shots"] {
		var frames int
		if json.Unmarshal(s["frames"], &frames) != nil || frames < 1 || frames > 4096-total {
			return nil, 0, gpuInvalid(fmt.Sprintf("check frames for shot %d. Each shot needs at least one frame and the entire list allows 4096", i+1))
		}
		var o editorOptions
		switch {
		case len(s) == 2 && json.Unmarshal(s["queue"], &o.queue) == nil && editorObject(o.queue):
		case len(s) == 4 && json.Unmarshal(s["map"], &o.level) == nil && editorPackage.MatchString(o.level) &&
			json.Unmarshal(s["sequence"], &o.sequence) == nil && editorObject(o.sequence) &&
			json.Unmarshal(s["preset"], &o.preset) == nil && editorObject(o.preset):
		default:
			return nil, 0, gpuInvalid(fmt.Sprintf("shot %d requires queue alone or map, sequence and preset using /Game paths", i+1))
		}
		total += frames
		shots[i] = mrqShotInput{options: o, frames: frames}
	}
	return shots, total, nil
}
