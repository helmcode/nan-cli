package telemetry

import "os"

func osVersion() string {
	data, err := os.ReadFile("/etc/os-release")
	if err != nil {
		return ""
	}
	return linuxVersion(string(data))
}
