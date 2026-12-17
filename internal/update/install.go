package update

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/helmcode/nan-cli/internal/api"
	"github.com/helmcode/nan-cli/internal/build"
)

// Result describes the copy that started the command. Available means
// a newer release was found, Updated means it was installed on disk.
type Result struct {
	Backup    string `json:"backup,omitempty"`
	Current   string `json:"current"`
	Latest    string `json:"latest"`
	Available bool   `json:"available"`
	Updated   bool   `json:"updated"`
}

// Run only runs on explicit request. Bypass the daily notification cache.
func Run(ctx context.Context, check bool) (Result, error) {
	if check {
		return install(ctx, "", build.Version, true, api.LatestRelease, download)
	}
	exe, err := os.Executable()
	if err != nil {
		return Result{}, err
	}
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		return Result{}, err
	}
	return install(ctx, exe, build.Version, check, api.LatestRelease, download)
}

func install(ctx context.Context, exe, current string, check bool, latest func(context.Context) (*api.Release, error), fetch func(context.Context, string, string) ([]byte, error)) (Result, error) {
	result := Result{Current: current}
	var original os.FileInfo
	if !check {
		// Capture the file identity before either network request, including on
		// Windows where a path-based FileInfo can defer looking it up.
		f, err := os.Open(exe) //nolint:gosec // the resolved path of this process
		if err != nil {
			return result, err
		}
		original, err = f.Stat()
		_ = f.Close()
		if err != nil {
			return result, err
		}
	}
	rel, err := latest(ctx)
	if err != nil {
		return result, fmt.Errorf("could not check GitHub for a nan release: %w", err)
	}
	if !validReleaseVersion(rel.Version) {
		return result, errors.New("invalid stable release version from GitHub")
	}
	result.Latest = rel.Version
	if !validReleaseVersion(current) {
		if check {
			return result, nil
		}
		return result, errors.New("update development builds from their source")
	}
	result.Available = Newer(rel.Version, current)
	if !result.Available || check {
		return result, nil
	}

	name := archiveName(rel.Version)
	var digest string
	for _, asset := range rel.Assets {
		if asset.Name != name {
			continue
		}
		if digest != "" || asset.Digest == "" {
			return result, fmt.Errorf("missing or ambiguous checksum for %s", name)
		}
		digest = asset.Digest
	}
	if digest == "" {
		return result, fmt.Errorf("release archive %s is unavailable, try again later", name)
	}
	binary, err := fetch(ctx, rel.Version, digest)
	if err != nil {
		return result, fmt.Errorf("cannot install nan %s: %w", rel.Version, err)
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if err := result.replace(exe, original, binary); err != nil {
		return result, err
	}
	result.Updated = true
	return result, nil
}
