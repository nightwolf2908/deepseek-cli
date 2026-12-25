package main

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

const maxRunningJobs = 10

// job es un comando en segundo plano. Sigue vivo entre turnos y termina, como
// muy tarde, al cerrar el programa.
type job struct {
	id, command string
	started     time.Time
	done        chan struct{}
	pid         int

	mu       sync.Mutex
	all      clippedOutput // para el usuario
	unread   clippedOutput // para el modelo: lo que aún no ha visto
	finished bool
	killed   bool
	err      error
	reported bool // el modelo ya sabe que terminó
}

func (j *job) Write(data []byte) (int, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.unread.Write(data)
	return j.all.Write(data)
}

func (j *job) state() string {
	j.mu.Lock()
	defer j.mu.Unlock()
	switch {
	case !j.finished:
		return "running"
	case j.killed:
		return "stopped"
	case j.err != nil:
		return "failed: " + j.err.Error()
	}
	return "completed"
}

func (j *job) output() string {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.all.String()
}

func (j *job) stop() {
	j.mu.Lock()
	if j.finished {
		j.mu.Unlock()
		return
	}
	j.killed = true
	j.mu.Unlock()
	syscall.Kill(-j.pid, syscall.SIGTERM)
	select {
	case <-j.done:
	case <-time.After(2 * time.Second):
		syscall.Kill(-j.pid, syscall.SIGKILL)
		<-j.done
	}
}

type jobList struct {
	mu     sync.Mutex
	next   int
	items  []*job
	onExit func(*job)
}

func (l *jobList) list() []*job {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]*job(nil), l.items...)
}

func (l *jobList) find(id string) (*job, error) {
	for _, j := range l.list() {
		if j.id == id {
			return j, nil
		}
	}
	return nil, fmt.Errorf("there is no task %q", id)
}

func (l *jobList) running() int {
	count := 0
	for _, j := range l.list() {
		if j.state() == "running" {
			count++
		}
	}
	return count
}

func (l *jobList) start(command string, cmd *exec.Cmd) (*job, error) {
	if l.running() >= maxRunningJobs {
		return nil, fmt.Errorf("there are already %d background tasks; stop one first", maxRunningJobs)
	}
	j := &job{command: command, started: time.Now(), done: make(chan struct{})}
	cmd.Stdout, cmd.Stderr = j, j
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	j.pid = cmd.Process.Pid
	l.mu.Lock()
	l.next++
	j.id = fmt.Sprintf("task_%d", l.next)
	l.items = append(l.items, j)
	notify := l.onExit
	l.mu.Unlock()
	go func() {
		err := cmd.Wait()
		if errors.Is(err, exec.ErrWaitDelay) {
			err = nil
		}
		j.mu.Lock()
		j.finished, j.err = true, err
		j.mu.Unlock()
		close(j.done)
		if notify != nil {
			notify(j)
		}
	}()
	return j, nil
}

// read devuelve al modelo la salida nueva; si se pide, espera a que termine.
func (j *job) read(ctx context.Context, wait time.Duration) string {
	if wait > 0 {
		select {
		case <-j.done:
		case <-ctx.Done():
		case <-time.After(wait):
		}
	}
	state := j.state()
	j.mu.Lock()
	defer j.mu.Unlock()
	text := j.unread.String()
	j.unread = clippedOutput{}
	if j.finished {
		j.reported = true
	}
	return fmt.Sprintf("Status: %s\nNew output:\n%s", state, orDefault(text, "(none)"))
}

// notices avisa al modelo, una sola vez, de las tareas que terminaron.
func (l *jobList) notices() string {
	text := ""
	for _, j := range l.list() {
		state := j.state()
		j.mu.Lock()
		if j.finished && !j.reported {
			j.reported = true
			text += fmt.Sprintf("\n\n[Background task %s ended (%s): %s. Use BashOutput to read its output.]", j.id, state, excerpt(j.command, 200))
		}
		j.mu.Unlock()
	}
	return text
}

func (l *jobList) stopAll() {
	var pending sync.WaitGroup
	for _, j := range l.list() {
		pending.Go(j.stop)
	}
	pending.Wait()
}
