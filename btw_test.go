package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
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
	side := u.sides[0]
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

func sideUI(t *testing.T, width, height int) *ui {
	t.Helper()
	a, _ := testAgent(t)
	u := newUI(a, sessionStore{dir: t.TempDir(), workspace: a.root}, http.DefaultClient, &connection{provider: providers[0], base: providers[0].base}, "deepseek-flash", defaultSettings(), true)
	u.Update(tea.WindowSizeMsg{Width: width, Height: height})
	return u
}

func press(u *ui, keys ...tea.KeyType) {
	for _, key := range keys {
		u.Update(tea.KeyMsg{Type: key})
	}
}

func TestBtwRemembersEarlierQuestions(t *testing.T) {
	sides := []*btw{
		{question: "vieja", answer: strings.Repeat("x", maxSideText)},
		{question: "uno", answer: "1"}, {question: "falló", answer: "a", err: context.Canceled},
		{question: "en curso", answer: "b", busy: true}, {question: "dos", answer: "2"},
	}
	base := &sideContext{messages: []message{{Role: "system"}, {Role: "user", Content: "principal"}}}
	got := base.withEarlier(sides).messages
	if len(got) != 6 || len(base.messages) != 2 || got[2].Role != "user" || !strings.HasSuffix(got[2].Content, "uno") || got[3].Role != "assistant" || got[3].Content != "1" || got[5].Content != "2" {
		t.Fatalf("%+v", got)
	}
}

func TestBtwDoesNotBlockTheChat(t *testing.T) {
	u := sideUI(t, 100, 30)
	u.sides, u.sideOpen, u.sideAt = []*btw{{id: 1, question: "primera", answer: "respuesta uno"}, {id: 2, question: "segunda", busy: true, cancel: func() {}}}, true, 1
	u.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("hola q")})
	view := u.View()
	first := strings.Split(view, "\n")[0]
	if u.input.Value() != "hola q" || !strings.Contains(view, "primera") || !strings.Contains(first, "/btw") || !strings.HasSuffix(first, "╮\x1b[0m") && !strings.HasSuffix(first, "╮") {
		t.Fatalf("%q\n%s", u.input.Value(), view)
	}
	press(u, tea.KeyShiftLeft)
	if !strings.Contains(u.View(), "respuesta uno") {
		t.Error(u.View())
	}
	// Esc cierra la caja sin cortar la respuesta ni borrar lo escrito.
	press(u, tea.KeyEsc)
	u.Update(btwTextMsg{2, "llegó"})
	u.Update(btwDoneMsg{id: 2})
	if u.sideOpen || u.input.Value() != "hola q" || !strings.Contains(u.View(), "side answer is ready") {
		t.Error(u.View())
	}
	u.askBtw("")
	if view := u.View(); !strings.Contains(view, "llegó") || !strings.Contains(view, "primera") {
		t.Error(view)
	}
	u.slash("/new", "")
	if len(u.sides) != 0 || u.sideOpen {
		t.Error("/new no olvidó las preguntas aparte")
	}
}

func TestStoppingBtwKeepsWhatArrived(t *testing.T) {
	u := sideUI(t, 60, 20)
	canceled := false
	u.sides, u.sideOpen = []*btw{{id: 1, question: "q", busy: true, answer: "a medias", cancel: func() { canceled = true }}}, true
	press(u, tea.KeyCtrlC)
	u.Update(btwDoneMsg{id: 1, err: context.Canceled})
	if view := u.View(); !canceled || !strings.Contains(view, "a medias") || !strings.Contains(view, "Interrupted.") {
		t.Error(view)
	}
	u.sides = []*btw{{id: 2, question: "q", busy: true, cancel: func() {}}}
	press(u, tea.KeyCtrlC)
	if len(u.sides) != 0 || u.sideOpen {
		t.Error("guardó una respuesta vacía")
	}
}

func TestBtwBoxFitsAndScrolls(t *testing.T) {
	u := sideUI(t, 100, 40)
	for range 8 {
		u.sides = append(u.sides, &btw{question: strings.Repeat("larga 日本 ", 60), answer: strings.Repeat("- línea\n", 50) + "- final"})
	}
	u.sideOpen, u.sideAt = true, 7
	for _, size := range [][2]int{{200, 50}, {100, 40}, {71, 18}, {40, 14}, {30, 10}, {20, 9}, {20, 8}} {
		u.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		lines := strings.Split(u.View(), "\n")
		if len(lines) != size[1] {
			t.Errorf("%v: %d líneas", size, len(lines))
		}
		for i, line := range lines[:u.sideHeight] {
			if width := ansi.StringWidth(line); width != size[0] {
				t.Errorf("%v: la línea %d mide %d", size, i, width)
			}
		}
	}
	u.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	u.View()
	u.Update(tea.MouseMsg{X: 90, Y: 5, Button: tea.MouseButtonWheelDown})
	if u.sides[7].top != 3 || !u.screen.follow {
		t.Error("la rueda no movió solo la caja")
	}
	u.Update(tea.MouseMsg{X: 90, Y: 5, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if u.screen.selecting {
		t.Error("el clic seleccionó el texto de detrás")
	}
	for range 60 {
		press(u, tea.KeyShiftDown)
	}
	if !strings.Contains(u.View(), "final") {
		t.Error(u.View())
	}
	// Una pregunta de permiso tiene prioridad sobre la caja.
	u.Update(askMsg{action{kind: actionCommand, title: "Bash(x)"}, make(chan decision, 1)})
	if view := u.View(); !strings.Contains(view, "Run this command?") || strings.Contains(view, "final") {
		t.Error("la caja tapa la conversación al pedir permiso")
	}
}

func TestWorkingLineCountsTokens(t *testing.T) {
	u := sideUI(t, 100, 30)
	u.startWorking()
	if line := u.workingLine(); strings.Contains(line, "tokens") {
		t.Error(line)
	}
	u.Update(reasoningMsg(strings.Repeat("ñ", 100)))
	if line := u.workingLine(); !strings.Contains(line, "↓ 30 tokens") {
		t.Error(line)
	}
	u.Update(usageMsg{Prompt: 9000, Completion: 1000})
	u.Update(textMsg(strings.Repeat("a", 800)))
	if line := u.workingLine(); !strings.Contains(line, "↓ 1.2k tokens") {
		t.Error(line)
	}
	u.startWorking()
	if line := u.workingLine(); strings.Contains(line, "tokens") {
		t.Error("no empezó de cero:", line)
	}
}

func TestBtwAloneOpensTheBox(t *testing.T) {
	u := sideUI(t, 100, 30)
	u.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("/btw")})
	press(u, tea.KeyEnter)
	if view := u.View(); !u.sideOpen || u.input.Value() != "" || !strings.Contains(view, "/btw your question") {
		t.Fatal(view)
	}
	press(u, tea.KeyShiftLeft, tea.KeyShiftRight, tea.KeyShiftDown, tea.KeyCtrlY)
	u.Update(tea.WindowSizeMsg{Width: 20, Height: 8})
	u.View()
	press(u, tea.KeyEsc)
	if u.sideOpen {
		t.Error("esc no la cerró")
	}
	u.sides = []*btw{{question: "anterior", answer: "respuesta"}}
	u.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	u.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("/btw")})
	press(u, tea.KeyEnter)
	if view := u.View(); !strings.Contains(view, "anterior") || strings.Contains(view, "/btw your question") {
		t.Error(view)
	}
}
