package telemetry

import (
	"regexp"
	"strings"
)

// maxOSVersion is the platform's limit on os_version.
const maxOSVersion = 64

var plistVersion = regexp.MustCompile(`<key>ProductVersion</key>\s*<string>([^<]*)</string>`)

// macOSVersion reads ProductVersion out of SystemVersion.plist.
func macOSVersion(plist string) string {
	m := plistVersion.FindStringSubmatch(plist)
	if m == nil {
		return ""
	}
	return sanitizeOSVersion(m[1])
}

// linuxVersion is "ID VERSION_ID" from /etc/os-release, e.g. "ubuntu 24.04".
func linuxVersion(osRelease string) string {
	var id, version string
	for _, line := range strings.Split(osRelease, "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		value = strings.Trim(value, `"'`)
		switch key {
		case "ID":
			id = value
		case "VERSION_ID":
			version = value
		}
	}
	return sanitizeOSVersion(id + " " + version)
}

// sanitizeOSVersion keeps letters, digits, '.', '_', '-' and spaces, and at
// most maxOSVersion of them: whatever the file says, nothing else is sent.
func sanitizeOSVersion(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r < 0x80 && (r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' ||
			r == '.' || r == '_' || r == '-' || r == ' ') {
			b.WriteRune(r)
		}
	}
	out := strings.TrimSpace(b.String())
	if len(out) > maxOSVersion {
		out = strings.TrimSpace(out[:maxOSVersion])
	}
	return out
}
