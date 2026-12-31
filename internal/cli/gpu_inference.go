package cli

import (
	"regexp"
	"strings"
)

type gpuInferenceCapabilities map[string]string

var gpuEngineVersion = regexp.MustCompile(`^[0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6}$`)

// These fields describe the runtime profile declared by the API.
// Filter each field independently so unknown metadata cannot hide the rest.
func gpuInferenceProfile(value any) gpuInferenceCapabilities {
	raw, _ := value.(map[string]any)
	caps := make(gpuInferenceCapabilities)
	for key, item := range raw {
		s, ok := item.(string)
		if !ok {
			continue
		}
		var valid bool
		switch key {
		case "engine_version":
			digest, found := strings.CutPrefix(s, "sha256:")
			valid = gpuEngineVersion.MatchString(s) || found && gpuIsolatedSHA.MatchString(digest)
		case "chat_template_sha256", "loaded_chat_template_sha256":
			valid = gpuIsolatedSHA.MatchString(s)
		case "tokenizer_revision":
			valid = revision40(s)
		case "reasoning_default":
			valid = s == "high" || s == "unknown"
		case "reasoning_control":
			valid = s == "template_verified" || s == "supported_unverified" || s == "unsupported"
		case "json_schema":
			valid = s == "supported_unverified" || s == "unsupported"
		case "runtime_source":
			valid = s == "profile"
		}
		if valid {
			caps[key] = s
		}
	}
	return caps
}

func (c gpuInferenceCapabilities) show(p *Printer) {
	if len(c) == 0 {
		return
	}
	p.Line("  Inference profile (configured by the API)")
	for _, field := range []struct{ key, label string }{
		{"engine_version", "Engine version"},
		{"tokenizer_revision", "Tokenizer revision"},
		{"chat_template_sha256", "Chat template file SHA-256"},
		{"loaded_chat_template_sha256", "Loaded template text SHA-256"},
		{"reasoning_default", "Default reasoning"},
		{"reasoning_control", "Reasoning control"},
		{"json_schema", "JSON schema"},
	} {
		if value := c[field.key]; value != "" {
			p.Line("    " + field.label + "  " + value)
		}
	}
}
