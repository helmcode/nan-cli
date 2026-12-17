package update

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/helmcode/nan-cli/internal/api"
)

func TestManualUpdate(t *testing.T) {
	for _, tc := range []struct {
		name, version                                                   string
		check, duplicate, missing, fail, cancel, wantError, wantInstall bool
	}{
		{name: "check only", version: "0.3.0", check: true},
		{name: "upgrade", version: "0.3.0", wantInstall: true},
		{name: "current", version: "0.2.9"},
		{name: "never downgrade", version: "0.2.8"},
		{name: "malformed", version: "0.3.0/../tag", wantError: true},
		{name: "preview", version: "0.3.0-rc.1", wantError: true},
		{name: "duplicate", version: "0.3.0", duplicate: true, wantError: true},
		{name: "incomplete release", version: "0.3.0", missing: true, wantError: true},
		{name: "failed verification", version: "0.3.0", fail: true, wantError: true},
		{name: "cancelled before commit", version: "0.3.0", cancel: true, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exe := filepath.Join(t.TempDir(), "nan")
			if err := os.WriteFile(exe, []byte("original"), 0o755); err != nil {
				t.Fatal(err)
			}
			rel := &api.Release{Version: tc.version}
			asset := api.ReleaseAsset{Name: archiveName(tc.version), Digest: "test-digest"}
			if !tc.missing {
				rel.Assets = []api.ReleaseAsset{{Name: "unrelated"}, asset}
			}
			if tc.duplicate {
				rel.Assets = append(rel.Assets, asset)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			fetched := 0
			fetch := func(_ context.Context, v, d string) ([]byte, error) {
				fetched++
				if v != tc.version || d != asset.Digest {
					t.Fatalf("unexpected asset %q %q", v, d)
				}
				if tc.fail {
					return nil, errors.New("mismatch")
				}
				if tc.cancel {
					cancel()
				}
				return []byte("updated"), nil
			}
			st, err := install(ctx, exe, "0.2.9", tc.check, func(context.Context) (*api.Release, error) { return rel, nil }, fetch)
			if (err != nil) != tc.wantError {
				t.Fatalf("unexpected error %v", err)
			}
			if (fetched > 0) != (tc.wantInstall || tc.fail || tc.cancel) || fetched > 1 {
				t.Errorf("downloads: %d", fetched)
			}
			if st.Updated != tc.wantInstall {
				t.Errorf("wrong status %+v", st)
			}
			if !tc.wantError && (st.Current != "0.2.9" || st.Latest != tc.version || st.Available != (tc.check || tc.wantInstall)) {
				t.Errorf("result %+v", st)
			}
			got, err := os.ReadFile(exe)
			want := "original"
			if tc.wantInstall {
				want = "updated"
			}
			if err != nil || string(got) != want {
				t.Fatalf("installed %q: %v", got, err)
			}
		})
	}
}

func TestCheckNeedsNoInstallAccess(t *testing.T) {
	latest := func(context.Context) (*api.Release, error) { return &api.Release{Version: "1.2.3"}, nil }
	for _, current := range []string{"1.0.0", "1.0.0-dev"} {
		st, err := install(t.Context(), filepath.Join(t.TempDir(), "absent"), current, true, latest, nil)
		if err != nil || st.Latest != "1.2.3" || st.Updated || st.Available != (current == "1.0.0") {
			t.Fatalf("%+v %v", st, err)
		}
	}
}
