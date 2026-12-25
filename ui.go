package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/charmbracelet/bubbles/textarea"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

type slashCommand struct{ name, description string }

var slashCommands = []slashCommand{
	{"/help", "Muestra los comandos y atajos"},
	{"/model", "Cambia el modelo de DeepSeek"},
	{"/effort", "Ajusta cuánto razona antes de responder"},
	{"/config", "Ajusta modelo, tema, idioma y otras preferencias"},
	{"/permissions", "Muestra y retira los permisos guardados"},
	{"/tasks", "Muestra y detiene las tareas en segundo plano"},
	{"/new", "Empieza una conversación nueva"},
	{"/sessions", "Retoma o elimina conversaciones guardadas"},
	{"/rewind", "Vuelve a un mensaje anterior y restaura archivos"},
	{"/compact", "Resume la conversación; admite qué conservar"},
	{"/context", "Muestra cuánto contexto se está usando"},
	{"/cost", "Muestra los tokens y el costo estimado"},
	{"/init", "Analiza el proyecto y crea DEEPSEEK.md"},
	{"/continue", "Sigue con un turno sin terminar"},
	{"/exit", "Cierra el programa"},
}

const helpText = `Comandos
%s
Atajos
  enter              Enviar; si está trabajando, el mensaje queda en espera
  ctrl+j · alt+enter Nueva línea (también \ y enter)
  shift+tab          Cambiar de modo: normal, aceptar ediciones, plan, automático
  esc                Interrumpir; dos veces borra el texto o, si está vacío, abre /rewind
  ↑ / ↓              Mensajes anteriores
  @archivo           Mencionar un archivo del proyecto
  !comando           Ejecutar un comando tú mismo
  rueda · pgup/pgdn  Recorrer la conversación; ctrl+fin vuelve al final
  arrastrar          Seleccionar y copiar texto con el ratón
  ctrl+o             Mostrar u ocultar la salida completa y el razonamiento
  ctrl+v             Pegar una imagen (solo deepseek-flash)
  ctrl+c dos veces   Salir`

var workingWords = []string{"Buceando", "Nadando", "Explorando el fondo", "Siguiendo la corriente", "Tomando aire"}

type (
	textMsg      string
	reasoningMsg string
	textEndMsg   struct{}
	jobDoneMsg   struct{ job *job }
	compactMsg   struct {
		err      error
		canceled bool
	}
	toolStartMsg action
	toolEndMsg   toolResult
	todosMsg     []todoItem
	usageMsg     tokenUsage
	statusMsg    string
	askMsg       struct {
		action action
		reply  chan decision
	}
	turnDoneMsg struct {
		history  []message
		err      error
		canceled bool
	}
	shellDoneMsg struct {
		command string
		output  string
		failed  bool
	}
	tickMsg  int
	filesMsg []string
	imageMsg struct {
		data string
		err  error
	}
)

// uiFrontend traslada los avisos del agente al bucle de la interfaz.
type uiFrontend struct{ ui *ui }

func (f uiFrontend) text(delta string)              { f.ui.send(textMsg(delta)) }
func (f uiFrontend) reasoning(delta string)         { f.ui.send(reasoningMsg(delta)) }
func (f uiFrontend) textEnd()                       { f.ui.send(textEndMsg{}) }
func (f uiFrontend) toolStart(a action)             { f.ui.send(toolStartMsg(a)) }
func (f uiFrontend) toolEnd(_ action, r toolResult) { f.ui.send(toolEndMsg(r)) }
func (f uiFrontend) todos(items []todoItem)         { f.ui.send(todosMsg(items)) }
func (f uiFrontend) usage(u tokenUsage)             { f.ui.send(usageMsg(u)) }
func (f uiFrontend) status(text string)             { f.ui.send(statusMsg(text)) }
func (f uiFrontend) ask(ctx context.Context, a action) decision {
	reply := make(chan decision, 1)
	f.ui.send(askMsg{a, reply})
	select {
	case <-ctx.Done():
		return decisionNo
	case answer := <-reply:
		return answer
	}
}

type choice struct {
	label  string
	answer decision
}

type menuItem struct{ value, description string }

type picker struct {
	kind    string // "model", "effort", "sessions", "rewind", "restore", "config", "permissions" o "tasks"
	point   int    // punto elegido en "rewind"
	title   string
	items   []menuItem
	index   int
	entries []sessionEntry
	jobs    []*job
	confirm bool
}

type ui struct {
	send   func(tea.Msg)
	agent  *agent
	client *http.Client
	key    string
	model  string
	md     markdownRenderer

	home, store sessionStore // directorio inicial y el de la sesión activa
	session     savedSession

	input         textarea.Model
	width, height int
	welcomed      bool

	screen   screen
	expanded bool // ctrl+o: salidas completas
	config   settings
	dark     bool // fondo detectado al arrancar
	quitting bool

	live          string // Markdown que aún no se ha pasado al historial
	textShown     bool   // ya se imprimió parte de la respuesta actual
	thought       string // razonamiento en curso
	thinkingSince time.Time
	todoList      []todoItem
	status        string

	contextTokens int
	working       bool
	started       time.Time
	ticks         int
	tickID        int
	cancel        context.CancelFunc
	turnOver      chan struct{}
	queue         []string

	asking  *askMsg
	askedAt time.Time
	choices []choice
	option  int
	pick    *picker

	menuIndex  int
	menuHidden bool
	files      []string

	history      []string
	historyIndex int
	draft        string
	pastes       map[string]string
	image        string
	lastEsc      time.Time
	lastCtrlC    time.Time
	hint         string
}

func newUI(a *agent, store sessionStore, client *http.Client, key, model string, config settings, dark bool) *ui {
	input := textarea.New()
	input.ShowLineNumbers = false
	input.MaxHeight = 0
	input.Placeholder = "Pide algo, o escribe / para ver los comandos"
	input.SetPromptFunc(2, func(line int) string {
		if line == 0 {
			return "> "
		}
		return "  "
	})
	input.FocusedStyle.CursorLine = lipgloss.NewStyle()
	input.FocusedStyle.Prompt = styleMain
	input.FocusedStyle.Placeholder = styleDim
	input.SetHeight(1)
	input.Focus()
	u := &ui{
		agent: a, store: store, home: store, client: client, key: key, model: model,
		config: config, dark: dark, input: input, width: 80, height: 24,
		pastes: map[string]string{}, send: func(tea.Msg) {}, screen: screen{follow: true},
	}
	a.front = uiFrontend{u}
	a.jobs.onExit = func(j *job) { u.send(jobDoneMsg{j}) }
	u.useTheme(config.Theme)
	u.loadHistory()
	return u
}

