// Package unreal embeds the reviewed Machines launcher in the CLI.
package unreal

import _ "embed"

// Launcher is the exact Python source included in each Unreal archive.
//
//go:embed main.py
var Launcher string
