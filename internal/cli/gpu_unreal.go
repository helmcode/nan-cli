package cli

import "github.com/spf13/cobra"

func (g gpuCommands) unreal() *cobra.Command {
	cmd := &cobra.Command{Use: "unreal", Short: "Prepare Unreal builds for a GPU or run Movie Render Queue locally"}
	cmd.AddCommand(g.unrealEditor(), g.unrealPack(), g.unrealVerify())
	return cmd
}