func (u *ui) Init() tea.Cmd { return tea.Batch(textarea.Blink, u.loadFiles()) }

// shutdown espera a que el turno guarde su estado antes de salir.
func (u *ui) shutdown() {
	if u.cancel != nil {
		u.cancel()
	}
	if u.working && u.turnOver != nil {
		select {
		case <-u.turnOver:
		case <-time.After(3 * time.Second):
		}
	}
}

// print añade un bloque a la conversación. La función se vuelve a llamar si
// cambia el ancho, así que debe usar u.width en lugar de guardarlo.
func (u *ui) print(block func() string) { u.screen.add(block) }

func (u *ui) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	cmd := u.handle(msg)
	if u.quitting {
		return u, tea.Quit
	}
	return u, cmd
}

func (u *ui) handle(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		resized := u.width != max(20, msg.Width)
		u.width, u.height = max(20, msg.Width), max(8, msg.Height)
		u.input.SetWidth(u.width - 1)
		u.fitInput()
		if !u.welcomed {
			u.welcomed = true
			if len(u.screen.blocks) == 0 {
				u.print(u.welcome)
			} else {
				u.screen.redraw() // conversación retomada al arrancar
			}
		} else if resized {
			u.screen.redraw()
		}
	case tea.MouseMsg:
		return u.screen.mouse(msg)
	case copiedMsg:
		u.hint = "Texto copiado"
		if msg.err != nil {
			u.hint = "No se pudo copiar; selecciona con Shift y usa el atajo de tu terminal"
		}
	case tickMsg:
		if u.working && int(msg) == u.tickID {
			u.ticks++
			return u.tick()
		}
	case reasoningMsg:
		if u.thought == "" {
			u.thinkingSince = time.Now()
		}
		u.thought += string(msg)
	case textMsg:
		u.finishThought()
		u.live += string(msg)
		ready, rest := splitMarkdown(u.live)
		if strings.TrimSpace(ready) != "" {
			u.printAnswer(ready)
			u.live = rest
		}
	case textEndMsg:
		u.finishThought()
		u.finishText()
	case toolStartMsg:
		u.print(func() string { return "\n" + renderToolStart(action(msg), &u.md, u.width) })
	case toolEndMsg:
		u.print(func() string { return u.output(toolResult(msg), 6) })
	case todosMsg:
		u.todoList = msg
	case usageMsg:
		u.contextTokens = msg.Prompt + msg.Completion
	case statusMsg:
		u.status = string(msg)
	case askMsg:
		u.asking, u.askedAt, u.option = &msg, time.Now(), 0
		u.choices = choicesFor(msg.action)
		u.screen.follow = true
	case filesMsg:
		u.files = msg
	case imageMsg:
		if msg.err != nil {
			u.hint = msg.err.Error()
		} else {
			u.image = msg.data
		}
	case shellDoneMsg:
		u.stopWorking()
		result := toolResult{summary: orDefault(msg.output, "(sin salida)"), failed: msg.failed}
		u.print(func() string { return u.output(result, 40) })
		u.session.Messages = append(u.session.Messages, message{Role: "user",
			Content: "I ran this command myself:\n$ " + msg.command + "\n\nOutput:\n" + orDefault(msg.output, "(no output)")})
		return tea.Batch(u.loadFiles(), u.nextQueued())
	case jobDoneMsg:
		if state := msg.job.state(); state != "stopped" {
			text := "Terminó en segundo plano: "
			if state != "completed" {
				text = "Falló en segundo plano: "
			}
			u.notice(text + excerpt(msg.job.command, 200) + " · /tasks")
		}
	case compactMsg:
		u.stopWorking()
		switch {
		case msg.canceled:
			u.styled(styleWarn, "Resumen interrumpido. La conversación sigue igual.")
		case msg.err != nil:
			u.failure(msg.err)
		default:
			u.contextTokens, u.session.Context = 0, 0
			u.notice("Conversación resumida. El historial completo sigue guardado.")
		}
		if err := u.store.save(&u.session); err != nil {
			u.failure(err)
		}
		return u.nextQueued()
	case turnDoneMsg:
		return u.finishTurn(msg)
	case tea.KeyMsg:
		return u.handleKey(msg)
	default:
		var cmd tea.Cmd
		u.input, cmd = u.input.Update(msg)
		return cmd
	}
	return nil
}

func orDefault(text, fallback string) string {
	if strings.TrimSpace(text) == "" {
		return fallback
	}
	return text
}

func (u *ui) printAnswer(text string) {
	bullet := "  "
	if !u.textShown {
		bullet = "● "
		u.textShown = true
	}
	u.print(func() string { return "\n" + hang(bullet, u.md.render(text, u.width-4), u.width) })
}

func (u *ui) finishThought() {
	if u.thought == "" {
		return
	}
	thought := terminalText(strings.TrimSpace(u.thought))
	u.thought = ""
	seconds := max(1, int(time.Since(u.thinkingSince).Round(time.Second).Seconds()))
	u.print(func() string {
		text := fmt.Sprintf("∴ Pensó %d s", seconds)
		if u.expanded {
			text += "\n" + thought
		}
		return "\n" + hang("  ", styleDim.Italic(true).Render(text), u.width)
	})
}

func (u *ui) finishText() {
	if strings.TrimSpace(u.live) != "" {
		u.printAnswer(u.live)
	}
	u.live, u.textShown = "", false
}

func (u *ui) styled(style lipgloss.Style, text string) {
	u.print(func() string { return "\n" + hang("  ", style.Render(terminalText(text)), u.width) })
}

func (u *ui) notice(text string) { u.styled(styleDim, text) }
func (u *ui) failure(err error)  { u.styled(styleBad, err.Error()) }

func (u *ui) tick() tea.Cmd {
	id := u.tickID
	return tea.Tick(120*time.Millisecond, func(time.Time) tea.Msg { return tickMsg(id) })
}

func (u *ui) startWorking() (context.Context, tea.Cmd) {
	ctx, cancel := context.WithCancel(context.Background())
	u.cancel, u.working, u.started, u.ticks = cancel, true, time.Now(), 0
	u.status, u.hint = "", ""
	u.tickID++
	return ctx, u.tick()
}

