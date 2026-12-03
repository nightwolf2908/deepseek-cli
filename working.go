package main

import (
	"fmt"
	"io"
	"strings"
	"time"
)

type workingDisplay struct {
	output       io.Writer
	animate      bool
	cancel, done chan struct{}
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
	fmt.Fprint(w.output, "working")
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
				fmt.Fprintf(w.output, "\r\x1b[2Kworking%s", strings.Repeat(".", dots))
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
