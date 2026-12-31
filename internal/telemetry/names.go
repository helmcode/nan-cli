package telemetry

// Commands is every command path the CLI reports, "root" for `nan` alone.
// A name that is not here goes out as "unknown": the list is the guarantee
// that no argument ever reaches the wire as a command name. A cli test walks
// the command tree and fails when a command is added or removed without
// this list.
var Commands = []string{
	"root",
	"apps", "apps ls", "apps show", "apps builds", "apps logs", "apps restart", "apps rm",
	"apps env", "apps env list", "apps env set", "apps env rm", "deploy",
	"approvals", "approvals ls", "approvals show",
	"auth", "auth login", "auth logout", "auth status",
	"automations", "automations create", "automations deliveries",
	"automations disable", "automations edit", "automations enable",
	"automations ls", "automations rm", "automations run", "automations show",
	"automations triggers", "automations triggers add", "automations triggers edit",
	"automations triggers ls", "automations triggers rm", "automations triggers rotate",
	"config", "config get", "config get account", "config inspect", "config inspect account",
	"config set", "config set account", "config unset", "config unset account",
	"gpu", "gpu status", "gpu incidents", "gpu budget", "gpu budget show", "gpu budget set", "gpu engines", "gpu compare", "gpu comparison-cost", "gpu check", "gpu quote", "gpu launch", "gpu stop",
	"gpu storage", "gpu storage status", "gpu storage ls", "gpu storage rm", "gpu storage clean",
	"gpu keys", "gpu keys ls", "gpu keys create", "gpu keys revoke",
	"gpu jobs", "gpu jobs capabilities", "gpu jobs check-image", "gpu jobs pull-image", "gpu jobs prepare-chat", "gpu jobs prepare-python", "gpu jobs prepare-hf", "gpu jobs plan", "gpu jobs plan show", "gpu jobs plan enable", "gpu jobs plan cancel", "gpu jobs tensor", "gpu jobs check-tensor", "gpu jobs upload", "gpu jobs import-hf", "gpu jobs check", "gpu jobs quote", "gpu jobs launch",
	"gpu jobs ls", "gpu jobs show", "gpu jobs stop", "gpu jobs download", "gpu jobs publish",
	"gpu jobs isolated", "gpu jobs isolated quote", "gpu jobs isolated start",
	"gpu jobs isolated list", "gpu jobs isolated get", "gpu jobs isolated stop",
	"gpu jobs isolated output", "gpu jobs isolated logs", "gpu jobs isolated request",
	"gpu machines", "gpu machines capabilities", "gpu machines pack", "gpu machines upload",
	"gpu machines quote", "gpu machines start", "gpu machines list", "gpu machines get",
	"gpu machines wait", "gpu machines stop", "gpu machines output", "gpu machines checkpoint", "gpu machines logs",
	"gpu machines datasets", "gpu machines datasets pack", "gpu machines datasets upload",
	"gpu machines datasets ls", "gpu machines datasets get", "gpu machines datasets rm",
	"gpu machines sessions", "gpu machines sessions quote", "gpu machines sessions start", "gpu machines sessions list",
	"gpu machines sessions snapshots", "gpu machines sessions delete-snapshot",
	"gpu machines farm", "gpu machines farm plan", "gpu machines farm start", "gpu machines farm status", "gpu machines farm wait", "gpu machines farm resume", "gpu machines farm assemble",
	"gpu machines sessions get", "gpu machines sessions wait", "gpu machines sessions exec", "gpu machines sessions result",
	"gpu machines sessions cancel", "gpu machines sessions pause", "gpu machines sessions stop", "gpu machines sessions download",
	"gpu machines volume", "gpu machines volume list", "gpu machines volume get", "gpu machines volume push", "gpu machines volume stage", "gpu machines volume pull", "gpu machines volume delete",
	"gpu machines unreal", "gpu machines unreal editor", "gpu machines unreal editor-cache", "gpu machines unreal editor-pack", "gpu machines unreal pack", "gpu machines unreal verify",
	"marketplace", "marketplace ls", "marketplace installed", "marketplace install",
	"me",
	"metrics", "metrics usage",
	"notifications", "notifications add", "notifications deliveries",
	"notifications edit", "notifications ls", "notifications rm",
	"notifications rotate", "notifications show", "notifications subscriptions",
	"notifications test",
	"run",
	"runs", "runs cancel", "runs logs", "runs ls", "runs proposal",
	"runs reject", "runs show",
	"secrets", "secrets edit", "secrets ls", "secrets rm", "secrets set", "secrets show",
	"spaces", "spaces ls", "spaces catalog", "spaces create", "spaces show",
	"spaces usage", "spaces resize", "spaces rm",
	"setup", "setup remove", "setup status",
	"update",
	"workspaces", "workspaces ls", "workspaces show", "workspaces logs", "workspaces ssh", "workspaces exec", "workspaces restart", "workspaces create", "workspaces rm",
}

// ErrorKinds is every kind error_shown may carry. Anything else is "other".
var ErrorKinds = []string{
	"not_logged_in", "session_expired", "unreachable", "timeout", "cancelled",
	"usage", "auth", "config", "unavailable", "api", "other",
}

// Command returns name when it is in Commands and "unknown" otherwise.
func Command(name string) string {
	return oneOf(name, Commands, "unknown")
}

// ErrorKind returns kind when it is in ErrorKinds and "other" otherwise.
func ErrorKind(kind string) string {
	return oneOf(kind, ErrorKinds, "other")
}

func oneOf(s string, list []string, fallback string) string {
	for _, v := range list {
		if v == s {
			return s
		}
	}
	return fallback
}
