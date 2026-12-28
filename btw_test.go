package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func TestSideContextIsACopyWithPendingResults(t *testing.T) {
	history := []message{{Role: "user", Content: "hola"}, {Role: "assistant", ToolCalls: []toolCall{call("Bash", nil)}}, {Role: "tool", Content: "This operation was not started."}}
	side := newSideContext("sistema", history, nil, 1)
	history[0].Content, history[2].Content = "otro", "resultado"
	if m := side.messages; len(m) != 4 || m[0].Content != "sistema" || m[1].Content != "hola" || !strings.Contains(m[3].Content, "not finished") {
		t.Fatalf("%+v", m)
	}
}

func TestBtwAsksWithoutToolsOrHistory(t *testing.T) {
	a, _ := testAgent(t)
	var payload struct {
		Messages []struct{ Role, Content string }
		Tools    []any
		Choice   string `json:"tool_choice"`
		Effort   string `json:"reasoning_effort"`
	}
	replies := server(t, message{Content: "respuesta"})
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&payload)
		replies.Config.Handler.ServeHTTP(w, r)
	}))
	defer proxy.Close()
	u := newUI(a, sessionStore{dir: t.TempDir(), workspace: a.root}, proxy.Client(), testAPI(proxy.URL), "deepseek-flash", defaultSettings(), true)
	u.Update(tea.WindowSizeMsg{Width: 60, Height: 20})
	u.session.Messages = []message{{Role: "user", Content: "antes"}}
	u.askBtw("¿qué es?")
	side := u.side
	used, err := askSide(t.Context(), proxy.Client(), u.api, u.model, a.effort, u.idleSide(), side.question, func(text string) { u.Update(btwTextMsg{side.id, text}) })
	u.Update(btwDoneMsg{side.id, u.model, used, err})
	if err != nil || side.answer != "respuesta" || side.busy {
		t.Fatalf("%+v %v", side, err)
	}
	last := payload.Messages[len(payload.Messages)-1]
	if payload.Choice != "none" || payload.Effort != "low" || len(payload.Tools) != len(builtinTools) || len(payload.Messages) != 3 || !strings.HasSuffix(last.Content, "¿qué es?") {
		t.Errorf("%+v", payload)
	}
	if len(u.session.Messages) != 1 || u.session.Usage.Requests != 1 {
		t.Errorf("mensajes %d, uso %+v", len(u.session.Messages), u.session.Usage)
	}
	// Se cierra con esc y se puede volver a abrir.
	u.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if u.sideOpen || u.askBtw("") != nil || !u.sideOpen {
		t.Error("no se pudo volver a abrir")
	}
}

func TestClosingBtwKeepsWhatArrived(t *testing.T) {
	a, _ := testAgent(t)
	u := newUI(a, sessionStore{dir: t.TempDir(), workspace: a.root}, http.DefaultClient, &connection{provider: providers[0], base: providers[0].base}, "deepseek-flash", defaultSettings(), true)
	u.Update(tea.WindowSizeMsg{Width: 60, Height: 20})
	canceled := false
	u.side, u.sideOpen, u.sideID = &btw{id: 1, busy: true, answer: "a medias", cancel: func() { canceled = true }}, true, 1
	u.Update(tea.KeyMsg{Type: tea.KeyEsc})
	u.Update(btwDoneMsg{id: 1, err: context.Canceled})
	u.askBtw("")
	if view := u.View(); !canceled || !strings.Contains(view, "a medias") || !strings.Contains(view, "Interrupted.") {
		t.Error(view)
	}
	u.side = &btw{id: 2, busy: true, cancel: func() {}}
	u.closeBtw()
	if u.side != nil {
		t.Error("guardó una respuesta vacía")
	}
}

func TestBtwPanelFitsAndScrolls(t *testing.T) {
	a, _ := testAgent(t)
	u := newUI(a, sessionStore{dir: t.TempDir(), workspace: a.root}, http.DefaultClient, &connection{provider: providers[0], base: providers[0].base}, "deepseek-flash", defaultSettings(), true)
	u.side, u.sideOpen = &btw{question: strings.Repeat("larga ", 60), answer: strings.Repeat("- línea\n", 50) + "- final"}, true
	for _, size := range [][2]int{{100, 40}, {40, 14}, {20, 8}} {
		u.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		if lines := strings.Count(u.View(), "\n") + 1; lines != size[1] {
			t.Errorf("%v: %d líneas", size, lines)
		}
	}
	for range 60 {
		u.Update(tea.KeyMsg{Type: tea.KeyDown})
	}
	if !strings.Contains(u.View(), "final") {
		t.Error(u.View())
	}
	u.Update(tea.WindowSizeMsg{Width: 60, Height: 20})
	// Una pregunta de permiso tiene prioridad sobre el panel.
	u.Update(askMsg{action{kind: actionCommand, title: "Bash(x)"}, make(chan decision, 1)})
	if !strings.Contains(u.View(), "Run this command?") {
		t.Error("el panel tapa la pregunta")
	}
}
