package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParsePromptAndExpand(t *testing.T) {
	fields, body := parsePrompt("---\nname: x\ndescription: \"hola: mundo\"\n---\ncuerpo\n---\nfin\n")
	if fields["description"] != "hola: mundo" || body != "cuerpo\n---\nfin" {
		t.Fatalf("%v %q", fields, body)
	}
	if _, body := parsePrompt("---\nsin cierre"); body != "---\nsin cierre" {
		t.Fatalf("%q", body)
	}
	for text, want := range map[string]string{
		"a $1 b $2 c $3.": "a uno b dos c .", "[$ARGUMENTS]": "[uno dos]", "nada": "nada\n\nArguments: uno dos",
	} {
		if got := (customPrompt{body: text}).expand("uno dos"); got != want {
			t.Errorf("%q: %q", text, got)
		}
	}
	// Los argumentos no se vuelven a expandir.
	if got := (customPrompt{body: "$ARGUMENTS"}).expand("$1 x"); got != "$1 x" {
		t.Errorf("%q", got)
	}
}

func TestCustomPromptsPriorityAndLinks(t *testing.T) {
	a, _ := testAgent(t)
	config, _ := os.UserConfigDir()
	write(t, config, "deepseek-cli/commands/uno.md", "personal")
	write(t, a.root, ".deepseek/commands/uno.md", "proyecto")
	write(t, a.root, ".deepseek/commands/dos.md", "segundo")
	write(t, a.root, ".deepseek/commands/No Vale.md", "x")
	write(t, a.root, ".deepseek/skills/s/SKILL.md", "---\ndescription: d\n---\npasos")
	os.Symlink(write(t, t.TempDir(), "x.md", "secreto"), filepath.Join(a.root, ".deepseek/commands/enlace.md"))
	got := a.commands()
	if len(got) != 2 || got[0].body != "personal" || got[1].name != "dos" || !got[1].project {
		t.Fatalf("%+v", got)
	}
	if skills := a.skills(); len(skills) != 1 || skills[0].description != "d" || !strings.Contains(a.instructions(), "- s: d") {
		t.Fatalf("%+v", skills)
	}
}

func TestShippedExamplesAreValid(t *testing.T) {
	root, _ := os.Getwd()
	data, err := os.ReadFile("examples/settings.json")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	config, _ := os.UserConfigDir()
	write(t, config, "deepseek-cli/settings.json", string(data))
	if hooks, err := loadHooks(); err != nil || len(hooks[hookAfterTool]) != 1 {
		t.Fatalf("%+v %v", hooks, err)
	}
	if _, err := loadSettings(); err != nil {
		t.Fatal(err)
	}
	a, err := newAgent(root, false)
	if err != nil {
		t.Fatal(err)
	}
	if c, s := a.commands(), a.skills(); len(c) != 1 || c[0].name != "review" || len(s) != 1 || s[0].name != "release" {
		t.Fatalf("%+v %+v", c, s)
	}
}

func TestHookValidation(t *testing.T) {
	for name, set := range map[string]hookSet{
		"evento": {"Otro": {{Command: "x"}}}, "comando": {hookStop: {{}}}, "matcher": {hookStop: {{Command: "x", Matcher: "("}}},
		"archivos": {hookStop: {{Command: "x", Files: "["}}}, "tiempo": {hookStop: {{Command: "x", Timeout: -1}}},
	} {
		if set.validate() == nil {
			t.Errorf("aceptó %s", name)
		}
	}
}

func TestHooksBlockAndComment(t *testing.T) {
	a, front := testAgent(t)
	front.answer = decisionYes
	a.hooks = hookSet{
		hookBeforeTool: {{Matcher: "Bash", Command: `case "$DEEPSEEK_COMMAND" in *prohibido*) echo motivo; exit 2;; esac`},
			{Matcher: "Bas", Command: "exit 2"}},
		hookAfterTool: {{Matcher: "Bash", Command: "echo comentario; exit 2"}, {Files: "*.go", Command: "exit 2"}},
	}
	if err := a.hooks.validate(); err != nil {
		t.Fatal(err)
	}
	s := server(t, message{ToolCalls: []toolCall{call("Bash", map[string]any{"command": "touch prohibido"}), call("Bash", map[string]any{"command": "touch bien"})}}, message{Content: "ok"})
	history, err := a.testTurn(t, s)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(history[2].Content, "motivo") || len(front.asked) != 1 {
		t.Fatalf("%q, preguntas %d", history[2].Content, len(front.asked))
	}
	if _, err := os.Stat(filepath.Join(a.root, "prohibido")); err == nil {
		t.Fatal("se ejecutó un comando bloqueado")
	}
	if !strings.Contains(history[3].Content, "comentario") {
		t.Fatalf("%q", history[3].Content)
	}
	if _, err := os.Stat(filepath.Join(a.root, "bien")); err != nil {
		t.Fatal(err)
	}
}

func TestHookTimeoutDoesNotHang(t *testing.T) {
	a, _ := testAgent(t)
	started := time.Now()
	_, _, err := a.runHook(t.Context(), hook{Command: "sleep 30", Timeout: 1}, hookStop, toolCall{}, "", "")
	if err == nil || time.Since(started) > 5*time.Second {
		t.Fatalf("%v tras %s", err, time.Since(started))
	}
}
