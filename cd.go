package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

// findDirectory interpreta lo escrito tras /cd, relativo a root.
func findDirectory(root, path string) (string, error) {
	path = strings.TrimSpace(path)
	if len(path) > 1 && (path[0] == '"' || path[0] == '\'') && path[len(path)-1] == path[0] {
		path = path[1 : len(path)-1]
	}
	if path == "~" {
		path = "~/"
	}
	dir, err := resolvePath(root, path)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("%s does not exist", dir)
	}
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%s is not a directory", dir)
	}
	if _, err := os.ReadDir(dir); err != nil {
		return "", err
	}
	return dir, nil
}

// at devuelve el almacén de conversaciones de otro directorio.
func (s sessionStore) at(dir string) sessionStore {
	return sessionStore{dir: filepath.Join(filepath.Dir(s.dir), workspaceBucket(dir)), workspace: dir}
}

// moveSession lleva una conversación guardada, con sus copias para /rewind, al
// almacén de otro directorio. Si algo falla, la deja donde estaba.
func (s sessionStore) moveSession(session *savedSession, to sessionStore) error {
	if session.ID == "" {
		return nil
	}
	if !validSessionID(session.ID) {
		return errors.New("invalid session ID")
	}
	from, target := filepath.Join(s.dir, session.ID+".json"), filepath.Join(to.dir, session.ID+".json")
	err := s.withWriteLock(func() error {
		if err := os.MkdirAll(to.dir, 0700); err != nil {
			return err
		}
		if err := os.Rename(from, target); err != nil {
			return err
		}
		err := os.Rename(s.backupDir(session.ID), to.backupDir(session.ID))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return errors.Join(err, os.Rename(target, from))
		}
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		return errors.New("this conversation was deleted; use /new to start another")
	}
	return err
}

// changeDirectory sigue la misma conversación en otro directorio.
func (u *ui) changeDirectory(path string) tea.Cmd {
	old := u.agent.root
	if path == "" {
		u.notice("Working in " + old + "\nTo move to another directory: /cd <path>")
		return nil
	}
	dir, err := findDirectory(old, path)
	if err != nil {
		u.failure(err)
		return nil
	}
	if dir == old {
		u.notice("Already working in " + dir)
		return nil
	}
	store := u.store.at(dir)
	if err := u.store.moveSession(&u.session, store); err != nil {
		u.failure(fmt.Errorf("could not move the conversation: %w", err))
		return nil
	}
	mode := u.agent.perms.currentMode()
	// Los mensajes en cola pueden contener textos pegados.
	todos, tokens, pastes := u.todoList, u.contextTokens, u.pastes
	if err := u.useWorkspace(store, dir); err != nil {
		u.failure(errors.Join(err, store.moveSession(&u.session, u.store)))
		return nil
	}
	u.todoList, u.contextTokens, u.pastes = todos, tokens, pastes
	u.home = store // /new se queda aquí
	u.history = nil
	u.loadHistory()
	u.session.Workspace = dir
	if len(u.session.Messages) > 0 {
		u.session.Messages = append(u.session.Messages, message{Role: "user",
			Content: fmt.Sprintf("I changed the project directory from %s to %s. Relative paths and commands now start there. Read files again before editing them.", old, dir)})
	}
	if u.session.ID != "" {
		if err := u.store.save(&u.session); err != nil {
			u.failure(err)
		}
	}
	text := "Now working in " + dir
	if mode != u.agent.perms.currentMode() {
		text += "\nPermissions are back to normal mode in the new directory."
	}
	u.notice(text)
	return u.loadFiles()
}

// refreshDirs prepara las sugerencias de /cd. Solo se lee el disco cuando
// cambia el texto, no cada vez que se dibuja.
func (u *ui) refreshDirs() {
	u.dirs = nil
	typed, ok := strings.CutPrefix(u.input.Value(), "/cd ")
	if !ok || strings.ContainsAny(typed, "\n\"'") {
		return
	}
	typed = strings.TrimLeft(typed, " ")
	if typed == "~" {
		typed = "~/"
	}
	base, prefix := "", typed
	if i := strings.LastIndexByte(typed, '/'); i >= 0 {
		base, prefix = typed[:i+1], typed[i+1:]
	}
	dir, err := resolvePath(u.agent.root, orDefault(base, "."))
	if err != nil {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(strings.ToLower(name), strings.ToLower(prefix)) || name[0] == '.' && !strings.HasPrefix(prefix, ".") {
			continue
		}
		if !entry.IsDir() {
			if entry.Type()&fs.ModeSymlink == 0 {
				continue
			}
			if info, err := os.Stat(filepath.Join(dir, name)); err != nil || !info.IsDir() {
				continue
			}
		}
		if u.dirs = append(u.dirs, menuItem{value: base + name + "/"}); len(u.dirs) == 50 {
			return
		}
	}
}

// completeDirectory indica si la tecla solo completó la ruta. Con enter, una
// ruta que ya es válida se usa tal cual.
func (u *ui) completeDirectory(key string, selected menuItem) bool {
	typed, ok := strings.CutPrefix(u.input.Value(), "/cd ")
	if !ok {
		return false
	}
	if key == "enter" && u.menuIndex == 0 {
		if strings.TrimSpace(typed) == "" {
			return false
		}
		if _, err := findDirectory(u.agent.root, typed); err == nil {
			return false
		}
	}
	u.setInput("/cd " + selected.value)
	return true
}

// shellQuote protege una ruta para pegarla en la terminal.
func shellQuote(path string) string {
	if strings.Trim(path, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789/._-") == "" {
		return path
	}
	return "'" + strings.ReplaceAll(path, "'", `'\''`) + "'"
}
