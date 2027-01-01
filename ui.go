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
	{"/help", "Show commands and shortcuts"},
	{"/provider", "Switch between DeepSeek, Kimi, Qwen, Ollama and other servers"},
	{"/model", "Change the model"},
	{"/effort", "Set how much it reasons before answering"},
	{"/config", "Set the model, theme, language and other preferences"},
	{"/permissions", "Show and remove saved permissions"},
	{"/tasks", "Show and stop background tasks"},
	{"/skills", "List custom commands and skills"},
	{"/hooks", "List the active hooks"},
	{"/agents", "List the available subagents"},
	{"/mcp", "Show and reconnect MCP servers"},
	{"/new", "Start a new conversation"},
	{"/cd", "Move this conversation to another directory"},
	{"/sessions", "Resume or delete saved conversations"},
	{"/rewind", "Go back to an earlier message and restore files"},
	{"/btw", "Ask a side question while it keeps working"},
	{"/compact", "Summarize the conversation; accepts what to keep"},
	{"/context", "Show how much context is in use"},
	{"/cost", "Show tokens, estimated cost and account balance"},
	{"/recap", "Summarize what was done; /recap off stops automatic ones"},
	{"/init", "Analyze the project and create DEEPSEEK.md"},
	{"/continue", "Continue an unfinished turn"},
	{"/buddy", "Hatch a companion; also pet, name, off and on"},
	{"/doctor", "Check that everything is set up correctly"},
	{"/login", "Change the API key of the current provider"},
	{"/exit", "Quit"},
}

const helpText = `Commands
%s
Shortcuts
  enter              Send; while it is working, the message is queued
  ctrl+j · alt+enter New line (also \ and enter)
  shift+tab          Change mode: normal, accept edits, plan, auto
  esc                Interrupt; twice clears the text or, if empty, opens /rewind
  ↑ / ↓              Previous messages
  @file              Mention a project file
  !command           Run a command yourself
  /btw question      Ask something else while it keeps working
  /btw               Open the box with your side questions
  shift+arrows       In the /btw box: scroll, or see other questions; ctrl+y copies
  wheel · pgup/pgdn  Scroll the conversation; ctrl+end goes to the end
  drag               Select and copy text with the mouse
  ctrl+o             Show or hide full output and reasoning
  ctrl+v             Paste an image, if the model supports them
  ctrl+c twice       Quit`

type (
	textMsg      string
	reasoningMsg string
	textEndMsg   struct{}
	jobDoneMsg   struct{ job *job }
	compactMsg   struct {
		err      error
		canceled bool
	}
	toolStartMsg  action
	toolEndMsg    toolResult
	agentStartMsg action
	agentStepMsg  struct{ id, text string }
	agentEndMsg   struct {
		action action
		result toolResult
	}
	mcpMsg    struct{ server *mcpServer }
	todosMsg  []todoItem
	usageMsg  tokenUsage
	statusMsg string
	noticeMsg string
	askMsg    struct {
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

func (f uiFrontend) text(delta string)      { f.ui.send(textMsg(delta)) }
func (f uiFrontend) reasoning(delta string) { f.ui.send(reasoningMsg(delta)) }
func (f uiFrontend) textEnd()               { f.ui.send(textEndMsg{}) }
func (f uiFrontend) toolStart(a action) {
	if a.kind == actionAgent {
		f.ui.send(agentStartMsg(a))
	} else {
		f.ui.send(toolStartMsg(a))
	}
}
func (f uiFrontend) toolEnd(a action, r toolResult) {
	if a.kind == actionAgent {
		f.ui.send(agentEndMsg{a, r})
	} else {
		f.ui.send(toolEndMsg(r))
	}
}
func (f uiFrontend) agentProgress(id, text string) { f.ui.send(agentStepMsg{id, text}) }
func (f uiFrontend) todos(items []todoItem)        { f.ui.send(todosMsg(items)) }
func (f uiFrontend) usage(u tokenUsage)            { f.ui.send(usageMsg(u)) }
func (f uiFrontend) notice(text string)            { f.ui.send(noticeMsg(text)) }
func (f uiFrontend) status(text string)            { f.ui.send(statusMsg(text)) }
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
	kind    string // "model", "effort", "sessions", "rewind", "restore", "config", "permissions", "tasks" o "mcp"
	point   int    // punto elegido en "rewind"
	title   string
	items   []menuItem
	index   int
	entries []sessionEntry
	jobs    []*job
	confirm bool
}

type agentRow struct{ id, title, step string }

type ui struct {
	send   func(tea.Msg)
	agent  *agent
	client *http.Client
	api    *connection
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
	agents        []agentRow // subagentes en marcha
	sides         []*btw     // preguntas aparte, de la más antigua a la más nueva
	sideAt        int        // la que se ve en la caja
	sideOpen      bool
	sideID        int
	sideWidth     int // tamaño de la caja dibujada; 0 si no se ve
	sideHeight    int
	sideMD        markdownRenderer
	recap         recapState
	pet           *buddy // nil si aún no ha nacido
	lastKey       time.Time
	setup         *setup // bienvenida o cambio de clave; nil si no se muestra
	status        string

	contextTokens int
	working       bool
	started       time.Time
	word          workingWord // la de este turno
	ticks         int
	turnTokens    int // generados en este turno, según el servicio
	streamed      int // caracteres recibidos que el servicio aún no ha contado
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
	dirs       []menuItem     // sugerencias de /cd
	custom     []customPrompt // comandos propios y skills, para el menú

	history      []string
	historyIndex int
	draft        string
	pastes       map[string]string
	image        string
	lastEsc      time.Time
	lastCtrlC    time.Time
	hint         string
}

func newUI(a *agent, store sessionStore, client *http.Client, api *connection, model string, config settings, dark bool) *ui {
	input := textarea.New()
	input.ShowLineNumbers = false
	input.MaxHeight = 0
	input.Placeholder = "Ask for something, or type / for commands"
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
		agent: a, store: store, home: store, client: client, api: api, model: model,
		config: config, dark: dark, input: input, width: 80, height: 24,
		pastes: map[string]string{}, send: func(tea.Msg) {}, screen: screen{follow: true},
	}
	a.front, a.api, a.model = uiFrontend{u}, api, model
	a.jobs.onExit = func(j *job) { u.send(jobDoneMsg{j}) }
	u.useTheme(config.Theme)
	u.loadHistory()
	u.lastKey = time.Now()
	// Si el archivo está dañado, /buddy lo explica.
	if saved, err := loadBuddy(); err == nil && saved != nil {
		u.pet = &buddy{buddyData: *saved}
	}
	return u
}

