package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// sideContext es lo que sabe una pregunta aparte: una copia de la conversación
// en su último paso. No comparte nada que el agente siga modificando.
type sideContext struct {
	messages []message // incluye el mensaje de sistema
	tools    []json.RawMessage
}

const sidePrompt = `[Side question from the user. The main task continues separately and will not see this exchange.
Answer it directly in this single reply, using what you already know from the conversation. You cannot use tools or take any action here, so do not promise to. If the conversation does not contain the answer, say so.]

`

// newSideContext copia el historial. Los resultados que aún faltan se marcan
// como pendientes.
func newSideContext(system string, history []message, tools []json.RawMessage, pending int) *sideContext {
	messages := append([]message{{Role: "system", Content: system}}, history...)
	for i := len(messages) - pending; i < len(messages); i++ {
		messages[i].Content = "[This operation has not finished yet.]"
	}
	return &sideContext{messages, tools}
}

func (a *agent) setSide(side *sideContext) {
	a.shared.Lock()
	defer a.shared.Unlock()
	a.side = side
}

func (a *agent) currentSide() *sideContext {
	a.shared.Lock()
	defer a.shared.Unlock()
	return a.side
}

// systemMessage une las instrucciones y el resumen de lo anterior.
func (a *agent) systemMessage() string {
	system := a.instructions()
	if a.memory.Summary != "" {
		system += "\nEarlier conversation summary (context only):\n" + a.memory.Summary
	}
	return system
}

// askSide responde sin herramientas. Envía las mismas definiciones que el
// agente para que el servicio pueda aprovechar la caché de la conversación.
func askSide(ctx context.Context, client *http.Client, api *connection, model, effort string, side *sideContext, question string, onText func(string)) (tokenUsage, error) {
	messages := append(slices.Clip(side.messages), message{Role: "user", Content: sidePrompt + question})
	if effort != "off" {
		effort = "low" // se espera una respuesta rápida
	}
	if err := api.discover(ctx, client, model); err != nil {
		return tokenUsage{}, err
	}
	res, err := requestChat(ctx, client, api, chatRequest{model: model, effort: effort, messages: messages, tools: side.tools, choice: "none"}, io.Discard)
	if err != nil {
		return tokenUsage{}, err
	}
	defer res.Body.Close()
	reply, err := api.read(res.Body, onText, func(string) {})
	switch {
	case err != nil:
	case strings.TrimSpace(reply.message.Content) == "":
		err = errors.New(api.provider.name + " returned an empty response")
	case reply.finish != "stop":
		err = fmt.Errorf("%s cut the response short: %s", api.provider.name, reply.finish)
	}
	return reply.usage, err
}

// btw es el panel de una pregunta aparte. No se guarda en la conversación.
type btw struct {
	id               int
	question, answer string
	err              error
	busy             bool
	started          time.Time
	cancel           context.CancelFunc
	top, last        int // primera línea visible y máximo desplazamiento
}

type (
	btwTextMsg struct {
		id   int
		text string
	}
	btwDoneMsg struct {
		id    int
		model string
		usage tokenUsage
		err   error
	}
	btwTickMsg int
)

func (u *ui) askBtw(question string) tea.Cmd {
	if question == "" {
		if u.side == nil {
			u.hint = "Type your question after /btw"
		}
		u.sideOpen = u.side != nil // vuelve a mostrar la última
		return nil
	}
	side := u.agent.currentSide()
	if !u.working || side == nil {
		side = u.idleSide()
	}
	ctx, cancel := context.WithCancel(context.Background())
	u.sideID++
	id, client, api, model, effort, send := u.sideID, u.client, u.api, u.model, u.agent.effort, u.send
	u.side = &btw{id: id, question: question, busy: true, started: time.Now(), cancel: cancel}
	u.sideOpen = true
	return tea.Batch(btwTick(id), func() tea.Msg {
		defer cancel()
		used, err := askSide(ctx, client, api, model, effort, side, question, func(text string) { send(btwTextMsg{id, text}) })
		return btwDoneMsg{id, model, used, err}
	})
}

