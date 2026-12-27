package main

import (
	"testing"

	"github.com/spf13/cobra"
)

func TestQuietPreview(t *testing.T) {
	c := &cobra.Command{Use: "change"}
	c.Flags().Bool("dry-run", false, "")
	for _, arg := range []string{"--dry-run", "--dry-run=true", "--dry-run=1"} {
		if !preview(c, []string{"change", "name", arg}) || preview(c, []string{"change", "name", "--", arg}) {
			t.Errorf("preview %s", arg)
		}
	}
	if preview(c, []string{"change", "--dry-run=false"}) || preview(nil, []string{"--dry-run"}) {
		t.Error("non-preview")
	}
}
