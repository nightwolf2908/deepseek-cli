package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	hookBeforeTool = "PreToolUse"
	hookAfterTool  = "PostToolUse"
	hookStop       = "Stop"
)

// hook es un comando del usuario que se ejecuta en un momento fijo. Solo se
// leen de su configuración: un proyecto ajeno no puede añadirlos.
type hook struct {
	Matcher string `json:"matcher"` // expresión regular sobre el nombre de la herramienta
	Files   string `json:"files"`   // patrón del nombre de archivo, como *.go
	Command string `json:"command"`
	Timeout int    `json:"timeout"` // segundos; 60 si no se indica

	tool *regexp.Regexp
}

type hookSet map[string][]hook

func loadHooks() (hookSet, error) {
	path, err := settingsPath()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	var saved struct {
		Hooks hookSet `json:"hooks"`
	}
	if err == nil {
		err = json.Unmarshal(data, &saved)
	}
	if err == nil {
		err = saved.Hooks.validate()
	}
	if err != nil {
		return nil, fmt.Errorf("check %s: %w", path, err)
	}
	return saved.Hooks, nil
}

func (s hookSet) validate() error {
	for event, hooks := range s {
		if event != hookBeforeTool && event != hookAfterTool && event != hookStop {
			return fmt.Errorf("unknown hook event %q; use %s, %s or %s", event, hookBeforeTool, hookAfterTool, hookStop)
		}
		for i := range hooks {
			h := &hooks[i]
			if strings.TrimSpace(h.Command) == "" {
				return fmt.Errorf("a %s hook has no command", event)
			}
			if h.Timeout < 0 || h.Timeout > 600 {
				return fmt.Errorf("a %s hook has an invalid timeout; use up to 600 seconds", event)
			}
			if _, err := filepath.Match(h.Files, ""); err != nil {
				return fmt.Errorf("invalid hook file pattern %q", h.Files)
			}
			matcher := h.Matcher
			if matcher == "" || matcher == "*" {
				matcher = ".*"
			}
			tool, err := regexp.Compile("^(?:" + matcher + ")$")
			if err != nil {
				return fmt.Errorf("invalid hook matcher %q: %w", h.Matcher, err)
			}
			h.tool = tool
		}
	}
	return nil
}

func (s hookSet) report() string {
	var text strings.Builder
	for _, event := range []string{hookBeforeTool, hookAfterTool, hookStop} {
		for _, h := range s[event] {
			fmt.Fprintf(&text, "\n%s", event)
			if h.Matcher != "" {
				fmt.Fprintf(&text, " · %s", h.Matcher)
			}
			if h.Files != "" {
				fmt.Fprintf(&text, " · %s", h.Files)
			}
			fmt.Fprintf(&text, "\n  %s\n", h.Command)
		}
	}
	if text.Len() == 0 {
		return "There are no hooks. Add them to settings.json; the README has examples."
	}
	return "Active hooks\n" + text.String()
}

// runHooks ejecuta los hooks de un evento. Con código 2, el hook bloquea la
// acción (antes) o deja un comentario para el modelo (después); block contiene
// su explicación. Los demás fallos solo se muestran al usuario.
func (a *agent) runHooks(ctx context.Context, event string, call toolCall, act action, result string) (block string) {
	for _, h := range a.hooks[event] {
		if event != hookStop && !h.tool.MatchString(call.Function.Name) {
			continue
		}
		// Las herramientas de edición lo ejecutan una vez por archivo.
		files := []string{""}
		if len(act.files) > 0 {
			files = act.files
		}
		for _, file := range files {
			if h.Files != "" {
				if matched, _ := filepath.Match(h.Files, filepath.Base(file)); file == "" || !matched {
					continue
				}
			}
			a.front.status("Running hook")
			message, code, err := a.runHook(ctx, h, event, call, file, result)
			a.front.status("")
			switch {
			case ctx.Err() != nil:
				return block
			case code == 2 && event != hookStop:
				block = strings.TrimSpace(block + "\n" + orDefault(message, "Blocked by a hook."))
				if event == hookBeforeTool {
					return block
				}
			case err != nil:
				a.front.notice(fmt.Sprintf("Hook failed (%v): %s\n%s", err, h.Command, clipLines(message, 4)))
			}
		}
	}
	return block
}

func (a *agent) runHook(ctx context.Context, h hook, event string, call toolCall, file, result string) (message string, code int, err error) {
	timeout := time.Minute
	if h.Timeout > 0 {
		timeout = time.Duration(h.Timeout) * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	// Es un comando del propio usuario: no se aísla aunque el agente lo esté.
	unrestricted := *a
	unrestricted.sandbox = false
	cmd, err := unrestricted.shellCommand(ctx, h.Command, false)
	if err != nil {
		return "", 0, err
	}
	input := map[string]any{"event": event, "cwd": a.root}
	cmd.Env = append(cmd.Env, "DEEPSEEK_EVENT="+event)
	if event != hookStop {
		input["tool_name"], input["tool_input"] = call.Function.Name, json.RawMessage(call.Function.Arguments)
		cmd.Env = append(cmd.Env, "DEEPSEEK_TOOL="+call.Function.Name)
		if file != "" {
			input["file"] = file
			cmd.Env = append(cmd.Env, "DEEPSEEK_FILE="+file)
		}
		if call.Function.Name == "Bash" {
			var args struct{ Command string }
			_ = json.Unmarshal([]byte(call.Function.Arguments), &args)
			cmd.Env = append(cmd.Env, "DEEPSEEK_COMMAND="+args.Command)
		}
		if event == hookAfterTool {
			input["tool_response"] = result
		}
	}
	data, err := json.Marshal(input)
	if err != nil {
		return "", 0, err
	}
	var output clippedOutput
	output.limit = 16 << 10
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(data), &output, &output
	err = cmd.Run()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return output.String(), 0, fmt.Errorf("timed out after %s", timeout)
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return output.String(), exit.ExitCode(), err
	}
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil
	}
	return output.String(), 0, err
}

// refreshEdited vuelve a leer los archivos editados después de los hooks, que
// pueden haberlos formateado, y lo cuenta para que /rewind los reconozca.
func (a *agent) refreshEdited(files []string) string {
	note := ""
	for _, file := range files {
		before, known := a.seen[file]
		content, _, err := readTextFile(file)
		if err != nil || !known || before == content {
			continue
		}
		a.seen[file] = content
		a.afterHook(file, content)
		note += "\n[A hook changed " + file + " after this edit. Read it again before editing it.]"
	}
	return note
}
