package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"strings"
)

// plainFrontend atiende una sola consulta: la respuesta va a la salida
// estándar y las herramientas a la salida de errores.
type plainFrontend struct {
	tty   *os.File // nil si no hay terminal donde preguntar
	md    markdownRenderer
	wrote bool
}

func (f *plainFrontend) text(delta string) {
	f.wrote = true
	fmt.Print(delta)
}

func (f *plainFrontend) textEnd() {
	if f.wrote {
		fmt.Println()
	}
	f.wrote = false
}

func (f *plainFrontend) todos([]todoItem)   {}
func (f *plainFrontend) reasoning(string)   {}
func (f *plainFrontend) usage(tokenUsage)   {}
func (f *plainFrontend) notice(text string) { fmt.Fprintln(os.Stderr, terminalText(text)) }

func (f *plainFrontend) status(text string) {
	if text != "" {
		fmt.Fprintln(os.Stderr, text)
	}
}

func (f *plainFrontend) agentProgress(string, string) {}

func (f *plainFrontend) toolStart(a action) {
	fmt.Fprintln(os.Stderr, renderToolStart(a, &f.md, 100))
}

func (f *plainFrontend) toolEnd(a action, result toolResult) {
	if a.kind == actionAgent { // varios pueden terminar en cualquier orden
		fmt.Fprintln(os.Stderr, renderToolStart(a, &f.md, 100)+"\n"+renderToolEnd(result, 100))
		return
	}
	fmt.Fprintln(os.Stderr, renderToolEnd(result, 100))
}

func (f *plainFrontend) ask(ctx context.Context, a action) decision {
	if f.tty == nil {
		fmt.Fprintln(os.Stderr, "A terminal is needed to approve this action.")
		return decisionNo
	}
	fmt.Fprint(f.tty, "Allow? [y/N] ")
	answer := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(f.tty).ReadString('\n')
		answer <- strings.ToLower(strings.TrimSpace(line))
	}()
	select {
	case <-ctx.Done():
	case line := <-answer:
		if line == "y" || line == "yes" {
			return decisionYes
		}
	}
	return decisionNo
}
