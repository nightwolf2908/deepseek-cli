package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

type permissionMode int

const (
	modeNormal permissionMode = iota
	modeAcceptEdits
	modePlan
	modeAuto
	modeCount
)

var modeNames = [...]string{"normal", "accept-edits", "plan", "auto"}

func (m permissionMode) String() string { return modeNames[m] }

func parseMode(name string) (permissionMode, error) {
	if name == "aceptar-ediciones" { // nombre anterior a la versión 0.5
		name = modeNames[modeAcceptEdits]
	}
	if i := slices.Index(modeNames[:], name); i >= 0 {
		return permissionMode(i), nil
	}
	return 0, fmt.Errorf("unknown mode %q; use %s", name, strings.Join(modeNames[:], ", "))
}

type actionKind int

const (
	actionInternal actionKind = iota // no toca el sistema
	actionRead
	actionEdit
	actionCommand
	actionWeb
	actionPlan
	actionAgent // sus propias acciones piden permiso por separado
	actionMCP
)

// action describe lo que una herramienta va a hacer, antes de hacerlo.
type action struct {
	kind     actionKind
	title    string // por ejemplo: Bash(go test ./...)
	detail   string // diff o plan, ya con formato para la terminal
	guarded  bool   // ruta fuera del proyecto o sensible: siempre se pregunta
	readOnly bool   // comando que solo consulta el proyecto
	rule     string // regla que se guarda con "no volver a preguntar"
	ruleText string
	files    []string // archivos que edita, con ruta absoluta
	id       string   // llamada que inició un subagente
}

type decision int

const (
	decisionNo decision = iota
	decisionYes
	decisionAlways
)

type verdict int

const (
	verdictAsk verdict = iota
	verdictAllow
	verdictDeny
)

// permissions se consulta desde el agente y se modifica desde la interfaz.
type permissions struct {
	mu        sync.Mutex
	mode      permissionMode
	workspace string
	file      string // vacío: las reglas duran solo esta sesión
	rules     []string
}

func openPermissions(workspace string) *permissions {
	p := &permissions{workspace: workspace}
	if config, err := os.UserConfigDir(); err == nil {
		p.file = filepath.Join(config, "deepseek-cli", "permissions.json")
		if saved, err := p.load(); err == nil {
			p.rules = saved[workspace]
		}
	}
	return p
}

func (p *permissions) load() (map[string][]string, error) {
	saved := map[string][]string{}
	data, err := os.ReadFile(p.file)
	if errors.Is(err, os.ErrNotExist) {
		return saved, nil
	}
	if err != nil {
		return nil, err
	}
	return saved, json.Unmarshal(data, &saved)
}

func (p *permissions) currentMode() permissionMode {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.mode
}

func (p *permissions) setMode(mode permissionMode) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.mode = mode
}

func (p *permissions) remember(rule string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if rule == "" || slices.Contains(p.rules, rule) {
		return nil
	}
	p.rules = append(p.rules, rule)
	if p.file == "" {
		return nil
	}
	saved, err := p.load()
	if err != nil {
		return fmt.Errorf("could not save the permission: %w", err)
	}
	if !slices.Contains(saved[p.workspace], rule) {
		saved[p.workspace] = append(saved[p.workspace], rule)
	}
	data, err := json.MarshalIndent(saved, "", "  ")
	if err != nil {
		return err
	}
	return writePrivateFile(filepath.Dir(p.file), p.file, append(data, '\n'))
}

func (p *permissions) list() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.rules)
}

func (p *permissions) forget(rule string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	is := func(saved string) bool { return saved == rule }
	if p.file != "" {
		saved, err := p.load()
		if err != nil {
			return err
		}
		saved[p.workspace] = slices.DeleteFunc(saved[p.workspace], is)
		if len(saved[p.workspace]) == 0 {
			delete(saved, p.workspace)
		}
		data, err := json.MarshalIndent(saved, "", "  ")
		if err != nil {
			return err
		}
		if err := writePrivateFile(filepath.Dir(p.file), p.file, append(data, '\n')); err != nil {
			return err
		}
	}
	p.rules = slices.DeleteFunc(p.rules, is)
	return nil
}

