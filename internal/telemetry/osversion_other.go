//go:build !darwin && !linux

package telemetry

// osVersion is empty where there is no file to read it from without running
// a program; the platform accepts an empty os_version.
func osVersion() string { return "" }