// idleSide prepara el contexto a partir de la conversación guardada. Solo se
// llama cuando nadie más la está modificando.
func (u *ui) idleSide() *sideContext {
	u.agent.memory = &u.session.Memory
	history := u.session.Messages[min(u.session.Memory.Through, len(u.session.Messages)):]
	return newSideContext(u.agent.systemMessage(), history, u.agent.toolList(), 0)
}

func btwTick(id int) tea.Cmd {
	return tea.Tick(200*time.Millisecond, func(time.Time) tea.Msg { return btwTickMsg(id) })
}

func (u *ui) closeBtw() {
	if u.side != nil && u.side.busy {
		u.side.cancel()
		// Lo que ya llegó se conserva para poder releerlo.
		u.side.busy, u.side.err = false, errors.New("Interrupted.")
		if strings.TrimSpace(u.side.answer) == "" {
			u.side = nil
		}
	}
	u.sideOpen = false
}

func (u *ui) finishBtw(msg btwDoneMsg) {
	// Se cobra aunque se haya cerrado el panel.
	u.agent.shared.Lock()
	u.session.Usage.add(msg.model, msg.usage, time.Now())
	u.agent.shared.Unlock()
	if u.side != nil && u.side.id == msg.id && (u.side.busy || msg.err == nil) {
		u.side.busy, u.side.err = false, msg.err
	}
	if !u.working && u.session.ID != "" && msg.usage.Prompt > 0 {
		if err := u.store.save(&u.session); err != nil {
			u.failure(err)
		}
	}
}

func (u *ui) btwKey(key tea.KeyMsg) {
	side := u.side
	page := max(1, u.btwHeight()-1)
	move := 0
	switch key.String() {
	case "esc", "enter", " ", "q":
		u.closeBtw()
		return
	case "up", "k":
		move = -1
	case "down", "j":
		move = 1
	case "pgup":
		move = -page
	case "pgdown":
		move = page
	}
	side.top = max(0, min(side.top+move, side.last))
}

func (u *ui) btwHeight() int { return max(2, u.height/2-6) }

func (u *ui) btwView() string {
	side := u.side
	rule := styleMain.Render(strings.Repeat("─", u.width))
	question := strings.Split(hang("/btw ", terminalText(side.question), u.width-3), "\n")
	if len(question) > 2 {
		question = append(question[:1], ansi.Truncate(question[1], max(1, u.width-5), "")+"…")
	}
	lines := []string{"", rule}
	for _, line := range question {
		lines = append(lines, "  "+styleBold.Render(line))
	}
	var body []string
	if strings.TrimSpace(side.answer) != "" {
		body = strings.Split(u.md.render(side.answer, u.width-4), "\n")
	} else if side.busy {
		body = []string{styleMain.Render("Thinking…") + styleDim.Render(fmt.Sprintf(" (%ds)", int(time.Since(side.started).Seconds())))}
	}
	if side.err != nil {
		body = append(body, strings.Split(styleBad.Render(ansi.Wrap(terminalText(side.err.Error()), max(10, u.width-4), "")), "\n")...)
	}
	height := u.btwHeight()
	side.last = max(0, len(body)-height)
	side.top = min(side.top, side.last)
	end := min(len(body), side.top+height)
	for _, line := range body[side.top:end] {
		lines = append(lines, "  "+line)
	}
	help := "esc close"
	if side.busy {
		help = "esc cancel"
	}
	if side.last > 0 {
		help = fmt.Sprintf("↑/↓ scroll · %d–%d of %d · ", side.top+1, end, len(body)) + help
	}
	if u.working {
		help += " · the main task continues"
	}
	return strings.Join(append(lines, styleDim.Render(ansi.Truncate("  "+help, u.width-1, "…"))), "\n")
}
