package session

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/helmcode/nan-cli/internal/build"
)

// The account pin lives in a file of its own, not in session.json: signing
// out deletes that one, and signing in as somebody else afterwards is what
// the pin is there to catch.

const accountSetting = "account"

// maxAccountID bounds what is accepted as an account ID. Real ones are UUIDs.
const maxAccountID = 128

var errPin = errors.New("the account pin is unreadable")

// ConfigPath is where this profile's settings live, ~/.config/nan/config.json.
func ConfigPath() string { return filepath.Join(filepath.Dir(Path()), "config.json") }

// ValidAccountID reports whether id has the shape of an account ID: letters,
// digits and . _ : -, not starting with a dash. An email never has it.
func ValidAccountID(id string) bool {
	if id == "" || len(id) > maxAccountID || id[0] == '-' {
		return false
	}
	for i := 0; i < len(id); i++ {
		switch c := id[i]; {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9',
			c == '.', c == '_', c == ':', c == '-':
		default:
			return false
		}
	}
	return true
}

// AccountPin is the account ID this profile is pinned to, "" when it is not.
// A settings file or a pin that cannot be read is an error, never "not
// pinned": a damaged pin must not let another account through.
func AccountPin() (string, error) {
	settings, err := loadSettings()
	if err != nil {
		return "", err
	}
	raw, ok := settings[accountSetting]
	if !ok {
		return "", nil
	}
	var id string
	if json.Unmarshal(raw, &id) != nil || !ValidAccountID(id) {
		return "", errPin
	}
	return id, nil
}

// SetAccountPin pins this profile to an account, or unpins it when id is "".
// Settings this version does not know are kept.
func SetAccountPin(id string) error {
	if id != "" && !ValidAccountID(id) {
		return errPin
	}
	settings, err := loadSettings()
	if err != nil {
		return err
	}
	if id == "" {
		if _, ok := settings[accountSetting]; !ok {
			return nil
		}
		delete(settings, accountSetting)
	} else {
		raw, err := json.Marshal(id)
		if err != nil {
			return err
		}
		settings[accountSetting] = raw
	}
	data, err := json.Marshal(settings)
	if err != nil {
		return err
	}
	return writePrivate(ConfigPath(), data)
}

// loadSettings reads the settings file. A missing one is empty settings.
func loadSettings() (map[string]json.RawMessage, error) {
	if _, err := dir(); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(ConfigPath())
	if errors.Is(err, os.ErrNotExist) {
		return map[string]json.RawMessage{}, nil
	}
	if err != nil {
		return nil, err
	}
	var settings map[string]json.RawMessage
	if err := json.Unmarshal(data, &settings); err != nil || settings == nil {
		return nil, errors.New("the settings in " + ConfigPath() + " are damaged: fix or delete that file, and pin the account again with " + build.Name + " config set account")
	}
	return settings, nil
}
