package cli

import (
	"encoding/json"
	"fmt"

	"github.com/spf13/cobra"
)

var metricsCmd = &cobra.Command{
	Use:     "metrics",
	Short:   "Metrics and usage information",
	Example: "  nan metrics usage --json",
}

var metricsUsageCmd = &cobra.Command{
	Use:   "usage",
	Short: "Show usage metrics",
	Long: `Show the tokens your account has used. The answer is always JSON, with or
without --json:

  last24h, last30d, allTime   total tokens, and input and output per model
  timeSeries                  the last 30 days, per day (UTC) and model; a day
                              without usage is absent

It uses the session from nan auth login; a platform token or an API key does
not work here. Check the session with nan auth status --json. It only reads:
no coding tool has to be set up.`,
	Example: "  nan metrics usage --json",
	RunE:    runMetricsUsage,
}

func init() {
	metricsCmd.AddCommand(metricsUsageCmd)
}

func runMetricsUsage(cmd *cobra.Command, _ []string) error {
	sess, err := requireSession("nan metrics usage")
	if err != nil {
		return err
	}

	client := newAPIClient(sess.Token)
	// The typed answer, not the platform's JSON as it came: like `nan me`,
	// this prints what was chosen to show, and a field the platform adds
	// for itself tomorrow does not reach the member's terminal or logs.
	usage, err := client.Usage(cmd.Context())
	if err != nil {
		return err
	}

	out, _ := json.MarshalIndent(usage, "", "  ")
	fmt.Println(string(out))
	return nil
}
