package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestRunCommand(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	for _, test := range []struct {
		args, want string // want vacío: es una pregunta para el modelo
	}{
		{"mcp", "Usage:"},
		{"mcp --help", "Usage:"},
		{"mcp -h", "Usage:"},
		{"mcp help", "Usage:"},
		{"mcp add --help", "Usage:"},
		{"mcp remove -h", "Usage:"},
		{"mcp list", "There are no MCP servers"},
		{"mcp foo", "unknown mcp command"},
		{"mcp --foo bar", "unknown mcp command"},
		{"mcp lsit", "deepseek mcp list"},
		{"mcp ls", "deepseek mcp list"},
		{"mcp rm playwright", "deepseek mcp remove"},
		{"mcp ad x -- npx y", "deepseek mcp add"},
		{"mpc list", "deepseek mcp list"},
		{"mpc lsit", "deepseek mcp list"},
		{"MCP list", "deepseek mcp list"},
		{"mpc", "deepseek mcp\n"},
		{"mpc --help", "deepseek mcp --help"},
		{"doctor --help", "Usage: deepseek doctor"},
		{"docter", "deepseek doctor"},
		{"dcotor", "deepseek doctor"},
		{"", ""},
		{"-c", ""},
		{"-version", ""},
		{"mcp is what", ""},
		{"mcp and docker differences", ""},
		{"map list files", ""},
		{"mpc player setup", ""},
		{"doctor who episodes", ""},
		{"explain this project", ""},
	} {
		var out bytes.Buffer
		handled, err := runCommand(strings.Fields(test.args), &out)
		text := out.String()
		if err != nil {
			text += err.Error()
		}
		if handled != (test.want != "") || !strings.Contains(text, test.want) {
			t.Errorf("%q: handled %v, got %q; want %q", test.args, handled, text, test.want)
		}
	}
	// Entre comillas llega como un solo argumento y siempre es una pregunta.
	if handled, _ := runCommand([]string{"mpc list"}, &bytes.Buffer{}); handled {
		t.Error("a quoted question was taken as a command")
	}
}
