package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// customPrompt es un comando propio o una skill: texto en Markdown con una
// cabecera opcional. Los del usuario tienen prioridad sobre los del proyecto.
type customPrompt struct {
	name, description, body string
	dir                     string // carpeta de la skill, para sus archivos
	project                 bool
	fields                  map[string]string // cabecera
}

const projectConfigDir = ".deepseek"

var customName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// parsePrompt separa la cabecera "---" del contenido. Solo admite pares
// "clave: valor" de una línea.
func parsePrompt(text string) (fields map[string]string, body string) {
	fields = map[string]string{}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	rest, ok := strings.CutPrefix(text, "---\n")
	if !ok {
		return fields, strings.TrimSpace(text)
	}
	header, body, ok := strings.Cut(rest, "\n---")
	if !ok || body != "" && body[0] != '\n' {
		return fields, strings.TrimSpace(text)
	}
	for _, line := range strings.Split(header, "\n") {
		if name, value, ok := strings.Cut(line, ":"); ok {
			fields[strings.TrimSpace(name)] = strings.Trim(strings.TrimSpace(value), `"'`)
		}
	}
	return fields, strings.TrimSpace(body)
}

// customDirs devuelve las carpetas donde buscar, primero la del usuario.
func (a *agent) customDirs() []string {
	dirs := []string{"", filepath.Join(a.root, projectConfigDir)}
	if config, err := os.UserConfigDir(); err == nil {
		dirs[0] = filepath.Join(config, "deepseek-cli")
	}
	return dirs
}

func (a *agent) loadPrompts(kind string) []customPrompt {
	var found []customPrompt
	for i, base := range a.customDirs() {
		if base == "" {
			continue
		}
		dir := filepath.Join(base, kind)
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			prompt := customPrompt{project: i == 1}
			path := filepath.Join(dir, entry.Name())
			if kind == "skills" {
				prompt.name, prompt.dir = entry.Name(), path
				path = filepath.Join(path, "SKILL.md")
			} else {
				name, ok := strings.CutSuffix(entry.Name(), ".md")
				if !ok {
					continue
				}
				prompt.name = name
			}
			resolved, err := filepath.EvalSymlinks(path)
			// Un enlace del proyecto no debe traer archivos de otro sitio.
			if err != nil || prompt.project && !insideDir(a.root, resolved) {
				continue
			}
			text, _, err := readTextFile(resolved)
			if err != nil || !customName.MatchString(prompt.name) || slices.ContainsFunc(found, func(p customPrompt) bool { return p.name == prompt.name }) {
				continue
			}
			fields, body := parsePrompt(excerpt(text, maxToolText))
			if body == "" {
				continue
			}
			prompt.body, prompt.description, prompt.fields = body, fields["description"], fields
			if prompt.description == "" {
				prompt.description, _, _ = strings.Cut(body, "\n")
			}
			prompt.description = excerpt(prompt.description, 300)
			if found = append(found, prompt); len(found) == 100 {
				return found
			}
		}
	}
	return found
}

func (a *agent) skills() []customPrompt   { return a.loadPrompts("skills") }
func (a *agent) commands() []customPrompt { return a.loadPrompts("commands") }

var commandArgument = regexp.MustCompile(`\$(ARGUMENTS|[1-9])`)

// expand sustituye $ARGUMENTS y $1 a $9. Si el texto no los usa, añade los
// argumentos al final para que no se pierdan.
func (p customPrompt) expand(arguments string) string {
	words := strings.Fields(arguments)
	used := false
	text := commandArgument.ReplaceAllStringFunc(p.body, func(name string) string {
		used = true
		if name == "$ARGUMENTS" {
			return arguments
		}
		if i := int(name[1] - '1'); i < len(words) {
			return words[i]
		}
		return ""
	})
	if !used && arguments != "" {
		text += "\n\nArguments: " + arguments
	}
	return text
}

func (p customPrompt) skillText() string {
	return fmt.Sprintf("Skill %q. Follow it for the current task. Its files are in %s\n\n%s", p.name, p.dir, p.body)
}

func skillList(skills []customPrompt) string {
	if len(skills) == 0 {
		return ""
	}
	var text strings.Builder
	text.WriteString("\nSkills available through the Skill tool. Load one when its description matches the task:\n")
	for _, skill := range skills {
		fmt.Fprintf(&text, "- %s: %s\n", skill.name, strings.ReplaceAll(skill.description, "\n", " "))
	}
	return text.String()
}