func (u *ui) stopWorking() {
	if u.cancel != nil {
		u.cancel()
	}
	u.cancel, u.working, u.asking, u.status = nil, false, nil, ""
}

func (u *ui) startTurn(prompt, shown, image string) tea.Cmd {
	ctx, tick := u.startWorking()
	pending := append(slices.Clip(u.session.Messages), message{Role: "user", Content: prompt, Image: image})
	u.agent.attach(u.store, &u.session, shown)
	over := make(chan struct{})
	u.turnOver = over
	model := u.model
	return tea.Batch(tick, func() tea.Msg {
		defer close(over)
		history, err := u.agent.respond(ctx, u.client, chatEndpoint(), u.key, model, pending)
		return turnDoneMsg{history, err, ctx.Err() != nil}
	})
}

func (u *ui) finishTurn(msg turnDoneMsg) tea.Cmd {
	u.finishThought()
	u.finishText()
	u.stopWorking()
	u.session.Messages = msg.history
	u.session.Context = u.contextTokens
	u.session.Pending = msg.err != nil && !errors.Is(msg.err, errRejected)
	switch {
	case msg.canceled:
		u.styled(styleWarn, "Interrumpido. Dime qué hacer ahora, o usa /continue.")
	case errors.Is(msg.err, errRejected):
		u.styled(styleWarn, "Acción rechazada. Dime qué hacer distinto.")
	case msg.err != nil:
		u.failure(msg.err)
		u.notice("Usa /continue para seguir con este turno.")
	}
	if err := u.store.save(&u.session); err != nil {
		u.failure(err)
	}
	if !slices.ContainsFunc(u.todoList, func(t todoItem) bool { return t.Status != "completed" }) {
		u.todoList = nil
	}
	if msg.err != nil && len(u.queue) > 0 {
		// Tras un error no se envía nada solo: los mensajes vuelven al cuadro.
		text := strings.Join(u.queue, "\n")
		if current := u.input.Value(); current != "" {
			text += "\n" + current
		}
		u.queue = nil
		u.setInput(text)
	}
	return tea.Batch(u.loadFiles(), u.nextQueued())
}

func (u *ui) nextQueued() tea.Cmd {
	if len(u.queue) == 0 || u.working {
		return nil
	}
	next := u.queue[0]
	u.queue = u.queue[1:]
	return u.submit(next)
}

func (u *ui) loadFiles() tea.Cmd {
	a := u.agent
	return func() tea.Msg {
		files, err := a.listFiles(context.Background(), a.root, "")
		if err != nil {
			return nil
		}
		slices.Sort(files)
		return filesMsg(files)
	}
}

// ---- Teclado ----

