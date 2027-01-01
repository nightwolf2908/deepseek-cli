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

	"github.com/atotto/clipboard"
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
Answer it directly in this single reply, using what you already know from the conversation and from any earlier side questions. You cannot use tools or take any action here, so do not promise to. If the conversation does not contain the answer, say so.]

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

const (
	maxSides    = 20       // preguntas aparte que se recuerdan
	maxSideText = 32 << 10 // y cuánto texto de ellas se envía
)

// withEarlier añade las preguntas aparte ya contestadas, de la más antigua a
// la más nueva, para poder seguir con el mismo tema.
func (side *sideContext) withEarlier(sides []*btw) *sideContext {
	var earlier []message
	size := 0
	for _, old := range slices.Backward(sides) {
		size += len(old.question) + len(old.answer)
		if size > maxSideText {
			break
		}
		if !old.busy && old.err == nil {
			earlier = append(earlier, message{Role: "assistant", Content: old.answer}, message{Role: "user", Content: sidePrompt + old.question})
		}
	}
	slices.Reverse(earlier)
	return &sideContext{append(slices.Clip(side.messages), earlier...), side.tools}
}

// askSide responde sin herramientas. Envía las mismas definiciones que el
// agente para que el servicio pueda aprovechar la caché de la conversación.
func askSide(ctx context.Context, client *http.Client, api *connection, model, effort string, side *sideContext, prompt string, onText func(string)) (tokenUsage, error) {
	messages := append(slices.Clip(side.messages), message{Role: "user", Content: prompt})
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

// btw es una pregunta aparte. Vive hasta salir o empezar otra conversación, y
// no se guarda con ella.
type btw struct {
	id               int
	question, answer string
	err              error
	busy             bool
	started          time.Time
	cancel           context.CancelFunc
	top, last        int // primera línea visible y máximo desplazamiento

	drawn      []string // respuesta con formato, para no repetirlo en cada tecla
	drawnText  string
	drawnWidth int
	drawnAt    time.Time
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
		u.sideOpen, u.sideAt = true, max(0, len(u.sides)-1)
		return nil
	}
	side := u.agent.currentSide()
	if !u.working || side == nil {
		side = u.idleSide()
	}
	side = side.withEarlier(u.sides)
	ctx, cancel := context.WithCancel(context.Background())
	u.sideID++
	id, client, api, model, effort, send := u.sideID, u.client, u.api, u.model, u.agent.effort, u.send
	u.sides = append(u.sides, &btw{id: id, question: question, busy: true, started: time.Now(), cancel: cancel})
	if len(u.sides) > maxSides {
		if u.sides[0].busy {
			u.sides[0].cancel()
		}
		u.sides = slices.Delete(u.sides, 0, 1)
	}
	u.sideOpen, u.sideAt = true, len(u.sides)-1
	return tea.Batch(btwTick(id), func() tea.Msg {
		defer cancel()
		used, err := askSide(ctx, client, api, model, effort, side, sidePrompt+question, func(text string) { send(btwTextMsg{id, text}) })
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

func (u *ui) sideByID(id int) *btw {
	for _, side := range u.sides {
		if side.id == id {
			return side
		}
	}
	return nil
}

// sideShown es la pregunta que se ve en la caja, o nil si está cerrada. Un permiso tiene
// prioridad: la caja no debe tapar lo que se va a aprobar.
func (u *ui) sideShown() *btw {
	if !u.sideOpen || u.asking != nil {
		return nil
	}
	if len(u.sides) == 0 {
		return &btw{} // la caja vacía explica cómo preguntar
	}
	return u.sides[u.sideAt]
}

// stopBtw corta la respuesta que se está viendo. Lo que ya llegó se conserva.
func (u *ui) stopBtw(side *btw) {
	side.cancel()
	side.busy, side.err = false, errors.New("Interrupted.")
	if strings.TrimSpace(side.answer) == "" {
		u.sides = slices.DeleteFunc(u.sides, func(other *btw) bool { return other == side })
		u.sideAt = max(0, len(u.sides)-1)
		u.sideOpen = false
	}
}

// clearSides olvida lo que se preguntó aparte al dejar una conversación.
func (u *ui) clearSides() {
	for _, side := range u.sides {
		if side.busy {
			side.cancel()
		}
	}
	u.sides, u.sideAt, u.sideOpen = nil, 0, false
	u.resetRecap()
}

func (u *ui) finishBtw(msg btwDoneMsg) {
	// Se cobra aunque se haya interrumpido.
	u.chargeSide(msg.model, msg.usage)
	if side := u.sideByID(msg.id); side != nil && (side.busy || msg.err == nil) {
		side.busy, side.err = false, msg.err
		if !u.sideOpen {
			u.hint = "The side answer is ready · /btw to read it"
		}
	}
}

// chargeSide anota lo que gastó una petición que no es de la conversación.
func (u *ui) chargeSide(model string, usage tokenUsage) {
	u.agent.shared.Lock()
	u.session.Usage.add(model, usage, time.Now())
	u.agent.shared.Unlock()
	if !u.working && u.session.ID != "" && usage.Prompt > 0 {
		if err := u.store.save(&u.session); err != nil {
			u.failure(err)
		}
	}
}

// btwKey atiende las teclas de la caja y devuelve false con las demás, que son
// del cuadro de texto: se puede seguir escribiendo con la caja abierta.
func (u *ui) btwKey(side *btw, key string) (tea.Cmd, bool) {
	switch key {
	case "shift+up", "ctrl+up":
		side.scroll(-1)
	case "shift+down", "ctrl+down":
		side.scroll(1)
	case "shift+left":
		u.sideAt = max(0, u.sideAt-1)
	case "shift+right":
		u.sideAt = max(0, min(len(u.sides)-1, u.sideAt+1))
	case "ctrl+y":
		text := side.answer
		if strings.TrimSpace(text) == "" {
			return nil, true
		}
		return func() tea.Msg { return copiedMsg{clipboard.WriteAll(text)} }, true
	default:
		return nil, false
	}
	return nil, true
}

func (b *btw) scroll(delta int) { b.top = max(0, min(b.top+delta, b.last)) }

// btwMouse evita que un clic en la caja seleccione el texto que hay detrás.
func (u *ui) btwMouse(msg tea.MouseMsg) bool {
	side := u.sideShown()
	if side == nil || msg.X < u.width-u.sideWidth || msg.Y >= u.sideHeight {
		return false
	}
	switch {
	case msg.Button == tea.MouseButtonWheelUp:
		side.scroll(-3)
	case msg.Button == tea.MouseButtonWheelDown:
		side.scroll(3)
	default:
		return msg.Action == tea.MouseActionPress
	}
	return true
}

func (b *btw) body(md *markdownRenderer, width int) []string {
	if strings.TrimSpace(b.answer) == "" {
		if b.busy {
			return []string{styleMain.Render("Thinking…") + styleDim.Render(fmt.Sprintf(" (%ds)", int(time.Since(b.started).Seconds())))}
		}
	} else if fresh := b.busy && time.Since(b.drawnAt) < 150*time.Millisecond; b.drawn == nil || b.drawnWidth != width || b.drawnText != b.answer && !fresh {
		// Mientras llega no se da formato a cada palabra: frenaría el teclado.
		b.drawn, b.drawnText, b.drawnWidth, b.drawnAt = styledLines(md.render(b.answer, width)), b.answer, width, time.Now()
	}
	if b.err == nil {
		return b.drawn
	}
	return append(slices.Clip(b.drawn), styledLines(styleBad.Render(ansi.Wrap(terminalText(b.err.Error()), max(10, width), "")))...)
}

// withBtw dibuja la caja sobre la esquina superior derecha de la conversación.
func (u *ui) withBtw(conversation string, height int) string {
	u.sideWidth, u.sideHeight = 0, 0
	side := u.sideShown()
	if side == nil || height < 3 {
		return conversation
	}
	width := u.width
	if width >= 70 {
		width = min(72, max(40, width/2))
	} else {
		height = min(height, max(8, height/2)) // debajo se sigue viendo el chat
	}
	box := u.btwBox(side, width, height)
	u.sideWidth, u.sideHeight = width, len(box)
	rows := strings.Split(conversation, "\n")
	for i, line := range box {
		left := ansi.Truncate(rows[i], max(0, u.width-width-1), "")
		rows[i] = left + "\x1b[0m" + strings.Repeat(" ", max(0, u.width-width-ansi.StringWidth(left))) + line
	}
	return strings.Join(rows, "\n")
}

// btwBox ocupa como mucho height filas. Si no cabe todo, la respuesta va antes
// que las preguntas.
func (u *ui) btwBox(side *btw, width, height int) []string {
	inner := width - 4
	oneLine := func(text string) string { return strings.Join(strings.Fields(terminalText(text)), " ") }
	body := side.body(&u.sideMD, inner)
	if side.question == "" {
		body = strings.Split(ansi.Wrap("Ask something without interrupting the main task:", inner, "")+"\n"+styleMain.Render("/btw your question"), "\n")
	}

	var head []string
	if height >= 14 {
		earlier := u.sides[:u.sideAt]
		if hidden := len(earlier) - 5; hidden > 0 {
			head = append(head, styleDim.Render(fmt.Sprintf("+%d earlier", hidden)))
			earlier = earlier[hidden:]
		}
		for _, old := range earlier {
			head = append(head, styleDim.Render(ansi.Truncate("› "+oneLine(old.question), inner, "…")))
		}
	}
	question := strings.Split(ansi.Wrap(oneLine(side.question), inner-2, ""), "\n")
	if len(question) > 2 {
		question = []string{question[0], ansi.Truncate(question[1], inner-3, "") + "…"}
	}
	if height < 8 {
		question = question[:min(len(question), max(0, height-3))]
		question = question[:min(len(question), 1)]
	}
	if side.question == "" {
		question = nil
	}
	for i, line := range question {
		prefix := "  "
		if i == 0 {
			prefix = styleMain.Render("› ")
		}
		head = append(head, prefix+styleBold.Render(line))
	}
	if height >= 10 && side.question != "" {
		head = append(head, "")
	}

	room := max(1, height-2-len(head))
	side.last = max(0, len(body)-room)
	side.top = min(side.top, side.last)
	end := min(len(body), side.top+room)
	rows := append(head, body[side.top:end]...)

	title := styleBold.Render("/btw")
	keys, position := "", ""
	if side.last > 0 {
		keys, position = " · shift+↑/↓", fmt.Sprintf(" %d–%d of %d", side.top+1, end, len(body))
	}
	if len(u.sides) > 1 {
		title += styleDim.Render(fmt.Sprintf(" · %d of %d", u.sideAt+1, len(u.sides)))
		if keys = " · shift+←/→"; position != "" {
			keys = " · shift+arrows"
		}
	}
	help := "esc close" + keys + position
	if !side.busy && side.answer != "" {
		help += " · ctrl+y copy"
	}
	edge := func(left, text, right string) string {
		text = ansi.Truncate(text, width-6, "…")
		return styleMain.Render(left+"─ ") + text + styleMain.Render(" "+strings.Repeat("─", width-5-ansi.StringWidth(text))+right)
	}
	box := []string{edge("╭", title, "╮")}
	for _, row := range rows {
		row = ansi.Truncate(row, inner, "…")
		box = append(box, styleMain.Render("│ ")+row+"\x1b[0m"+strings.Repeat(" ", max(0, inner-ansi.StringWidth(row)))+styleMain.Render(" │"))
	}
	return append(box, edge("╰", styleDim.Render(help), "╯"))
}
