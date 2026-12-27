package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/helmcode/nan-cli/internal/api"
)

var appEnvKey = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)

func newAppsEnvCmd(get func() *app, space *string) *cobra.Command {
	var scope string
	cmd := &cobra.Command{
		Use: "env", Short: "List variable names or change one variable at a time",
		Long: `Runtime changes need a restart. Build variables are public build arguments
and take effect on the next deployment. Never put secrets in build variables.`,
		Args: cobra.ArbitraryArgs, RunE: appSubcommand,
	}
	cmd.PersistentFlags().StringVar(&scope, "scope", "runtime", "Variable scope (runtime or build)")
	validate := func() error {
		if scope != "runtime" && scope != "build" {
			return usageErrorf("use --scope runtime or --scope build")
		}
		return nil
	}
	list := &cobra.Command{
		Use: "list APP", Aliases: []string{"ls"}, Short: "List variable names without their values", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := validate(); err != nil {
				return err
			}
			a := get()
			item, err := resolveApp(cmd, a, *space, args[0])
			if err != nil {
				return err
			}
			return listAppEnv(cmd.Context(), a, item, scope)
		},
	}
	cmd.AddCommand(list)
	for _, action := range []string{"set", "rm"} {
		var ch appChange
		var file string
		var stdin, public bool
		write := &cobra.Command{
			Use: action + " APP NAME", Short: "Remove one variable", Args: cobra.ExactArgs(2),
			RunE: func(cmd *cobra.Command, args []string) error {
				if err := validate(); err != nil {
					return err
				}
				if !appEnvKey.MatchString(args[1]) {
					return usageErrorf("use uppercase letters, digits and _ for NAME, starting with a letter or _")
				}
				if action == "set" {
					if (scope == "build") != public {
						return usageErrorf("build variables are public, use --scope build --public only for non-sensitive values")
					}
					if (stdin && file != "") || (cmd.Flags().Changed("value-file") && file == "") || (!ch.dryRun && !stdin && file == "") {
						return usageErrorf("read the value with --value-file PATH or --value-stdin")
					}
				}
				a := get()
				item, err := resolveApp(cmd, a, *space, args[0])
				if err != nil {
					return err
				}
				op := appAction{Action: "remove", DryRun: ch.dryRun, ID: item.ID, Name: item.Name, SpaceID: item.SpaceID, Scope: scope, Variable: args[1]}
				if action == "set" {
					op.Action = "set"
				}
				return changeAppEnv(cmd.Context(), a, item, op, ch.yes, file, stdin)
			},
		}
		ch.flags(write)
		if action == "set" {
			write.Short = "Set or replace one variable from a file or pipe"
			write.Long = `Set or overwrite one variable. Use a file or pipe (up to 16 KiB of UTF-8).
One trailing newline is dropped. A dry run skips reading the value.
Use --scope build --public only for values that can appear in the image.`
			write.Example = `  nan apps env set web MODE --value-file ./mode.txt
  printf '%s' production | nan apps env set web MODE --value-stdin --yes`
			write.Flags().StringVar(&file, "value-file", "", "Read the value from a file")
			write.Flags().BoolVar(&stdin, "value-stdin", false, "Read the value from a pipe")
			write.Flags().BoolVar(&public, "public", false, "Acknowledge that this build variable can appear in the image")
		}
		cmd.AddCommand(write)
	}
	return cmd
}

func listAppEnv(ctx context.Context, a *app, item api.App, scope string) error {
	type key struct {
		Name string `json:"name"`
	}
	var keys []key
	if err := a.client.CloudJSON(ctx, http.MethodGet, item.Path()+"/env?scope="+scope, nil, &keys); err != nil {
		return err
	}
	for _, k := range keys {
		if !appEnvKey.MatchString(k.Name) {
			return errors.New("unexpected app variable name")
		}
	}
	slices.SortFunc(keys, func(x, y key) int { return strings.Compare(x.Name, y.Name) })
	if a.p.JSONMode() {
		return a.p.JSON(keys)
	}
	if len(keys) == 0 {
		a.p.Line("No " + scope + " variables.")
	}
	for _, k := range keys {
		a.p.Line(k.Name)
	}
	return nil
}

func changeAppEnv(ctx context.Context, a *app, item api.App, op appAction, yes bool, file string, stdin bool) error {
	if op.Scope == "build" {
		if err := checkAppBuild(ctx, a, item.SpaceID, item.ID, item.Name); err != nil {
			return err
		}
	} else if strings.HasSuffix(item.Name, "-build") {
		if op.Action == "set" {
			return usageErrorf("cannot safely set runtime variables on a name ending in -build, choose an app with a different name")
		}
		op.Warning = "Removing a variable from this legacy app may affect another app in this Space."
	}
	description := fmt.Sprintf("%s %s variable %s for %s (ID %d, Space %d)", op.Action, op.Scope, op.Variable, item.Name, item.ID, item.SpaceID)
	if op.Action == "set" {
		description += " (overwrites any current value)"
	}
	if op.DryRun {
		return op.result(a, description)
	}
	if err := op.confirm(a, yes, description); err != nil {
		return err
	}
	path, method := item.Path()+"/env", http.MethodDelete
	var body any
	if op.Action == "set" {
		value, err := readSecretInput(secretInputFlags{"--value-file", "--value-stdin", "printf '%s' production | nan apps env set web MODE --value-stdin --yes"}, file, stdin)
		if err != nil {
			return err
		}
		if strings.ContainsRune(value, '\x00') {
			return usageErrorf("an environment value cannot contain NUL")
		}
		method = http.MethodPut
		body = map[string]string{"name": op.Variable, "value": value}
	} else {
		path += "/" + op.Variable
	}
	if err := a.client.CloudJSON(ctx, method, path+"?scope="+op.Scope, body, nil); err != nil {
		return err
	}
	if err := op.result(a, description); err != nil {
		return err
	}
	if !a.p.JSONMode() {
		next := "nan apps restart"
		if op.Scope == "build" {
			next = "nan deploy"
		}
		a.p.Line(fmt.Sprintf("To apply the change, run %s %d", next, item.ID))
	}
	return nil
}
