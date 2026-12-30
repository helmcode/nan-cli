package cli

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/helmcode/nan-cli/internal/api"
)

func farmPackExample() farmRange {
	return farmRange{Plan: strings.Repeat("a", 32), Index: 1, Frames: []int{1, 3, 999999}, Width: 1440, Height: 810, Samples: 96, Minutes: 90}
}

func TestFarmPackLimits(t *testing.T) {
	for _, tc := range []struct {
		name   string
		modify func(*farmRange)
		ok     bool
	}{
		{"smallest", func(s *farmRange) { s.Index = 0; s.Width = 64; s.Height = 64; s.Samples = 1; s.Minutes = 37 }, true},
		{"largest", func(s *farmRange) { s.Index = 3; s.Width = 4096; s.Height = 4096; s.Samples = 4096; s.Minutes = 480 }, true},
		{"invalid plan", func(s *farmRange) { s.Plan = strings.Repeat("Z", 32) }, false},
		{"extra worker", func(s *farmRange) { s.Index = 4 }, false},
		{"unsorted", func(s *farmRange) { s.Frames = []int{2, 1} }, false},
		{"empty", func(s *farmRange) { s.Frames = nil }, false},
		{"negative frame", func(s *farmRange) { s.Frames = []int{-1} }, false},
		{"seven digit frame", func(s *farmRange) { s.Frames = []int{1000000} }, false},
		{"duplicate", func(s *farmRange) { s.Frames = []int{7, 7} }, false},
		{"narrow", func(s *farmRange) { s.Width = 63 }, false},
		{"high", func(s *farmRange) { s.Height = 4097 }, false},
		{"samples", func(s *farmRange) { s.Samples = 4097 }, false},
		{"too short", func(s *farmRange) { s.Minutes = 36 }, false},
		{"too long", func(s *farmRange) { s.Minutes = 481 }, false},
		{"seventy two frames", func(s *farmRange) {
			s.Frames = nil
			for i := 1; i <= 72; i++ {
				s.Frames = append(s.Frames, i)
			}
		}, true},
		{"checkpoint overflow", func(s *farmRange) {
			s.Frames = nil
			for i := 1; i <= 75; i++ {
				s.Frames = append(s.Frames, i)
			}
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := farmPackExample()
			tc.modify(&s)
			if got := farmRangeFits(s); got != tc.ok {
				t.Fatalf("farmRangeFits = %v, want %v", got, tc.ok)
			}
		})
	}
}

func TestFarmPackCanonical(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("machine packing needs Unix file metadata")
	}
	root := t.TempDir()
	scene := filepath.Join(root, "original.blend")
	input := []byte("BLENDER-v405sample")
	if err := os.WriteFile(scene, input, 0o600); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(root, "project.tar")
	spec := farmPackExample()
	expected := fmt.Sprintf("%x", sha256.Sum256(input))
	sha, err := farmPack(scene, dest, spec, expected)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(data)
	if sha != hex.EncodeToString(hash[:]) || bytes.Contains(data, []byte(scene)) {
		t.Fatal("unexpected digest or local path")
	}
	snapshot, err := os.CreateTemp(root, "snapshot-")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = snapshot.Close() }()
	if _, err = snapshotMachine(dest, sha, snapshot, api.GPUMachineLargeBytes); err != nil {
		t.Fatal(err)
	}
	entries := map[string][]byte{}
	tr := tar.NewReader(bytes.NewReader(data))
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		entries[hdr.Name], err = io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
	}
	var got farmRange
	if len(entries) != 4 || !bytes.Equal(entries["scene.blend"], input) || len(entries["main.py"]) == 0 || len(entries["render.py"]) == 0 ||
		json.Unmarshal(entries["range.json"], &got) != nil || !reflect.DeepEqual(got, spec) {
		t.Fatalf("invalid archive manifest: %+v", got)
	}
	if _, err = farmPack(scene, dest, spec, expected); err == nil {
		t.Fatal("overwrote a project")
	}
	if next, err := farmPack(scene, filepath.Join(root, "copy.tar"), spec, expected); err != nil || next != sha {
		t.Fatalf("not deterministic: %v", err)
	}
	spec.Index++
	if next, err := farmPack(scene, filepath.Join(root, "other.tar"), spec, expected); err != nil || next == sha {
		t.Fatalf("not bound to range: %v", err)
	}
}

func TestFarmPackRejectsUnsafeInput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("machine packing needs Unix file metadata")
	}
	for _, scenario := range []string{"link", "hardlink", "secret", "empty", "wrong type", "staging too long", "invalid range", "changed scene"} {
		t.Run(scenario, func(t *testing.T) {
			root := t.TempDir()
			file := filepath.Join(root, "source.blend")
			spec := farmPackExample()
			data := []byte("BLENDER-v405example")
			switch scenario {
			case "secret":
				data = append(data, []byte("-----BEGIN PRIVATE KEY-----")...)
			case "empty":
				data = nil
			case "wrong type":
				data = []byte("plain text")
			case "invalid range":
				spec.Frames = nil
			case "staging too long":
				spec.Minutes = 37
			}
			if err := os.WriteFile(file, data, 0o600); err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "staging too long":
				if err := os.Truncate(file, 48<<20); err != nil {
					t.Fatal(err)
				}
			case "link", "hardlink":
				link := os.Link
				if scenario == "link" {
					link = os.Symlink
				}
				newName := filepath.Join(root, "copy.blend")
				if err := link(file, newName); err != nil {
					t.Fatal(err)
				}
				file = newName
			}
			out := filepath.Join(root, "result.tar")
			expected := fmt.Sprintf("%x", sha256.Sum256(data))
			if scenario == "changed scene" {
				expected = strings.Repeat("a", 64)
			}
			if _, err := farmPack(file, out, spec, expected); err == nil {
				t.Fatal("accepted invalid scene")
			}
			if _, err := os.Lstat(out); !os.IsNotExist(err) {
				t.Fatal("published partial project")
			}
		})
	}
}

func TestFarmPackGuest(t *testing.T) {
	if testing.Short() {
		t.Skip("requires Python")
	}
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 unavailable")
	}
	command := exec.CommandContext(t.Context(), python, "-B", "farmassets/test_guest.py")
	if out, err := command.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestFarmPackGuestArchive(t *testing.T) {
	if testing.Short() || runtime.GOOS == "windows" {
		t.Skip("requires Python and Unix file metadata")
	}
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 unavailable")
	}
	spec, manifest, first, _ := farmVerifyFixture(t)
	work := t.TempDir()
	for _, entry := range []farmTestEntry{manifest, first} {
		if err := os.WriteFile(filepath.Join(work, entry.name), entry.data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	script := `from pathlib import Path
import sys
from farmassets import main
root = Path(sys.argv[1])
main.publish(root, "checkpoint.bin", [root / sys.argv[2]], (root / "manifest.json").read_bytes(), "Rendering")
`
	cmd := exec.CommandContext(t.Context(), python, "-B", "-c", script, work, first.name)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
	frames, err := farmVerify(filepath.Join(work, "checkpoint.bin"), farmVerifyDest(t), spec)
	if err != nil || len(frames) != 1 || frames[0] != spec.Frames[0] {
		t.Fatalf("invalid guest checkpoint %v %v", frames, err)
	}
}
