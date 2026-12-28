package cli

import "github.com/spf13/cobra"

func (g gpuCommands) unreal() *cobra.Command {
	cmd := &cobra.Command{Use: "unreal", Short: "Prepare projects for remote Movie Render Queue, run a local editor or package Linux builds"}
	cmd.AddCommand(g.unrealEditor(), g.unrealEditorCache(), g.unrealEditorPack(), g.unrealPack(), g.unrealVerify())
	return cmd
}
