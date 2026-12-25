package main

import (
	"os"
	"path/filepath"
	"strings"
)

type memoryFile struct{ path, text string }

const initPrompt = `Analyze this project and create DEEPSEEK.md in the project root: the instructions a coding agent needs in future sessions.

- Read the README, the manifests, the CI configuration, any AGENTS.md, and enough code to understand the structure.
- Include the commands to build, lint, test and run a single test, checking that they exist in the project.
- Describe the architecture that is only clear after reading several files, and the conventions that are not obvious.
- Leave out generic advice, exhaustive file lists and anything you could not verify. Keep it under 100 lines.
- If DEEPSEEK.md already exists, improve it and keep what is still correct.`

// memoryFiles reúne las instrucciones globales y las del proyecto, de lo más
// general a lo más específico: desde la raíz de Git hasta el directorio actual.
func (a *agent) memoryFiles() []memoryFile {
	var files []memoryFile
	add := func(dir, name string) {
		path := filepath.Join(dir, name)
		resolved, err := filepath.EvalSymlinks(path)
		// Un enlace del repositorio no debe traer archivos de otro sitio.
		if err != nil || !insideDir(dir, resolved) {
			return
		}
		text, _, err := readTextFile(resolved)
		if err == nil && strings.TrimSpace(text) != "" {
			files = append(files, memoryFile{path, excerpt(text, maxToolText)})
		}
	}
	if config, err := os.UserConfigDir(); err == nil {
		if dir, err := filepath.EvalSymlinks(filepath.Join(config, "deepseek-cli")); err == nil {
			add(dir, "DEEPSEEK.md")
		}
	}
	dirs := []string{a.root}
	for dir := a.root; ; {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			dirs = dirs[:1] // sin repositorio: solo el directorio actual
			break
		}
		dir = parent
		dirs = append(dirs, dir)
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		add(dirs[i], "AGENTS.md")
		add(dirs[i], "DEEPSEEK.md")
	}
	return files
}