func (p *permissions) check(a action) verdict {
	p.mu.Lock()
	defer p.mu.Unlock()
	remembered := a.rule != "" && slices.Contains(p.rules, a.rule)
	switch a.kind {
	case actionInternal, actionAgent:
		return verdictAllow
	case actionPlan:
		return verdictAsk
	case actionRead:
		if !a.guarded || remembered {
			return verdictAllow
		}
	case actionEdit:
		if p.mode == modePlan {
			return verdictDeny
		}
		if !a.guarded && (p.mode == modeAcceptEdits || p.mode == modeAuto) {
			return verdictAllow
		}
	case actionCommand:
		if a.readOnly {
			return verdictAllow
		}
		if p.mode == modePlan {
			return verdictDeny
		}
		if p.mode == modeAuto || remembered {
			return verdictAllow
		}
	case actionMCP:
		// Que solo consulta lo dice el servidor: no basta para no preguntar.
		if p.mode == modePlan && !a.readOnly {
			return verdictDeny
		}
		if p.mode == modeAuto || remembered {
			return verdictAllow
		}
	case actionWeb:
		if p.mode == modeAuto || remembered {
			return verdictAllow
		}
	}
	return verdictAsk
}

// sensitivePath reconoce credenciales y metadatos que conviene confirmar.
func sensitivePath(path string) bool {
	for _, part := range strings.Split(filepath.ToSlash(path), "/") {
		switch part {
		case ".git", ".aws", ".ssh", ".gnupg", ".config", ".env", ".netrc", "api-key":
			return true
		}
		if strings.HasPrefix(part, ".env.") {
			return true
		}
	}
	return false
}

func insideDir(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../")
}

// simpleCommand separa un comando sin operadores, expansiones ni redirecciones.
// Cualquier otra cosa devuelve ok=false y solo admite permisos exactos.
func simpleCommand(command string) (words []string, glob, ok bool) {
	var word strings.Builder
	inWord := false
	quote := rune(0)
	for _, r := range command {
		switch {
		case quote == '\'':
			if r == '\'' {
				quote = 0
			} else {
				word.WriteRune(r)
			}
		case quote == '"':
			switch r {
			case '"':
				quote = 0
			case '$', '`', '\\', '!':
				return nil, false, false
			default:
				word.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote, inWord = r, true
		case r == ' ' || r == '\t':
			if inWord {
				words = append(words, word.String())
				word.Reset()
				inWord = false
			}
		case strings.ContainsRune("|&;<>()$`\\\n\r#!", r):
			return nil, false, false
		default:
			glob = glob || strings.ContainsRune("*?[]{}~", r)
			inWord = true
			word.WriteRune(r)
		}
	}
	if quote != 0 {
		return nil, false, false
	}
	if inWord {
		words = append(words, word.String())
	}
	return words, glob, len(words) > 0
}

// readOnlyCommand acepta solo consultas sencillas dentro del proyecto.
func readOnlyCommand(root, command string) bool {
	words, glob, ok := simpleCommand(command)
	if !ok || glob {
		return false
	}
	args := words[1:]
	switch words[0] {
	case "pwd", "ls", "cat", "head", "tail", "wc":
	case "git":
		if len(args) == 0 || !slices.Contains([]string{"status", "diff", "log", "show"}, args[0]) {
			return false
		}
		args = args[1:]
	default:
		return false
	}
	for _, arg := range args {
		if strings.HasPrefix(arg, "-") {
			// Las opciones largas de Git se pueden abreviar (--out → --output).
			if strings.HasPrefix(arg, "--ou") || strings.HasPrefix(arg, "--ext") || strings.HasPrefix(arg, "--textconv") || strings.HasPrefix(arg, "--no-i") {
				return false
			}
			_, value, found := strings.Cut(arg, "=")
			if !found {
				continue
			}
			arg = value
		}
		if strings.HasPrefix(arg, "~") || strings.Contains(arg, ".env") || strings.Contains(arg, "api-key") {
			return false
		}
		path, err := resolvePath(root, arg)
		if err != nil || !insideDir(root, path) {
			return false
		}
		if rel, err := filepath.Rel(root, path); err != nil || sensitivePath(rel) {
			return false
		}
	}
	return true
}

// commandRule elige el alcance de "no volver a preguntar": un subcomando para
// herramientas conocidas y el comando exacto en los demás casos.
func commandRule(command string) (rule, text string) {
	words, _, ok := simpleCommand(command)
	if ok && len(words) > 1 && !strings.HasPrefix(words[1], "-") {
		size := 0
		switch words[0] {
		case "git", "go", "cargo", "docker", "gh", "pip", "uv", "bun", "deno":
			size = 2
		case "npm", "pnpm", "yarn":
			size = 2
			if words[1] == "run" && len(words) > 2 {
				size = 3
			}
		}
		if size > 0 {
			prefix := strings.Join(words[:size], " ")
			return "Bash(" + prefix + " *)", prefix + " …"
		}
	}
	return "Bash(=" + command + ")", "this exact command"
}