func (u *ui) Init() tea.Cmd {
	return tea.Batch(textarea.Blink, u.loadFiles(), u.buddyTick(), u.discoverModel())
}

// shutdown espera a que el turno guarde su estado antes de salir.
func (u *ui) shutdown() {
	u.clearSides()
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
		u.fitPrompt()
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
		if u.setup != nil {
			return nil
		}
		if u.btwMouse(msg) {
			return nil
		}
		return u.screen.mouse(msg)
	case copiedMsg:
		u.hint = "Text copied"
		if msg.err != nil {
			u.hint = "Could not copy; select with Shift and use your terminal's shortcut"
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
		u.streamed += utf8.RuneCountInString(string(msg))
	case textMsg:
		u.finishThought()
		u.live += string(msg)
		u.streamed += utf8.RuneCountInString(string(msg))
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
	case buddyTickMsg:
		return u.buddyStep()
	case doctorMsg:
		return u.showDoctor(msg)
	case toolEndMsg:
		if msg.failed {
			u.react("failed")
		}
		u.print(func() string { return u.output(toolResult(msg), 6) })
	case agentStartMsg:
		u.agents = append(u.agents, agentRow{id: msg.id, title: msg.title, step: "starting"})
	case agentStepMsg:
		for i := range u.agents {
			if u.agents[i].id == msg.id {
				u.agents[i].step = msg.text
			}
		}
	case agentEndMsg:
		u.agents = slices.DeleteFunc(u.agents, func(row agentRow) bool { return row.id == msg.action.id })
		u.print(func() string {
			return "\n" + renderToolStart(msg.action, &u.md, u.width) + "\n" + u.output(msg.result, 6)
		})
	case mcpMsg:
		if text := msg.server.describe(); strings.HasPrefix(text, "failed") {
			u.styled(styleWarn, "MCP server "+msg.server.name+" "+clipLines(text, 3)+"\nUse /mcp to reconnect it.")
		}
		if u.pick != nil && u.pick.kind == "mcp" {
			u.openMCP(u.pick.index)
		}
	case tea.FocusMsg:
		return u.setAway(false)
	case tea.BlurMsg:
		return u.setAway(true)
	case recapTickMsg:
		if int(msg) == u.recap.id && u.wantsRecap() {
			return u.startRecap(false)
		}
	case recapMsg:
		u.finishRecap(msg)
	case balanceMsg:
		msg.entry.balance = msg.text
		u.screen.redraw()
	case btwTickMsg:
		if side := u.sideByID(int(msg)); side != nil && side.busy {
			return btwTick(side.id)
		}
	case btwTextMsg:
		if side := u.sideByID(msg.id); side != nil && side.busy {
			side.answer += msg.text
		}
	case btwDoneMsg:
		u.finishBtw(msg)
	case keyCheckedMsg:
		return u.keyChecked(msg)
	case modelsMsg:
		u.showModels(msg)
	case modelReadyMsg:
		u.modelReady(msg)
	case keyPastedMsg:
		if u.setup != nil && u.setup.checking == 0 {
			u.setup.paste(msg.text)
		}
	case todosMsg:
		u.todoList = msg
	case usageMsg:
		u.contextTokens = msg.Prompt + msg.Completion
		u.turnTokens, u.streamed = u.turnTokens+msg.Completion, 0
	case noticeMsg:
		u.styled(styleWarn, string(msg))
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
		result := toolResult{summary: orDefault(msg.output, "(no output)"), failed: msg.failed}
		u.print(func() string { return u.output(result, 40) })
		u.session.Messages = append(u.session.Messages, message{Role: "user",
			Content: "I ran this command myself:\n$ " + msg.command + "\n\nOutput:\n" + orDefault(msg.output, "(no output)")})
		return tea.Batch(u.loadFiles(), u.nextQueued())
	case jobDoneMsg:
		if state := msg.job.state(); state != "stopped" {
			text := "Background task finished: "
			if state != "completed" {
				text = "Background task failed: "
			}
			u.notice(text + excerpt(msg.job.command, 200) + " · /tasks")
		}
	case compactMsg:
		u.stopWorking()
		switch {
		case msg.canceled:
			u.styled(styleWarn, "Summary interrupted. The conversation is unchanged.")
		case msg.err != nil:
			u.failure(msg.err)
		default:
			u.contextTokens, u.session.Context = 0, 0
			u.notice("Conversation summarized. The full history is still saved.")
		}
		if err := u.store.save(&u.session); err != nil {
			u.failure(err)
		}
		return u.nextQueued()
	case turnDoneMsg:
		return u.finishTurn(msg)
	case tea.KeyMsg:
		u.lastKey = time.Now()
		if u.setup != nil {
			return u.setupKey(msg)
		}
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
		text := fmt.Sprintf("∴ Thought for %ds", seconds)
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
	u.stopRecap()
	u.agent.setSide(u.idleSide()) // hasta que el agente dé su primer paso
	ctx, cancel := context.WithCancel(context.Background())
	u.cancel, u.working, u.started, u.ticks = cancel, true, time.Now(), 0
	u.status, u.hint, u.turnTokens, u.streamed = "", "", 0, 0
	u.tickID++
	u.word = nextWord(u.word)
	return ctx, u.tick()
}

func (u *ui) stopWorking() {
	if u.cancel != nil {
		u.cancel()
	}
	u.cancel, u.working, u.asking, u.status, u.agents = nil, false, nil, "", nil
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
		history, err := u.agent.respond(ctx, u.client, u.api, model, pending)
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
		u.react("stop")
		u.styled(styleWarn, "Interrupted. Tell me what to do next, or use /continue.")
	case errors.Is(msg.err, errRejected):
		u.styled(styleWarn, "Action rejected. Tell me what to do differently.")
	case msg.err == nil:
		u.react("done")
		summary := u.turnSummary()
		u.print(func() string { return "\n" + hang("  ", styleDim.Render(summary), u.width) })
		u.recap.turnEnded, u.recap.done = time.Now(), false
	default:
		u.react("error")
		u.failure(msg.err)
		var failure *apiHTTPError
		switch errors.As(msg.err, &failure); {
		case failure != nil && failure.status == http.StatusUnauthorized:
			u.notice("Use /login to change your API key, and then /continue.")
		case failure != nil && failure.unfunded():
			u.notice("Add credit at " + u.api.provider.topUpPage + " and then use /continue, or switch with /provider.")
		default:
			u.notice("Use /continue to resume this turn.")
		}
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
	return tea.Batch(u.loadFiles(), u.nextQueued(), u.scheduleRecap())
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
	if side := u.sideShown(); side != nil {
		if cmd, handled := u.btwKey(side, key.String()); handled {
			return cmd
		}
	}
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
		case u.sideOpen:
			u.sideOpen = false // si aún responde, sigue; /btw la vuelve a mostrar
		case u.working:
			u.cancel()
			u.status = "Interrupting"
		case time.Since(u.lastEsc) < time.Second && u.input.Value() == "" && u.image == "":
			u.lastEsc = time.Time{}
			u.openRewind()
		case time.Since(u.lastEsc) < time.Second:
			u.lastEsc = time.Time{}
			u.setInput("")
			u.image = ""
		case u.input.Value() != "":
			u.lastEsc = time.Now()
			u.hint = "Press esc again to clear the text"
		default:
			u.lastEsc = time.Now()
			u.hint = "Press esc again to go back to an earlier message"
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
		text := u.input.Value()
		if len(menu) > 0 {
			selected := menu[u.menuIndex]
			if u.completeDirectory(name, selected) {
				return nil
			}
			if selected.value == "/cd" || selected.value == "/btw" && name == "tab" {
				u.setInput(selected.value + " ")
				u.menuHidden = selected.value == "/btw"
				return nil
			}
			if strings.HasPrefix(text, "/cd ") {
				// Con enter y una ruta válida se envía lo escrito.
			} else if strings.HasPrefix(selected.value, "/") {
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
		text = u.input.Value()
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
		if command, question, _ := strings.Cut(strings.TrimSpace(u.expandPastes(text)), " "); command == "/btw" {
			return u.askBtw(strings.TrimSpace(question))
		} else if command == "/buddy" {
			return u.buddyCommand(strings.TrimSpace(question)) // no toca al agente
		} else if argument := strings.TrimSpace(question); command == "/recap" && argument != "" {
			return u.recapCommand(argument) // apagarlo no espera a que termine
		}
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
		if !u.api.info(u.model).vision {
			u.hint = "This model cannot see images: " + u.api.imageHint(u.model)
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
		label := fmt.Sprintf("[Pasted text #%d · %d lines]", len(u.pastes)+1, strings.Count(text, "\n")+1)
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
		if u.input.Value() == "/" {
			u.custom = u.loadCustom()
		}
		u.menuIndex, u.menuHidden = 0, false
		u.refreshDirs()
	}
	u.fitInput()
	return cmd
}

func (u *ui) interruptOrQuit() tea.Cmd {
	side := u.sideShown()
	switch {
	case side != nil && side.busy:
		u.stopBtw(side)
	case u.pick != nil:
		u.pick = nil
	case u.working:
		u.cancel()
		u.status = "Interrupting"
	case u.input.Value() != "" || u.image != "":
		u.setInput("")
		u.image = ""
	case time.Since(u.lastCtrlC) < 2*time.Second:
		u.quitting = true
	default:
		u.lastCtrlC = time.Now()
		u.hint = "Press ctrl+c again to quit"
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
	u.refreshDirs()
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
		for _, prompt := range u.custom {
			if strings.HasPrefix("/"+prompt.name, text) {
				items = append(items, menuItem{"/" + prompt.name, strings.ReplaceAll(prompt.description, "\n", " ")})
			}
		}
	} else if strings.HasPrefix(text, "/cd ") {
		items = u.dirs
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
	no := choice{"No, and tell it what to do differently (esc)", decisionNo}
	switch {
	case a.kind == actionPlan:
		return []choice{{"Yes, and accept edits", decisionAlways}, {"Yes, and review each edit", decisionYes}, {"No, keep planning (esc)", decisionNo}}
	case a.kind == actionEdit && a.guarded:
		return []choice{{"Yes", decisionYes}, no}
	case a.kind == actionEdit:
		return []choice{{"Yes", decisionYes}, {"Yes, and accept all edits (shift+tab)", decisionAlways}, no}
	}
	return []choice{{"Yes", decisionYes}, {"Yes, and don't ask again in this project for: " + terminalText(a.ruleText), decisionAlways}, no}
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

func (u *ui) openModels() tea.Cmd {
	if u.api.provider.dynamic() {
		u.openSetup(setupModel)
		return u.loadModels()
	}
	u.pick = &picker{kind: "model", title: u.api.provider.name + " model · /provider for others"}
	for i, m := range u.api.provider.models {
		item := menuItem{value: m.id, description: m.note}
		if m.id == u.model {
			item.description += " · current"
			u.pick.index = i
		}
		u.pick.items = append(u.pick.items, item)
	}
	return nil
}

// effortShown es el razonamiento que se usa de verdad con este modelo. Está
// vacío si no se puede ajustar.
func (u *ui) effortShown() string {
	if len(u.api.info(u.model).efforts) == 0 {
		return ""
	}
	return u.api.effort(u.model, u.agent.effort)
}

func (u *ui) openEffort() {
	efforts, current := u.api.info(u.model).efforts, u.effortShown()
	if len(efforts) < 2 {
		u.notice("The reasoning of " + u.model + " cannot be adjusted.")
		return
	}
	texts := map[string]string{"off": "No reasoning: faster and cheaper", "low": "Light", "high": "Recommended", "max": "Maximum: slower and more expensive"}
	u.pick = &picker{kind: "effort", title: "Reasoning", index: slices.Index(efforts, current)}
	for _, effort := range efforts {
		text := texts[effort]
		if effort == current {
			text += " · current"
		}
		u.pick.items = append(u.pick.items, menuItem{effort, text})
	}
}

func (u *ui) openRewind() {
	points := u.session.Checkpoints
	if len(points) == 0 {
		u.notice("This conversation has no restore points.")
		return
	}
	// El más reciente va primero: el elemento i es el punto point-i.
	u.pick = &picker{kind: "rewind", title: "Go back to before…", point: len(points) - 1}
	for i := len(points) - 1; i >= 0; i-- {
		files := map[string]bool{}
		for _, point := range points[i:] {
			for _, file := range point.Files {
				files[file.Path] = true
			}
		}
		text := "no edited files"
		if len(files) > 0 {
			text = fmt.Sprintf("%d files to restore", len(files))
		}
		u.pick.items = append(u.pick.items, menuItem{shortSessionTitle(points[i].Prompt), text})
	}
}

func (u *ui) openRestore(index int) {
	u.pick = &picker{kind: "restore", title: "What do you want to restore?", point: index, items: []menuItem{
		{"Conversation and files", "Everything as it was before that message"},
		{"Conversation only", "Keep the files as they are"},
		{"Files only", "Keep the conversation"},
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
		text := "Files restored: none."
		if len(result.restored) > 0 {
			text = "Files restored:\n" + strings.Join(result.restored, "\n")
		}
		u.notice(text)
		if len(result.skipped) > 0 {
			u.styled(styleWarn, "Left alone, because they changed after the agent edited them:\n"+strings.Join(result.skipped, "\n"))
		}
	}
	if err := u.store.save(&u.session); err != nil {
		u.failure(err)
	}
}

// loadCustom reúne comandos propios y skills; los integrados tienen prioridad.
func (u *ui) loadCustom() []customPrompt {
	var all []customPrompt
	for _, prompt := range append(u.agent.commands(), u.agent.skills()...) {
		taken := slices.ContainsFunc(slashCommands, func(c slashCommand) bool { return c.name == "/"+prompt.name }) ||
			slices.Contains([]string{"quit", "resume", "clear"}, prompt.name) ||
			slices.ContainsFunc(all, func(p customPrompt) bool { return p.name == prompt.name })
		if !taken {
			all = append(all, prompt)
		}
	}
	return all
}

func (u *ui) customReport() string {
	all := u.loadCustom()
	if len(all) == 0 {
		return "There are no custom commands or skills. The README explains how to add them."
	}
	var text strings.Builder
	for _, prompt := range all {
		kind, origin := "command", "personal"
		if prompt.dir != "" {
			kind = "skill"
		}
		if prompt.project {
			origin = "project"
		}
		fmt.Fprintf(&text, "/%s · %s %s\n  %s\n", prompt.name, origin, kind, prompt.description)
	}
	return strings.TrimRight(text.String(), "\n")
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
	dark := name == "dark" || name != "light" && u.dark
	lipgloss.SetHasDarkBackground(dark)
	applyTheme(name)
	u.md, u.sideMD = markdownRenderer{dark: dark}, markdownRenderer{dark: dark}
	for _, side := range u.sides {
		side.drawn = nil
	}
	u.input.FocusedStyle.Prompt, u.input.FocusedStyle.Placeholder = styleMain, styleDim
	u.screen.redraw()
}

func (u *ui) save(name string, value any) {
	if err := saveSetting(name, value); err != nil {
		u.failure(fmt.Errorf("could not save the preference: %w", err))
	}
}

func (u *ui) openConfig(index int) {
	sandbox := "no"
	if u.agent.sandbox {
		sandbox = "yes"
	}
	recap := "off"
	if u.config.Recap {
		recap = "on, when you come back (uses a few tokens)"
	}
	u.pick = &picker{kind: "config", title: "Preferences", index: index, items: []menuItem{
		{"Model", u.model},
		{"Reasoning", orDefault(u.effortShown(), "not adjustable")},
		{"Starting mode", u.config.Mode},
		{"Theme", u.config.Theme},
		{"Response language", u.config.Language},
		{"Sandboxed commands", sandbox},
		{"Session recap", recap},
	}}
}

func (u *ui) changeSetting(index int) tea.Cmd {
	next := func(values []string, current string) string {
		return values[(slices.Index(values, current)+1)%len(values)]
	}
	switch index {
	case 0:
		if u.api.provider.dynamic() {
			u.pick = nil
			return u.openModels()
		}
		var models []string
		for _, m := range u.api.provider.models {
			models = append(models, m.id)
		}
		u.chooseModel(next(models, u.model))
	case 1:
		efforts := u.api.info(u.model).efforts
		if len(efforts) == 0 {
			return nil
		}
		u.agent.effort = next(efforts, u.api.effort(u.model, u.agent.effort))
		u.save("effort", u.agent.effort)
	case 2:
		u.config.Mode = next(modeNames[:], u.config.Mode)
		u.save("mode", u.config.Mode)
	case 3:
		u.config.Theme = next(themeNames, u.config.Theme)
		u.useTheme(u.config.Theme)
		u.save("theme", u.config.Theme)
	case 4:
		u.config.Language = next([]string{"auto", "English", "español", "português", "français"}, u.config.Language)
		u.agent.language = u.config.Language
		u.save("language", u.config.Language)
	case 5:
		u.agent.sandbox = !u.agent.sandbox
		u.save("sandbox", u.agent.sandbox)
	case 6:
		u.setRecap(!u.config.Recap)
	}
	u.openConfig(index)
	return nil
}

func (u *ui) openPermissions() {
	rules := u.agent.perms.list()
	if len(rules) == 0 {
		u.pick = nil
		u.notice("There are no saved permissions for this project.")
		return
	}
	u.pick = &picker{kind: "permissions", title: "Allowed without asking in this project"}
	for _, rule := range rules {
		u.pick.items = append(u.pick.items, menuItem{value: rule})
	}
}

func (u *ui) openTasks() {
	jobs := u.agent.jobs.list()
	if len(jobs) == 0 {
		u.notice("There are no background tasks.")
		return
	}
	slices.Reverse(jobs)
	u.pick = &picker{kind: "tasks", title: "Background tasks", jobs: jobs}
	for _, j := range jobs {
		state := "failed"
		switch j.state() {
		case "running":
			state = "running for " + time.Since(j.started).Round(time.Second).String()
		case "completed":
			state = "finished"
		case "stopped":
			state = "stopped"
		}
		u.pick.items = append(u.pick.items, menuItem{strings.ReplaceAll(j.command, "\n", " "), state})
	}
}

func (u *ui) openMCP(index int) {
	servers := u.agent.mcp.servers
	if len(servers) == 0 {
		u.notice("There are no MCP servers. Add one from your terminal with: deepseek mcp add")
		return
	}
	u.pick = &picker{kind: "mcp", title: "MCP servers", index: index}
	for _, s := range servers {
		u.pick.items = append(u.pick.items, menuItem{s.name, strings.ReplaceAll(s.describe(), "\n", " ")})
	}
}

func (u *ui) openSessions() {
	entries, err := u.home.entries()
	if err != nil {
		u.failure(err)
		return
	}
	if len(entries) == 0 {
		u.notice("There are no saved conversations.")
		return
	}
	u.pick = &picker{kind: "sessions", title: "Saved conversations", entries: entries}
	for _, entry := range entries {
		u.pick.items = append(u.pick.items, menuItem{entry.title, entry.modified.Format("2006-01-02 15:04") + "  " + entry.workspace})
	}
}

func (u *ui) pickKey(key tea.KeyMsg) tea.Cmd {
	p := u.pick
	name := key.String()
	if p.confirm {
		p.confirm = false
		if name != "y" {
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
	case "r":
		if p.kind == "mcp" {
			u.agent.mcp.servers[p.index].connect()
			u.openMCP(p.index)
		}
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
			return u.changeSetting(p.index)
		}
		u.pick = nil
		switch p.kind {
		case "permissions":
			return nil
		case "mcp":
			u.report(u.agent.mcp.servers[p.index].report())
			return nil
		case "tasks":
			j := p.jobs[p.index]
			u.report("$ " + j.command + "\n" + orDefault(j.output(), "(no output)"))
			return nil
		case "model":
			u.chooseModel(p.items[p.index].value)
			u.notice("Model: " + u.model)
			return nil
		case "effort":
			u.agent.effort = p.items[p.index].value
			u.save("effort", u.agent.effort)
			u.notice("Reasoning: " + u.agent.effort)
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
		shown = strings.TrimSpace("[Image] " + shown)
		if text == "" {
			text = "Describe this image."
		}
	}
	u.screen.follow = true
	u.printUser(shown)
	if u.buddyVisible() && u.pet.hatching == 0 && strings.Contains(strings.ToLower(text), strings.ToLower(u.pet.Name)) {
		u.pet.say("called")
	}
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
		u.notice("There is nothing new to summarize.")
		return nil
	}
	ctx, tick := u.startWorking()
	u.status = "Summarizing the conversation"
	over := make(chan struct{})
	u.turnOver = over
	session, model := &u.session, u.model
	return tea.Batch(tick, func() tea.Msg {
		defer close(over)
		err := session.Memory.compact(ctx, u.client, u.api, model, session.Messages, statusWriter{uiFrontend{u}}, compactOptions{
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
		return u.showCost()
	case "/recap":
		return u.recapCommand(argument)
	case "/context":
		u.agent.memory = &u.session.Memory
		u.report(u.agent.contextReport(u.session.Messages, u.contextTokens))
	case "/init":
		u.printUser("/init")
		return u.startTurn(initPrompt, "/init", "")
	case "/model":
		return u.openModels()
	case "/sessions", "/resume":
		u.openSessions()
	case "/new", "/clear":
		if err := u.useWorkspace(u.home, u.home.workspace); err != nil {
			u.failure(err)
			return nil
		}
		u.session = savedSession{}
		u.clearSides()
		u.screen.clear()
		u.print(u.welcome)
		return u.loadFiles()
	case "/continue":
		if !u.session.Pending {
			u.notice("There is no unfinished turn.")
			return nil
		}
		u.printUser("/continue")
		return u.startTurn("Continue the unfinished task from the saved progress. Inspect the current state before retrying any operation whose outcome is unknown.", "/continue", "")
	case "/agents":
		u.report(agentReport(u.agent.agentKinds()))
	case "/mcp":
		u.openMCP(0)
	case "/login":
		return u.openLogin()
	case "/provider":
		u.openSetup(setupProvider)
	case "/btw":
		return u.askBtw(argument)
	case "/buddy":
		return u.buddyCommand(argument)
	case "/cd":
		return u.changeDirectory(argument)
	case "/doctor":
		return u.examine()
	case "/hooks":
		u.report(u.agent.hooks.report())
	case "/skills":
		u.report(u.customReport())
	default:
		for _, prompt := range u.loadCustom() {
			if "/"+prompt.name != command {
				continue
			}
			text := prompt.expand(argument)
			if prompt.dir != "" {
				prompt.body = text
				text = prompt.skillText()
			}
			shown := strings.TrimSpace(command + " " + argument)
			u.screen.follow = true
			u.printUser(shown)
			return u.startTurn(text, shown, "")
		}
		u.notice("Unknown command. Type /help to see what is available.")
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
	next.api, next.model = u.api, u.model
	next.language, next.jobs, next.hooks, next.mcp = u.agent.language, u.agent.jobs, u.agent.hooks, u.agent.mcp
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
		return errors.New("this old session did not record its directory; open it from its original folder")
	}
	if err := u.useWorkspace(entry.store, saved.Workspace); err != nil {
		return err
	}
	u.session, u.contextTokens = saved, saved.Context
	u.clearSides()
	u.showConversation()
	u.notice(fmt.Sprintf("Resumed: %s · %s", shortSessionTitle(saved.Title), saved.Workspace))
	if saved.Pending {
		u.notice("A turn was left unfinished. Use /continue or give new instructions.")
	}
	return nil
}

func (u *ui) showConversation() {
	u.screen.clear()
	u.print(u.welcome)
	messages := u.session.Messages
	if hidden := len(messages) - 30; hidden > 0 {
		u.notice(fmt.Sprintf("(%d earlier messages not shown)", hidden))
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
		styleDim.Render(u.api.provider.name+" · "+terminalText(u.model)) + "\n" +
		styleDim.Render(ansi.TruncateLeft(terminalText(dir), max(0, ansi.StringWidth(dir)-max(10, u.width-24)), "…")) + "\n\n" +
		styleDim.Render("/help for commands")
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
	if u.setup != nil {
		return u.setupView()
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
	area := u.height - len(bottom)
	return u.withBtw(u.screen.view(live, u.width, area), area) + "\n" + strings.Join(bottom, "\n")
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
		for _, row := range u.agents {
			title := ansi.Truncate(terminalText(row.title), max(20, u.width/2), "…")
			step := strings.ReplaceAll(terminalText(row.step), "\n", " ")
			rows = append(rows, ansi.Truncate("  ◦ "+title+styleDim.Render(" · "+step), u.width-1, "…"))
		}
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
		rows = append(rows, styleDim.Render(ansi.Truncate("  Queued: "+terminalText(strings.ReplaceAll(text, "\n", " ")), u.width-1, "…")))
	}
	return rows
}

// tokensShown son los tokens generados en este turno. Los que aún no ha contado
// el servicio se estiman: unos 3 por cada 10 caracteres.
func (u *ui) tokensShown() string {
	switch n := u.turnTokens + (u.streamed*3+9)/10; {
	case n == 0:
		return ""
	case n < 1000:
		return fmt.Sprintf("%d tokens", n)
	default:
		return fmt.Sprintf("%.1fk tokens", float64(n)/1000)
	}
}

func (u *ui) workingLine() string {
	frames := []string{"∙", "•", "●", "•"}
	elapsed := time.Since(u.started)
	label, detail := u.word.now, ""
	if len(u.agents) == 1 {
		label = "Waiting for a subagent"
	} else if len(u.agents) > 1 {
		label = fmt.Sprintf("Waiting for %d subagents", len(u.agents))
	}
	if u.thought != "" {
		detail = "thinking · "
	}
	if u.status != "" {
		label = terminalText(u.status)
	}
	if tokens := u.tokensShown(); tokens != "" {
		detail = "↓ " + tokens + " · " + detail
	}
	line := styleMain.Render(frames[u.ticks/2%len(frames)]+" "+label+"…") + styleDim.Render(fmt.Sprintf(" (%s · %sesc to interrupt)", shortDuration(elapsed), detail))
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
			lines = append(lines, styleWarn.Render(ansi.Truncate("  Careful: sensitive path or outside the project", u.width-1, "…")))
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
		help := "↑/↓ move · enter select · esc back"
		switch u.pick.kind {
		case "sessions":
			help = "↑/↓ move · enter resume · d delete · esc back"
		case "config":
			help = "↑/↓ move · enter change · esc close"
		case "permissions":
			help = "↑/↓ move · d remove · esc close"
		case "mcp":
			help = "↑/↓ move · enter show tools · r reconnect · esc close"
		case "tasks":
			help = "↑/↓ move · enter show output · d stop · esc close"
		}
		if u.pick.confirm {
			help = styleWarn.Render("Delete this conversation? y = yes, any other key = no")
		}
		return strings.Join(append(lines, styleDim.Render(ansi.Truncate("  "+help, u.width-1, "…"))), "\n")
	}
	lines := []string{"", styleDim.Render(strings.Repeat("─", u.promptWidth()))}
	if u.image != "" {
		lines = append(lines, styleMain.Render("  [Image attached]")+styleDim.Render(" backspace to remove it"))
	}
	lines = append(lines, u.input.View(), lines[1])
	if menu := u.menu(); len(menu) > 0 {
		return strings.Join(append(u.withBuddy(lines, false), u.rows(menu, u.menuIndex, limit)...), "\n")
	}
	return strings.Join(u.withBuddy(append(lines, u.footer(u.promptWidth())), true), "\n")
}

func askTitle(a action) string {
	switch a.kind {
	case actionEdit:
		return "Apply this change?"
	case actionCommand:
		return "Run this command?"
	case actionMCP:
		return "Use this MCP tool?"
	case actionPlan:
		return "Go ahead with this plan?"
	case actionWeb:
		return "Use the web? DeepSeek may charge for the request."
	}
	return "Allow this read?"
}

func (u *ui) footer(width int) string {
	left := styleDim.Render("  shift+tab to change mode · /help")
	switch u.agent.perms.currentMode() {
	case modeAcceptEdits:
		left = styleGood.Render("  ⏵⏵ accepting edits") + styleDim.Render(" · shift+tab")
	case modePlan:
		left = styleMain.Render("  ⏸ plan mode") + styleDim.Render(" · shift+tab")
	case modeAuto:
		left = styleBad.Render("  ⏵⏵ auto: runs commands without asking") + styleDim.Render(" · shift+tab")
	}
	if !u.screen.follow {
		left = styleWarn.Render("  Viewing earlier messages") + styleDim.Render(" · ctrl+end to go to the end")
	}
	if u.hint != "" {
		left = styleWarn.Render("  " + terminalText(u.hint))
	}
	right := u.model
	if effort := u.effortShown(); effort != "" && effort != "off" {
		right += " " + effort
	}
	if u.contextTokens >= 1000 {
		right += fmt.Sprintf(" · %dk tokens", u.contextTokens/1000)
	}
	if running := u.agent.jobs.running(); running > 0 {
		right = fmt.Sprintf("%d in background · ", running) + right
	}
	right = styleDim.Render(terminalText(right))
	if gap := width - 1 - ansi.StringWidth(left) - ansi.StringWidth(right); gap > 0 {
		return left + strings.Repeat(" ", gap) + right
	}
	return ansi.Truncate(left, width-1, "…")
}