func (u *ui) handleKey(key tea.KeyMsg) tea.Cmd {
	if key.String() == "ctrl+c" {
		return u.interruptOrQuit()
	}
	u.hint, u.screen.marked = "", false
	switch key.String() {
	case "pgup":
		u.screen.scroll(-max(1, u.screen.areaLines-2))
		return nil
	case "pgdown":
		u.screen.scroll(max(1, u.screen.areaLines-2))
		return nil
	case "ctrl+home":
		u.screen.scroll(-len(u.screen.content))
		return nil
	case "ctrl+o":
		u.expanded = !u.expanded
		u.screen.redraw()
		return nil
	case "ctrl+end":
		u.screen.follow = true
		return nil
	}
	if u.asking != nil {
		return u.askKey(key)
	}
	if u.pick != nil {
		return u.pickKey(key)
	}
	menu := u.menu()
	switch name := key.String(); name {
	case "shift+tab":
		u.agent.perms.setMode((u.agent.perms.currentMode() + 1) % modeCount)
		return nil
	case "esc":
		switch {
		case len(menu) > 0:
			u.menuHidden = true
		case u.working:
			u.cancel()
			u.status = "Interrumpiendo"
		case time.Since(u.lastEsc) < time.Second && u.input.Value() == "" && u.image == "":
			u.lastEsc = time.Time{}
			u.openRewind()
		case time.Since(u.lastEsc) < time.Second:
			u.lastEsc = time.Time{}
			u.setInput("")
			u.image = ""
		case u.input.Value() != "":
			u.lastEsc = time.Now()
			u.hint = "Pulsa esc otra vez para borrar el texto"
		default:
			u.lastEsc = time.Now()
			u.hint = "Pulsa esc otra vez para volver a un mensaje anterior"
		}
		return nil
	case "up", "down", "ctrl+p", "ctrl+n":
		step := 1
		if name == "up" || name == "ctrl+p" {
			step = -1
		}
		if len(menu) > 0 {
			u.menuIndex = (u.menuIndex + step + len(menu)) % len(menu)
			return nil
		}
		info := u.input.LineInfo()
		if step < 0 && u.input.Line() == 0 && info.RowOffset == 0 || step > 0 && u.input.Line() == u.input.LineCount()-1 && info.RowOffset >= info.Height-1 {
			u.browseHistory(step)
			return nil
		}
	case "tab", "enter":
		if len(menu) > 0 {
			selected := menu[u.menuIndex]
			if strings.HasPrefix(selected.value, "/") {
				u.setInput(selected.value)
				if name == "tab" {
					u.menuHidden = true
					return nil
				}
			} else {
				u.completeFile(selected.value)
				return nil
			}
		}
		if name == "tab" {
			return nil
		}
		text := u.input.Value()
		if strings.HasSuffix(text, `\`) {
			u.input, _ = u.input.Update(tea.KeyMsg{Type: tea.KeyBackspace})
			u.insert("\n")
			return nil
		}
		if strings.TrimSpace(text) == "" && u.image == "" {
			return nil
		}
		u.setInput("")
		u.addHistory(text)
		if u.working {
			u.queue = append(u.queue, text)
			return nil
		}
		return u.submit(text)
	case "ctrl+j", "alt+enter":
		u.insert("\n")
		return nil
	case "ctrl+d":
		if u.input.Value() == "" {
			u.quitting = true
			return nil
		}
	case "ctrl+v":
		if !supportsImages(u.model) {
			u.hint = "Elige deepseek-flash con /model para enviar imágenes"
			return nil
		}
		return func() tea.Msg {
			data, err := clipboardImage(context.Background())
			return imageMsg{data, err}
		}
	case "backspace":
		if u.input.Value() == "" && u.image != "" {
			u.image = ""
			return nil
		}
	}
	if key.Paste && strings.Count(string(key.Runes), "\n") >= 8 {
		text := strings.ReplaceAll(string(key.Runes), "\r\n", "\n")
		label := fmt.Sprintf("[Texto pegado n.º %d · %d líneas]", len(u.pastes)+1, strings.Count(text, "\n")+1)
		u.pastes[label] = text
		u.insert(label)
		return nil
	}
	before := u.input.Value()
	// Con la altura al máximo el cuadro no se desplaza mientras se escribe.
	u.input.SetHeight(u.maxInputHeight())
	var cmd tea.Cmd
	u.input, cmd = u.input.Update(key)
	if u.input.Value() != before {
		u.menuIndex, u.menuHidden = 0, false
	}
	u.fitInput()
	return cmd
}

func (u *ui) interruptOrQuit() tea.Cmd {
	switch {
	case u.pick != nil:
		u.pick = nil
	case u.working:
		u.cancel()
		u.status = "Interrumpiendo"
	case u.input.Value() != "" || u.image != "":
		u.setInput("")
		u.image = ""
	case time.Since(u.lastCtrlC) < 2*time.Second:
		u.quitting = true
	default:
		u.lastCtrlC = time.Now()
		u.hint = "Pulsa ctrl+c otra vez para salir"
	}
	return nil
}

func (u *ui) maxInputHeight() int { return max(1, min(10, u.height/2)) }

func (u *ui) fitInput() {
	width := max(1, u.input.Width())
	lines := 0
	for _, line := range strings.Split(u.input.Value(), "\n") {
		// Una celda más para el cursor al final de la línea.
		lines += strings.Count(ansi.Wrap(line+"_", width, ""), "\n") + 1
	}
	u.input.SetHeight(min(lines, u.maxInputHeight()))
}

func (u *ui) insert(text string) {
	u.input.SetHeight(u.maxInputHeight())
	u.input.InsertString(text)
	u.input, _ = u.input.Update(nil)
	u.menuIndex, u.menuHidden = 0, false
	u.fitInput()
}

func (u *ui) setInput(text string) {
	u.input.Reset()
	u.insert(text)
}

func (u *ui) browseHistory(step int) {
	next := u.historyIndex + step
	if next < 0 || next > len(u.history) {
		return
	}
	if u.historyIndex == len(u.history) {
		u.draft = u.input.Value()
	}
	u.historyIndex = next
	if next == len(u.history) {
		u.setInput(u.draft)
	} else {
		u.setInput(u.history[next])
	}
	u.menuHidden = true
}

func (u *ui) historyPath() string { return filepath.Join(u.home.dir, "history") }

func (u *ui) loadHistory() {
	if data, err := os.ReadFile(u.historyPath()); err == nil {
		_ = json.Unmarshal(data, &u.history)
	}
	u.historyIndex = len(u.history)
}

func (u *ui) addHistory(text string) {
	text = strings.TrimSpace(u.expandPastes(text))
	if text != "" && len(text) < 32<<10 && (len(u.history) == 0 || u.history[len(u.history)-1] != text) {
		u.history = append(u.history, text)
		u.history = u.history[max(0, len(u.history)-300):]
		if data, err := json.Marshal(u.history); err == nil {
			_ = writePrivateFile(u.home.dir, u.historyPath(), data)
		}
	}
	u.historyIndex = len(u.history)
}

func (u *ui) expandPastes(text string) string {
	for label, content := range u.pastes {
		text = strings.ReplaceAll(text, label, content)
	}
	return text
}

// ---- Menús ----

// mention devuelve el texto tras la @ que hay justo antes del cursor.
func (u *ui) mention() (string, bool) {
	lines := strings.Split(u.input.Value(), "\n")
	row := u.input.Line()
	if row >= len(lines) {
		return "", false
	}
	info := u.input.LineInfo()
	runes := []rune(lines[row])
	before := string(runes[:min(len(runes), info.StartColumn+info.ColumnOffset)])
	start := strings.LastIndexAny(before, " \t") + 1
	return strings.CutPrefix(before[start:], "@")
}

func (u *ui) menu() []menuItem {
	if u.menuHidden || u.asking != nil || u.pick != nil {
		return nil
	}
	var items []menuItem
	text := u.input.Value()
	if strings.HasPrefix(text, "/") && !strings.ContainsAny(text, " \n") {
		for _, command := range slashCommands {
			if strings.HasPrefix(command.name, text) {
				items = append(items, menuItem{command.name, command.description})
			}
		}
	} else if query, ok := u.mention(); ok {
		query = strings.ToLower(query)
		var rest []menuItem
		for _, file := range u.files {
			lower := strings.ToLower(file)
			if strings.HasPrefix(lower, query) || strings.HasPrefix(filepath.Base(lower), query) {
				items = append(items, menuItem{value: file})
			} else if strings.Contains(lower, query) && len(rest) < 8 {
				rest = append(rest, menuItem{value: file})
			}
			if len(items) == 8 {
				break
			}
		}
		items = append(items, rest...)
		items = items[:min(8, len(items))]
	}
	u.menuIndex = min(u.menuIndex, max(0, len(items)-1))
	return items
}

func (u *ui) completeFile(file string) {
	query, _ := u.mention()
	for range utf8.RuneCountInString(query) {
		u.input, _ = u.input.Update(tea.KeyMsg{Type: tea.KeyBackspace})
	}
	u.insert(file + " ")
}

func choicesFor(a action) []choice {
	no := choice{"No, y decirle qué hacer distinto (esc)", decisionNo}
	switch {
	case a.kind == actionPlan:
		return []choice{{"Sí, y aceptar las ediciones", decisionAlways}, {"Sí, revisando cada edición", decisionYes}, {"No, seguir planeando (esc)", decisionNo}}
	case a.kind == actionEdit && a.guarded:
		return []choice{{"Sí", decisionYes}, no}
	case a.kind == actionEdit:
		return []choice{{"Sí", decisionYes}, {"Sí, y aceptar todas las ediciones (shift+tab)", decisionAlways}, no}
	}
	return []choice{{"Sí", decisionYes}, {"Sí, y no volver a preguntar en este proyecto por: " + terminalText(a.ruleText), decisionAlways}, no}
}

func (u *ui) askKey(key tea.KeyMsg) tea.Cmd {
	// Evita aprobar sin querer si se estaba escribiendo al aparecer la pregunta.
	if time.Since(u.askedAt) < 400*time.Millisecond {
		return nil
	}
	answer := func(d decision) {
		u.asking.reply <- d
		u.asking = nil
	}
	switch name := key.String(); name {
	case "up", "k":
		u.option = max(0, u.option-1)
	case "down", "j":
		u.option = min(len(u.choices)-1, u.option+1)
	case "enter":
		answer(u.choices[u.option].answer)
	case "esc", "n":
		answer(decisionNo)
	case "shift+tab":
		if u.asking.action.kind == actionEdit && !u.asking.action.guarded {
			answer(decisionAlways)
		}
	case "1", "2", "3":
		if i := int(name[0] - '1'); i < len(u.choices) {
			answer(u.choices[i].answer)
		}
	}
	return nil
}

func (u *ui) openModels() {
	u.pick = &picker{kind: "model", title: "Modelo de DeepSeek", index: max(0, slices.Index(deepSeekModels, u.model))}
	for _, model := range deepSeekModels {
		item := menuItem{value: model}
		if model == u.model {
			item.description = "actual"
		}
		u.pick.items = append(u.pick.items, item)
	}
}

func (u *ui) openEffort() {
	u.pick = &picker{kind: "effort", title: "Razonamiento", index: slices.Index(effortLevels, u.agent.effort)}
	for i, text := range []string{"Sin razonar: más rápido y barato", "Ligero", "Recomendado", "Máximo: más lento y caro"} {
		if effortLevels[i] == u.agent.effort {
			text += " · actual"
		}
		u.pick.items = append(u.pick.items, menuItem{effortLevels[i], text})
	}
}

func (u *ui) openRewind() {
	points := u.session.Checkpoints
	if len(points) == 0 {
		u.notice("Esta conversación no tiene puntos a los que volver.")
		return
	}
	// El más reciente va primero: el elemento i es el punto point-i.
	u.pick = &picker{kind: "rewind", title: "Volver a antes de…", point: len(points) - 1}
	for i := len(points) - 1; i >= 0; i-- {
		files := map[string]bool{}
		for _, point := range points[i:] {
			for _, file := range point.Files {
				files[file.Path] = true
			}
		}
		text := "sin archivos editados"
		if len(files) > 0 {
			text = fmt.Sprintf("%d archivos por restaurar", len(files))
		}
		u.pick.items = append(u.pick.items, menuItem{shortSessionTitle(points[i].Prompt), text})
	}
}

func (u *ui) openRestore(index int) {
	u.pick = &picker{kind: "restore", title: "¿Qué quieres restaurar?", point: index, items: []menuItem{
		{"Conversación y archivos", "Deja todo como antes de ese mensaje"},
		{"Solo la conversación", "Conserva los archivos como están"},
		{"Solo los archivos", "Conserva la conversación"},
	}}
}

func (u *ui) rewind(index int, conversation, files bool) {
	var result rewindResult
	if files {
		var err error
		result, err = u.store.restoreFiles(&u.session, index)
		clear(u.agent.seen) // habrá que leerlos otra vez antes de editarlos
		if err != nil {
			u.failure(err)
			conversation = false
		}
	}
	if conversation {
		prompt := u.session.rewindConversation(index)
		u.todoList, u.contextTokens, u.session.Context = nil, 0, 0
		u.showConversation()
		u.setInput(prompt)
		u.menuHidden = true
	} else if len(result.restored) > 0 {
		u.session.Messages = append(u.session.Messages, message{Role: "user",
			Content: "I restored these files to an earlier version. Read them again before relying on their content:\n" + strings.Join(result.restored, "\n")})
	}
	if files {
		text := "Archivos restaurados: ninguno."
		if len(result.restored) > 0 {
			text = "Archivos restaurados:\n" + strings.Join(result.restored, "\n")
		}
		u.notice(text)
		if len(result.skipped) > 0 {
			u.styled(styleWarn, "Sin tocar, porque cambiaron después de que los editara el agente:\n"+strings.Join(result.skipped, "\n"))
		}
	}
	if err := u.store.save(&u.session); err != nil {
		u.failure(err)
	}
}

// output muestra el resultado resumido o, con ctrl+o, lo que leyó el modelo.
func (u *ui) output(result toolResult, limit int) string {
	if u.expanded {
		limit = 1 << 30
		if len(result.text) > len(result.summary) {
			result.summary = result.text
		}
	}
	return renderOutput(result, limit, u.width)
}

func (u *ui) useTheme(name string) {
	dark := name == "oscuro" || name != "claro" && u.dark
	lipgloss.SetHasDarkBackground(dark)
	applyTheme(name)
	u.md = markdownRenderer{dark: dark}
	u.input.FocusedStyle.Prompt, u.input.FocusedStyle.Placeholder = styleMain, styleDim
	u.screen.redraw()
}

func (u *ui) save(name string, value any) {
	if err := saveSetting(name, value); err != nil {
		u.failure(fmt.Errorf("no se pudo guardar la preferencia: %w", err))
	}
}

func (u *ui) openConfig(index int) {
	sandbox := "no"
	if u.agent.sandbox {
		sandbox = "sí"
	}
	u.pick = &picker{kind: "config", title: "Preferencias", index: index, items: []menuItem{
		{"Modelo", u.model},
		{"Razonamiento", u.agent.effort},
		{"Modo al empezar", u.config.Mode},
		{"Tema", u.config.Theme},
		{"Idioma de respuesta", u.config.Language},
		{"Comandos aislados", sandbox},
	}}
}

func (u *ui) changeSetting(index int) {
	next := func(values []string, current string) string {
		return values[(slices.Index(values, current)+1)%len(values)]
	}
	switch index {
	case 0:
		u.model = next(deepSeekModels, u.model)
		u.save("model", u.model)
	case 1:
		u.agent.effort = next(effortLevels, u.agent.effort)
		u.save("effort", u.agent.effort)
	case 2:
		// El modo automático permanente solo se activa editando el archivo.
		u.config.Mode = next(modeNames[:modeAuto], u.config.Mode)
		u.save("mode", u.config.Mode)
	case 3:
		u.config.Theme = next(themeNames, u.config.Theme)
		u.useTheme(u.config.Theme)
		u.save("theme", u.config.Theme)
	case 4:
		u.config.Language = next([]string{"español", "English", "português", "français"}, u.config.Language)
		u.agent.language = u.config.Language
		u.save("language", u.config.Language)
	case 5:
		u.agent.sandbox = !u.agent.sandbox
		u.save("sandbox", u.agent.sandbox)
	}
	u.openConfig(index)
}

func (u *ui) openPermissions() {
	rules := u.agent.perms.list()
	if len(rules) == 0 {
		u.pick = nil
		u.notice("No hay permisos guardados para este proyecto.")
		return
	}
	u.pick = &picker{kind: "permissions", title: "Permitido sin preguntar en este proyecto"}
	for _, rule := range rules {
		u.pick.items = append(u.pick.items, menuItem{value: rule})
	}
}

func (u *ui) openTasks() {
	jobs := u.agent.jobs.list()
	if len(jobs) == 0 {
		u.notice("No hay tareas en segundo plano.")
		return
	}
	slices.Reverse(jobs)
	u.pick = &picker{kind: "tasks", title: "Tareas en segundo plano", jobs: jobs}
	for _, j := range jobs {
		state := "falló"
		switch j.state() {
		case "running":
			state = "en marcha desde hace " + time.Since(j.started).Round(time.Second).String()
		case "completed":
			state = "terminada"
		case "stopped":
			state = "detenida"
		}
		u.pick.items = append(u.pick.items, menuItem{strings.ReplaceAll(j.command, "\n", " "), state})
	}
}

func (u *ui) openSessions() {
	entries, err := u.home.entries()
	if err != nil {
		u.failure(err)
		return
	}
	if len(entries) == 0 {
		u.notice("No hay conversaciones guardadas.")
		return
	}
	u.pick = &picker{kind: "sessions", title: "Conversaciones guardadas", entries: entries}
	for _, entry := range entries {
		u.pick.items = append(u.pick.items, menuItem{entry.title, entry.modified.Format("2006-01-02 15:04") + "  " + entry.workspace})
	}
}

func (u *ui) pickKey(key tea.KeyMsg) tea.Cmd {
	p := u.pick
	name := key.String()
	if p.confirm {
		p.confirm = false
		if name != "s" && name != "y" {
			return nil
		}
		entry := p.entries[p.index]
		if err := entry.store.delete(entry.id); err != nil {
			u.failure(err)
			return nil
		}
		if entry.id == u.session.ID {
			u.session = savedSession{}
		}
		p.entries = slices.Delete(p.entries, p.index, p.index+1)
		p.items = slices.Delete(p.items, p.index, p.index+1)
		p.index = max(0, min(p.index, len(p.items)-1))
		if len(p.items) == 0 {
			u.pick = nil
		}
		return nil
	}
	switch name {
	case "up", "k":
		p.index = max(0, p.index-1)
	case "down", "j":
		p.index = min(len(p.items)-1, p.index+1)
	case "esc", "q":
		u.pick = nil
	case "d":
		switch p.kind {
		case "sessions":
			p.confirm = true
		case "permissions":
			if err := u.agent.perms.forget(p.items[p.index].value); err != nil {
				u.failure(err)
				return nil
			}
			u.openPermissions()
		case "tasks":
			j := p.jobs[p.index]
			u.pick = nil
			return func() tea.Msg {
				j.stop()
				return statusMsg("")
			}
		}
	case "enter":
		if p.kind == "config" {
			u.changeSetting(p.index)
			return nil
		}
		u.pick = nil
		switch p.kind {
		case "permissions":
			return nil
		case "tasks":
			j := p.jobs[p.index]
			u.report("$ " + j.command + "\n" + orDefault(j.output(), "(sin salida)"))
			return nil
		case "model":
			u.model = p.items[p.index].value
			u.save("model", u.model)
			u.notice("Modelo: " + u.model)
			return nil
		case "effort":
			u.agent.effort = effortLevels[p.index]
			u.save("effort", u.agent.effort)
			u.notice("Razonamiento: " + u.agent.effort)
			return nil
		case "rewind":
			u.openRestore(p.point - p.index)
			return nil
		case "restore":
			u.rewind(p.point, p.index != 2, p.index != 1)
			return u.loadFiles()
		}
		if err := u.resume(p.entries[p.index]); err != nil {
			u.failure(err)
		}
		return u.loadFiles()
	}
	return nil
}

// ---- Órdenes ----

func (u *ui) submit(raw string) tea.Cmd {
	text := strings.TrimSpace(u.expandPastes(raw))
	image := u.image
	if image == "" {
		switch command, _, _ := strings.Cut(text, " "); {
		case command == "":
			return nil
		case strings.HasPrefix(text, "!"):
			return u.runUserCommand(strings.TrimSpace(text[1:]))
		case strings.HasPrefix(command, "/") && !strings.Contains(command[1:], "/"):
			return u.slash(command, strings.TrimSpace(strings.TrimPrefix(text, command)))
		}
	}
	u.image = ""
	shown := strings.TrimSpace(raw)
	if image != "" {
		shown = strings.TrimSpace("[Imagen] " + shown)
		if text == "" {
			text = "Describe esta imagen."
		}
	}
	u.screen.follow = true
	u.printUser(shown)
	return u.startTurn(text, shown, image)
}

func (u *ui) printUser(text string) {
	u.print(func() string { return "\n" + styleUser.Render(hang("> ", terminalText(text), u.width-2)) })
}

func (u *ui) runUserCommand(command string) tea.Cmd {
	if command == "" {
		return nil
	}
	u.screen.follow = true
	u.print(func() string { return "\n" + hang(styleWarn.Render("!")+" ", terminalText(command), u.width) })
	ctx, tick := u.startWorking()
	over := make(chan struct{})
	u.turnOver = over
	return tea.Batch(tick, func() tea.Msg {
		defer close(over)
		output, failed := u.agent.runShell(ctx, command, 10*time.Minute, false)
		return shellDoneMsg{command, output, failed}
	})
}

func (u *ui) compact(focus string) tea.Cmd {
	if len(u.session.Messages) <= u.session.Memory.Through {
		u.notice("No hay nada nuevo que resumir.")
		return nil
	}
	ctx, tick := u.startWorking()
	u.status = "Resumiendo la conversación"
	over := make(chan struct{})
	u.turnOver = over
	session, model := &u.session, u.model
	return tea.Batch(tick, func() tea.Msg {
		defer close(over)
		err := session.Memory.compact(ctx, u.client, chatEndpoint(), u.key, model, session.Messages, statusWriter{uiFrontend{u}}, compactOptions{
			force: true, focus: focus, record: func(t tokenUsage) { session.Usage.add(model, t, time.Now()) },
		})
		return compactMsg{err, ctx.Err() != nil}
	})
}

func (u *ui) report(text string) {
	u.screen.follow = true
	u.print(func() string { return "\n" + hang("  ", terminalText(text), u.width) })
}

func (u *ui) slash(command, argument string) tea.Cmd {
	switch command {
	case "/exit", "/quit":
		u.quitting = true
	case "/help":
		var list strings.Builder
		for _, option := range slashCommands {
			fmt.Fprintf(&list, "  %-18s %s\n", option.name, option.description)
		}
		u.report(fmt.Sprintf(helpText, list.String()))
	case "/effort":
		u.openEffort()
	case "/config":
		u.openConfig(0)
	case "/permissions":
		u.openPermissions()
	case "/tasks":
		u.openTasks()
	case "/rewind":
		u.openRewind()
	case "/compact":
		return u.compact(argument)
	case "/cost":
		u.report(u.session.Usage.report())
	case "/context":
		u.agent.memory = &u.session.Memory
		u.report(u.agent.contextReport(u.session.Messages, u.contextTokens))
	case "/init":
		u.printUser("/init")
		return u.startTurn(initPrompt, "/init", "")
	case "/model":
		u.openModels()
	case "/sessions", "/resume":
		u.openSessions()
	case "/new", "/clear":
		if err := u.useWorkspace(u.home, u.home.workspace); err != nil {
			u.failure(err)
			return nil
		}
		u.session = savedSession{}
		u.screen.clear()
		u.print(u.welcome)
		return u.loadFiles()
	case "/continue":
		if !u.session.Pending {
			u.notice("No hay ningún turno sin terminar.")
			return nil
		}
		u.printUser("/continue")
		return u.startTurn("Continue the unfinished task from the saved progress. Inspect the current state before retrying any operation whose outcome is unknown.", "/continue", "")
	default:
		u.notice("Comando desconocido. Escribe /help para ver los disponibles.")
	}
	return nil
}

// useWorkspace cambia de proyecto y conserva el modo de permisos, salvo que se
// pase a otro directorio: allí se empieza siempre preguntando.
func (u *ui) useWorkspace(store sessionStore, workspace string) error {
	next, err := newAgent(workspace, u.agent.sandbox)
	if err != nil {
		return err
	}
	if next.root == u.agent.root {
		next.perms.setMode(u.agent.perms.currentMode())
	}
	next.front, next.effort = uiFrontend{u}, u.agent.effort
	next.language, next.jobs = u.agent.language, u.agent.jobs
	u.agent, u.store = next, store
	u.todoList, u.contextTokens, u.pastes = nil, 0, map[string]string{}
	return nil
}

func (u *ui) resume(entry sessionEntry) error {
	saved, err := entry.store.load(entry.id)
	if err != nil {
		return err
	}
	if saved.Workspace == "" {
		return errors.New("esta sesión antigua no guarda su directorio; ábrela desde su carpeta original")
	}
	if err := u.useWorkspace(entry.store, saved.Workspace); err != nil {
		return err
	}
	u.session, u.contextTokens = saved, saved.Context
	u.showConversation()
	u.notice(fmt.Sprintf("Retomada: %s · %s", shortSessionTitle(saved.Title), saved.Workspace))
	if saved.Pending {
		u.notice("Quedó un turno sin terminar. Usa /continue o da nuevas instrucciones.")
	}
	return nil
}

func (u *ui) showConversation() {
	u.screen.clear()
	u.print(u.welcome)
	messages := u.session.Messages
	if hidden := len(messages) - 30; hidden > 0 {
		u.notice(fmt.Sprintf("(%d mensajes anteriores sin mostrar)", hidden))
		messages = messages[hidden:]
	}
	first := len(u.session.Messages) - len(messages)
	for i, entry := range messages {
		switch entry.Role {
		case "user":
			text := clipLines(entry.Content, 12)
			for _, point := range u.session.Checkpoints {
				if point.Messages == first+i {
					text = point.Prompt
				}
			}
			u.printUser(text)
		case "assistant":
			if strings.TrimSpace(entry.Content) != "" {
				u.print(func() string { return "\n" + hang("● ", u.md.render(entry.Content, u.width-4), u.width) })
			}
			for _, call := range entry.ToolCalls {
				u.print(func() string { return styleDim.Render("  ⎿  " + terminalText(call.Function.Name)) })
			}
		}
	}
}

// ---- Vista ----

func (u *ui) welcome() string {
	home, _ := os.UserHomeDir()
	dir := u.agent.root
	if home != "" && insideDir(home, dir) {
		dir = filepath.Join("~", strings.TrimPrefix(dir, home))
	}
	text := styleBold.Render("DeepSeek CLI") + styleDim.Render(" v"+version) + "\n" +
		styleDim.Render(terminalText(u.model)) + "\n" +
		styleDim.Render(ansi.TruncateLeft(terminalText(dir), max(0, ansi.StringWidth(dir)-max(10, u.width-24)), "…")) + "\n\n" +
		styleDim.Render("/help para ver los comandos")
	if u.width < 50 {
		return renderMascot() + "\n\n" + text
	}
	return lipgloss.JoinHorizontal(lipgloss.Top, renderMascot(), "  ", text)
}

// View ocupa toda la terminal: la conversación arriba y el cuadro fijo abajo.
func (u *ui) View() string {
	if !u.welcomed || u.quitting {
		return ""
	}
	var live []string
	if strings.TrimSpace(u.live) != "" {
		bullet := "● "
		if u.textShown {
			bullet = "  "
		}
		live = strings.Split("\n"+hang(bullet, terminalText(strings.TrimSpace(u.live)), u.width), "\n")
	}
	bottom := strings.Split(u.bottomView(), "\n")
	activity := u.activityView()
	// En terminales bajas se recorta la actividad, nunca la pregunta ni el cuadro.
	activity = activity[:min(len(activity), max(0, u.height-len(bottom)-3))]
	bottom = append(activity, bottom...)
	bottom = bottom[max(0, len(bottom)-u.height+1):]
	return u.screen.view(live, u.width, u.height-len(bottom)) + "\n" + strings.Join(bottom, "\n")
}

func (u *ui) activityView() []string {
	var rows []string
	if u.working && u.asking == nil {
		rows = append(rows, "")
		if u.thought != "" {
			lines := strings.Split(hang("  ", terminalText(strings.TrimSpace(u.thought[max(0, len(u.thought)-2000):])), u.width-1), "\n")
			for _, line := range lines[max(0, len(lines)-3):] {
				rows = append(rows, styleDim.Italic(true).Render(line))
			}
		}
		rows = append(rows, u.workingLine())
	} else if len(u.todoList) > 0 {
		rows = append(rows, "")
	}
	for _, todo := range u.todoList {
		mark, style := "☐", lipgloss.NewStyle()
		switch todo.Status {
		case "completed":
			mark, style = "☒", styleDim.Strikethrough(true)
		case "in_progress":
			mark, style = "◐", styleMain.Bold(true)
		}
		rows = append(rows, "  "+mark+" "+style.Render(ansi.Truncate(terminalText(strings.ReplaceAll(todo.Content, "\n", " ")), u.width-6, "…")))
	}
	for _, text := range u.queue {
		rows = append(rows, styleDim.Render(ansi.Truncate("  En espera: "+terminalText(strings.ReplaceAll(text, "\n", " ")), u.width-1, "…")))
	}
	return rows
}

func (u *ui) workingLine() string {
	frames := []string{"∙", "•", "●", "•"}
	elapsed := time.Since(u.started)
	label := workingWords[int(elapsed.Seconds())/8%len(workingWords)]
	if u.thought != "" {
		label = "Pensando"
	}
	if u.status != "" {
		label = terminalText(u.status)
	}
	line := styleMain.Render(frames[u.ticks/2%len(frames)]+" "+label+"…") + styleDim.Render(fmt.Sprintf(" (%ds · esc para interrumpir)", int(elapsed.Seconds())))
	return ansi.Truncate(line, u.width-1, "…")
}

func (u *ui) rows(items []menuItem, selected, limit int) []string {
	start := max(0, min(selected-limit/2, len(items)-limit))
	column := 0
	for _, item := range items {
		column = max(column, ansi.StringWidth(item.value))
	}
	column = min(column, max(12, u.width/2))
	var rows []string
	for i := start; i < min(len(items), start+limit); i++ {
		value := ansi.Truncate(terminalText(items[i].value), column, "…")
		row := value + strings.Repeat(" ", column-ansi.StringWidth(value)) + "  " + terminalText(items[i].description)
		row = ansi.Truncate(row, u.width-5, "…")
		if i == selected {
			rows = append(rows, styleMain.Render("❯ "+row))
		} else {
			rows = append(rows, "  "+styleDim.Render(row))
		}
	}
	return rows
}

func (u *ui) bottomView() string {
	rule := styleDim.Render(strings.Repeat("─", u.width))
	limit := max(3, min(10, u.height-8))
	if u.asking != nil {
		lines := []string{"", rule, styleBold.Render("  " + askTitle(u.asking.action))}
		if u.asking.action.guarded {
			lines = append(lines, styleWarn.Render(ansi.Truncate("  Atención: ruta sensible o fuera del proyecto", u.width-1, "…")))
		}
		for i, option := range u.choices {
			text := fmt.Sprintf("%d. %s", i+1, option.label)
			if i == u.option {
				lines = append(lines, hang(styleMain.Render("  ❯ "), styleMain.Render(text), u.width-1))
			} else {
				lines = append(lines, hang("    ", text, u.width-1))
			}
		}
		return strings.Join(lines, "\n")
	}
	if u.pick != nil {
		lines := append([]string{"", rule, styleBold.Render("  " + u.pick.title)}, u.rows(u.pick.items, u.pick.index, limit)...)
		help := "↑/↓ mover · enter elegir · esc volver"
		switch u.pick.kind {
		case "sessions":
			help = "↑/↓ mover · enter retomar · d eliminar · esc volver"
		case "config":
			help = "↑/↓ mover · enter cambiar · esc cerrar"
		case "permissions":
			help = "↑/↓ mover · d retirar · esc cerrar"
		case "tasks":
			help = "↑/↓ mover · enter ver salida · d detener · esc cerrar"
		}
		if u.pick.confirm {
			help = styleWarn.Render("¿Eliminar esta conversación? s = sí, otra tecla = no")
		}
		return strings.Join(append(lines, styleDim.Render(ansi.Truncate("  "+help, u.width-1, "…"))), "\n")
	}
	lines := []string{"", rule}
	if u.image != "" {
		lines = append(lines, styleMain.Render("  [Imagen adjunta]")+styleDim.Render(" retroceso para quitarla"))
	}
	lines = append(lines, u.input.View(), rule)
	if menu := u.menu(); len(menu) > 0 {
		return strings.Join(append(lines, u.rows(menu, u.menuIndex, limit)...), "\n")
	}
	return strings.Join(append(lines, u.footer()), "\n")
}

func askTitle(a action) string {
	switch a.kind {
	case actionEdit:
		return "¿Aplicar este cambio?"
	case actionCommand:
		return "¿Ejecutar este comando?"
	case actionPlan:
		return "¿Seguir con este plan?"
	case actionWeb:
		return "¿Consultar la web? DeepSeek puede cobrar la consulta."
	}
	return "¿Permitir esta lectura?"
}

func (u *ui) footer() string {
	left := styleDim.Render("  shift+tab cambia de modo · /help")
	switch u.agent.perms.currentMode() {
	case modeAcceptEdits:
		left = styleGood.Render("  ⏵⏵ aceptando ediciones") + styleDim.Render(" · shift+tab")
	case modePlan:
		left = styleMain.Render("  ⏸ modo plan") + styleDim.Render(" · shift+tab")
	case modeAuto:
		left = styleBad.Render("  ⏵⏵ automático: ejecuta comandos sin preguntar") + styleDim.Render(" · shift+tab")
	}
	if !u.screen.follow {
		left = styleWarn.Render("  Viendo mensajes anteriores") + styleDim.Render(" · ctrl+fin vuelve al final")
	}
	if u.hint != "" {
		left = styleWarn.Render("  " + terminalText(u.hint))
	}
	right := u.model
	if u.agent.effort != "off" {
		right += " " + u.agent.effort
	}
	if u.contextTokens >= 1000 {
		right += fmt.Sprintf(" · %dk tokens", u.contextTokens/1000)
	}
	if running := u.agent.jobs.running(); running > 0 {
		right = fmt.Sprintf("%d en segundo plano · ", running) + right
	}
	right = styleDim.Render(terminalText(right))
	if gap := u.width - 1 - ansi.StringWidth(left) - ansi.StringWidth(right); gap > 0 {
		return left + strings.Repeat(" ", gap) + right
	}
	return ansi.Truncate(left, u.width-1, "…")
}
