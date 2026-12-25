package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
)

// checkpoint marca el estado justo antes de un mensaje del usuario.
type checkpoint struct {
	Messages int          `json:"messages"` // tamaño del historial antes del mensaje
	Prompt   string       `json:"prompt"`
	Files    []fileBackup `json:"files,omitempty"`
}

// fileBackup describe un archivo que el agente editó durante ese turno. El
// contenido anterior se guarda aparte, con su hash como nombre.
type fileBackup struct {
	Path    string      `json:"path"`
	Before  string      `json:"before,omitempty"`
	After   string      `json:"after"`
	Mode    fs.FileMode `json:"mode"`
	Created bool        `json:"created,omitempty"`
}

func contentHash(text string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(text))) }

func (s sessionStore) backupDir(id string) string { return filepath.Join(s.dir, id+".files") }

// recordEdits guarda los originales antes de que el agente los modifique.
func (s sessionStore) recordEdits(session *savedSession, planned []plannedEdit) error {
	if len(session.Checkpoints) == 0 {
		return nil
	}
	if !validSessionID(session.ID) {
		return errors.New("the conversation is not saved; cannot create a restore point")
	}
	current := &session.Checkpoints[len(session.Checkpoints)-1]
	for _, change := range planned {
		after := contentHash(change.after)
		if i := slices.IndexFunc(current.Files, func(f fileBackup) bool { return f.Path == change.path }); i >= 0 {
			current.Files[i].After = after
			continue
		}
		backup := fileBackup{Path: change.path, After: after, Mode: change.mode, Created: change.creating}
		if !change.creating {
			backup.Before = contentHash(change.before)
			dir := s.backupDir(session.ID)
			if err := writePrivateFile(dir, filepath.Join(dir, backup.Before), []byte(change.before)); err != nil {
				return fmt.Errorf("could not save the restore point: %w", err)
			}
		}
		current.Files = append(current.Files, backup)
	}
	return nil
}

type rewindResult struct{ restored, skipped []string }

// restoreFiles deja los archivos como estaban antes del punto indicado. No
// toca los que cambiaron después por otra vía: un comando o el propio usuario.
func (s sessionStore) restoreFiles(session *savedSession, index int) (rewindResult, error) {
	type target struct{ first, last fileBackup }
	targets := map[string]*target{}
	var order []string
	for _, point := range session.Checkpoints[index:] {
		for _, file := range point.Files {
			if known := targets[file.Path]; known != nil {
				known.last = file
				continue
			}
			targets[file.Path] = &target{file, file}
			order = append(order, file.Path)
		}
	}
	var result rewindResult
	var failures error
	for _, path := range order {
		first, last := targets[path].first, targets[path].last
		text, _, err := readTextFile(path)
		missing := errors.Is(err, fs.ErrNotExist)
		switch {
		case missing && first.Created:
			continue // ya no existe, como antes
		case missing, err != nil, contentHash(text) != last.After && contentHash(text) != first.Before:
			result.skipped = append(result.skipped, path)
			continue
		case !first.Created && contentHash(text) == first.Before:
			continue
		}
		if first.Created {
			err = os.Remove(path)
		} else {
			err = s.restoreFile(session.ID, first)
		}
		if err != nil {
			failures = errors.Join(failures, fmt.Errorf("could not restore %q: %w", path, err))
			continue
		}
		result.restored = append(result.restored, path)
	}
	if failures == nil {
		for i := index; i < len(session.Checkpoints); i++ {
			session.Checkpoints[i].Files = nil
		}
	}
	return result, failures
}

func (s sessionStore) restoreFile(id string, backup fileBackup) error {
	data, err := os.ReadFile(filepath.Join(s.backupDir(id), backup.Before))
	if err != nil {
		return err
	}
	if contentHash(string(data)) != backup.Before {
		return errors.New("the saved copy is damaged")
	}
	staged, err := stageFile(backup.Path, string(data), backup.Mode)
	if err != nil {
		return err
	}
	defer os.Remove(staged)
	return os.Rename(staged, backup.Path)
}

// rewindConversation descarta el mensaje indicado y todo lo posterior.
func (session *savedSession) rewindConversation(index int) string {
	point := session.Checkpoints[index]
	session.Messages = session.Messages[:min(point.Messages, len(session.Messages))]
	session.Checkpoints = session.Checkpoints[:index]
	session.Pending = false
	if session.Memory.Through > len(session.Messages) {
		// El resumen incluía mensajes descartados.
		session.Memory = agentMemory{}
	}
	return point.Prompt
}

// attach conecta el agente con una conversación guardada y abre un punto de
// retorno para el mensaje que está a punto de enviarse.
func (a *agent) attach(store sessionStore, session *savedSession, prompt string) {
	session.Agent = true
	if session.Title == "" {
		session.Title = shortSessionTitle(prompt)
	}
	session.Checkpoints = append(session.Checkpoints, checkpoint{Messages: len(session.Messages), Prompt: prompt})
	a.memory, a.totals = &session.Memory, &session.Usage
	// Varios subagentes pueden editar mientras se guarda la conversación.
	a.beforeEdit = func(planned []plannedEdit) error {
		a.shared.Lock()
		defer a.shared.Unlock()
		return store.recordEdits(session, planned)
	}
	a.afterHook = func(path, content string) {
		a.shared.Lock()
		defer a.shared.Unlock()
		files := session.Checkpoints[len(session.Checkpoints)-1].Files
		for i := range files {
			if files[i].Path == path {
				files[i].After = contentHash(content)
			}
		}
	}
	a.checkpoint = func(history []message) error {
		a.shared.Lock()
		defer a.shared.Unlock()
		session.Messages, session.Pending = history, true
		return store.save(session)
	}
}
