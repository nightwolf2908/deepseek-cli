package main

import (
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"time"
)

type workingDisplay struct {
	output       io.Writer
	animate      bool
	cancel, done chan struct{}
	detail       atomic.Pointer[string]
}

func (w *workingDisplay) describe(detail string) {
	if w != nil {
		w.detail.Store(&detail)
	}
}

func (w *workingDisplay) frame(dots int) string {
	label := "working" + strings.Repeat(".", dots)
	if detail := w.detail.Load(); detail != nil && *detail != "" {
		label += " · " + *detail
	}
	return label
}

func (w *workingDisplay) start() {
	if w == nil || w.cancel != nil {
		return
	}
	if !w.animate {
		fmt.Fprintln(w.output, "working...")
		return
	}
	w.cancel, w.done = make(chan struct{}), make(chan struct{})
	cancel, done := w.cancel, w.done
	fmt.Fprint(w.output, w.frame(0))
	go func() {
		defer close(done)
		ticker := time.NewTicker(300 * time.Millisecond)
		defer ticker.Stop()
		dots := 0
		for {
			select {
			case <-cancel:
				fmt.Fprint(w.output, "\r\x1b[2K")
				return
			case <-ticker.C:
				dots = (dots + 1) % 4
				fmt.Fprint(w.output, "\r\x1b[2K", w.frame(dots))
			}
		}
	}()
}

func (w *workingDisplay) stop() {
	if w == nil || w.cancel == nil {
		return
	}
	close(w.cancel)
	<-w.done
	w.cancel, w.done = nil, nil
}
