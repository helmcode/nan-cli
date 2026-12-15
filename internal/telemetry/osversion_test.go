package telemetry

import (
	"strings"
	"testing"
)

func TestMacOSVersion(t *testing.T) {
	plist := `<dict>
	<key>ProductName</key>
	<string>macOS</string>
	<key>ProductVersion</key>
	<string>15.1.1</string>
</dict>`
	if got := macOSVersion(plist); got != "15.1.1" {
		t.Errorf("macOSVersion = %q", got)
	}
	if got := macOSVersion("<dict></dict>"); got != "" {
		t.Errorf("no ProductVersion read as %q", got)
	}
}

func TestLinuxVersion(t *testing.T) {
	osRelease := "NAME=\"Ubuntu\"\nID=ubuntu\nVERSION_ID=\"24.04\"\nPRETTY_NAME=\"Ubuntu 24.04.1 LTS\"\n"
	if got := linuxVersion(osRelease); got != "ubuntu 24.04" {
		t.Errorf("linuxVersion = %q", got)
	}
	if got := linuxVersion("ID=arch\n"); got != "arch" {
		t.Errorf("rolling release read as %q", got)
	}
}

// Whatever the file says, only a short, plain string is sent.
func TestOSVersionIsSanitized(t *testing.T) {
	if got := sanitizeOSVersion("  15.1\x00<script>/home/x\n"); got != "15.1scripthomex" {
		t.Errorf("sanitizeOSVersion = %q", got)
	}
	if got := sanitizeOSVersion(strings.Repeat("9", 100)); len(got) != maxOSVersion {
		t.Errorf("kept %d characters", len(got))
	}
}
