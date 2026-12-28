package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"syscall"

	"github.com/atotto/clipboard"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

var errNoKey = errors.New("no model provider is set up yet. Run deepseek without a prompt to choose one, or set DEEPSEEK_API_KEY")

func openBrowser(address string) error {
	program := "xdg-open"
	if runtime.GOOS == "darwin" {
		program = "open"
	}
	cmd := exec.Command(program, address)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait()
	return nil
}

type setupStep int

const (
	setupTheme    setupStep = iota
	setupProvider           // qué servicio usar
	setupAddress            // solo para otro servidor
	setupKey
	setupModel // solo para modelos propios
	setupNotes
)

// setup es la bienvenida de la primera vez. /provider, /login y /model usan
// solo una parte: empiezan en otro paso y vuelven a la conversación.
type setup struct {
	step, first setupStep
	partial     bool // no es la primera vez
	theme       int
	provider    int
	api         *connection // servicio que se está configurando
	key         []rune
	address     []rune
	models      []modelInfo
	model       int
	checking    int // identificador de la comprobación en curso; 0 si no hay
	checks      int
	problem     string
	canSkip     bool // la clave no se pudo comprobar: se permite guardarla igual
	unfunded    bool
	cancel      context.CancelFunc
}

type (
	keyCheckedMsg struct {
		id     int
		base   string
		funded bool
		err    error
	}
	modelsMsg struct {
		id     int
		models []modelInfo
		err    error
	}
	modelReadyMsg struct {
		model string
		err   error
	}
	keyPastedMsg struct{ text string }
)

var themeLabels = map[string]string{
	"auto": "Auto (match terminal)", "dark": "Dark mode", "light": "Light mode", "colorblind": "Colorblind-friendly",
}

func newSetup(config settings, api *connection) *setup {
	return &setup{
		theme: max(0, slices.Index(themeNames, config.Theme)), api: api,
		provider: max(0, slices.Index(providers, api.provider)),
	}
}

// openSetup muestra un solo paso, sobre el servicio en uso.
func (u *ui) openSetup(step setupStep) {
	u.setup = newSetup(u.config, u.api)
	u.setup.step, u.setup.first, u.setup.partial = step, step, true
}

func (u *ui) openLogin() tea.Cmd {
	switch p := u.api.provider; {
	case p.envKey() != "":
		u.notice("The key comes from the " + p.keyEnv + " variable, which has priority. Change it there.")
	case p.id == "ollama":
		u.notice("Ollama does not need a key. Use /provider to choose another service.")
	case p.id == "custom":
		u.openSetup(setupAddress)
		u.setup.address = []rune(u.api.base)
	default:
		u.openSetup(setupKey)
	}
	return nil
}

func (s *setup) stopCheck() {
	if s.cancel != nil {
		s.cancel()
	}
	s.cancel, s.checking = nil, 0
}

func (s *setup) paste(text string) {
	field := &s.key
	if s.step == setupAddress {
		field = &s.address
	} else if s.step != setupKey {
		return
	}
	for _, r := range text {
		// Al copiar pueden colarse espacios o saltos de línea.
		if r > ' ' && r < 0x7f && len(*field) < 512 {
			*field = append(*field, r)
		}
	}
	s.problem, s.canSkip = "", false
}

// back vuelve al paso anterior, o cierra si era el primero.
func (u *ui) back() {
	s := u.setup
	s.problem, s.canSkip = "", false
	switch {
	case s.step == s.first:
		if s.partial {
			u.setup = nil
		}
	case s.step == setupProvider:
		s.step = setupTheme
	case s.step == setupKey && s.api.provider.id == "custom", s.step == setupModel && s.api.provider.id == "custom":
		s.step = setupAddress
	default:
		s.step = setupProvider
	}
}

func (u *ui) setupKey(key tea.KeyMsg) tea.Cmd {
	s := u.setup
	name := key.String()
	if name == "ctrl+c" {
		s.stopCheck()
		if s.partial {
			u.setup = nil
		} else {
			u.quitting = true
		}
		return nil
	}
	if s.checking != 0 {
		if name == "esc" {
			s.stopCheck()
		}
		return nil
	}
	if name == "esc" {
		u.back()
		return nil
	}
	switch s.step {
	case setupTheme:
		choose := func(index int) {
			s.theme = max(0, min(index, len(themeNames)-1))
			u.useTheme(themeNames[s.theme])
		}
		switch name {
		case "up", "k":
			choose(s.theme - 1)
		case "down", "j":
			choose(s.theme + 1)
		case "1", "2", "3", "4":
			choose(int(name[0] - '1'))
		case "enter":
			u.config.Theme = themeNames[s.theme]
			if err := saveSetting("theme", u.config.Theme); err != nil {
				s.problem = "Could not save the preference: " + err.Error()
			}
			s.step = setupProvider
		}
	case setupProvider:
		last := len(providers) - 1
		switch name {
		case "up", "k":
			s.provider = max(0, s.provider-1)
		case "down", "j":
			s.provider = min(last, s.provider+1)
		case "1", "2", "3", "4", "5":
			s.provider = min(last, int(name[0]-'1'))
		case "enter":
			return u.chooseProvider()
		}
	case setupModel:
		last := len(s.models) - 1
		switch name {
		case "up", "k":
			s.model = max(0, s.model-1)
		case "down", "j":
			s.model = max(0, min(last, s.model+1))
		case "r":
			return u.loadModels()
		case "enter":
			if last < 0 {
				return u.loadModels()
			}
			return u.useProvider(s.api, s.models[s.model].id)
		}
	case setupAddress:
		switch name {
		case "enter":
			address, err := serverAddress(string(s.address))
			if err != nil {
				s.problem = err.Error()
				return nil
			}
			// Se prepara aparte: si se cancela, la conexión en uso no cambia.
			next := &connection{provider: s.api.provider, base: address, window: s.api.window, known: map[string]modelInfo{}}
			if address == s.api.base { // otro servidor no debe recibir la clave
				next.key = s.api.key
			}
			s.api = next
			return u.loadModels()
		case "ctrl+v":
			return pasteField
		case "ctrl+u":
			s.address, s.problem = nil, ""
		case "backspace":
			s.address = s.address[:max(0, len(s.address)-1)]
		default:
			if key.Type == tea.KeyRunes && !key.Alt {
				s.paste(string(key.Runes))
			}
		}
	case setupKey:
		switch name {
		case "enter":
			return u.checkKey()
		case "ctrl+s":
			if s.canSkip {
				return u.acceptKey(s.api.base, true)
			}
		case "ctrl+o":
			if s.api.provider.keysPage == "" {
				return nil
			}
			if err := openBrowser(s.api.provider.keysPage); err != nil {
				s.problem = "Could not open the browser. Copy the address above."
			}
		case "ctrl+v":
			return pasteField
		case "ctrl+u":
			s.key, s.problem = nil, ""
		case "backspace":
			s.key = s.key[:max(0, len(s.key)-1)]
		default:
			if key.Type == tea.KeyRunes && !key.Alt {
				s.paste(string(key.Runes))
			}
		}
	case setupNotes:
		if name == "enter" {
			u.setup = nil
			u.screen.redraw()
		}
	}
	return nil
}

func pasteField() tea.Msg {
	text, _ := clipboard.ReadAll()
	return keyPastedMsg{text}
}

// chooseProvider pide lo que falte para usar el servicio elegido.
func (u *ui) chooseProvider() tea.Cmd {
	s := u.setup
	s.problem, s.key, s.models = "", nil, nil
	p := providers[s.provider]
	api, err := p.connect(u.config)
	if err != nil {
		s.problem = err.Error()
		return nil
	}
	s.api = api
	switch {
	case p.id == "custom":
		s.step, s.address = setupAddress, []rune(api.base)
	case p.dynamic():
		s.step = setupModel
		return u.loadModels()
	case api.key == "":
		s.step = setupKey
	default:
		return u.useProvider(api, u.config.modelFor(p))
	}
	return nil
}

func (s *setup) startCheck() (context.Context, int) {
	ctx, cancel := context.WithCancel(context.Background())
	s.checks++
	s.cancel, s.checking, s.problem, s.canSkip = cancel, s.checks, "", false
	return ctx, s.checking
}

// loadModels pregunta al servidor qué modelos tiene.
func (u *ui) loadModels() tea.Cmd {
	s := u.setup
	ctx, id := s.startCheck()
	api, client := s.api, u.client
	return func() tea.Msg {
		models, err := api.list(ctx, client)
		return modelsMsg{id, models, err}
	}
}

func (u *ui) showModels(msg modelsMsg) {
	s := u.setup
	if s == nil || s.checking != msg.id {
		return
	}
	s.stopCheck()
	if msg.err != nil && rejectedKey(msg.err) {
		// Un servidor propio puede pedir una clave.
		if s.step == setupKey {
			s.problem = "The server rejected this key."
		}
		s.step = setupKey
		return
	}
	if msg.err != nil {
		s.problem = msg.err.Error()
		return
	}
	s.step, s.models = setupModel, msg.models
	s.model = max(0, slices.IndexFunc(msg.models, func(m modelInfo) bool { return m.id == u.config.modelFor(s.api.provider) }))
}

func (u *ui) checkKey() tea.Cmd {
	s := u.setup
	if len(s.key) == 0 {
		s.problem = "Paste your key first."
		return nil
	}
	if s.api.provider.id == "custom" {
		s.api.key = string(s.key)
		return u.loadModels()
	}
	ctx, id := s.startCheck()
	client := u.client
	p := s.api.provider
	probe := &connection{provider: p, base: s.api.base, key: string(s.key)}
	if slices.Contains(p.otherBases, probe.base) && os.Getenv(p.baseEnv) == "" {
		probe.base = p.base // la clave nueva puede ser de otra región
	}
	return func() tea.Msg {
		base, funded, err := probe.check(ctx, client)
		return keyCheckedMsg{id, base, funded, err}
	}
}

func (u *ui) keyChecked(msg keyCheckedMsg) tea.Cmd {
	s := u.setup
	if s == nil || s.checking != msg.id {
		return nil
	}
	s.stopCheck()
	switch {
	case msg.err == nil:
		return u.acceptKey(msg.base, msg.funded)
	case errors.Is(msg.err, errKeyRejected):
		s.problem = s.api.provider.name + ": " + msg.err.Error() + "."
	default:
		s.canSkip = true
		s.problem = "Could not check the key: " + msg.err.Error() + "\nPress enter to try again, or ctrl+s to save it without checking."
	}
	return nil
}

func (u *ui) acceptKey(base string, funded bool) tea.Cmd {
	s := u.setup
	p := s.api.provider
	if err := p.saveKey(string(s.key)); err != nil {
		s.problem = err.Error()
		return nil
	}
	s.unfunded = !funded
	if base != "" && base != s.api.base {
		u.saveAddress(p, base)
	}
	api, err := p.connect(u.config)
	if err != nil {
		s.problem = err.Error()
		return nil
	}
	s.key = nil
	return u.useProvider(api, u.config.modelFor(p))
}

func (u *ui) saveAddress(p *provider, base string) {
	addresses := maps.Clone(u.config.Addresses)
	if addresses == nil {
		addresses = map[string]string{}
	}
	addresses[p.id] = base
	u.config.Addresses = addresses
	u.save("addresses", addresses)
}

// useProvider cambia de servicio y de modelo, y termina la configuración.
func (u *ui) useProvider(api *connection, model string) tea.Cmd {
	s, p := u.setup, api.provider
	if p.id == "custom" {
		u.saveAddress(p, api.base)
		if err := p.saveKey(api.key); err != nil {
			u.failure(err)
		}
	}
	u.api, u.agent.api = api, api
	u.chooseModel(model)
	if s != nil && !s.partial {
		s.api, s.step = api, setupNotes
	} else {
		u.setup = nil
		text := "Now using " + p.name + " · " + model
		if s != nil && s.first == setupKey {
			text = p.name + " API key updated."
		}
		u.notice(text)
		if s != nil && s.unfunded {
			u.styled(styleWarn, "The account has no balance. Add credit at "+p.topUpPage)
		}
	}
	return u.discoverModel()
}

// chooseModel guarda el modelo, y con qué servicio se usa.
func (u *ui) chooseModel(model string) {
	p := u.api.provider
	models := maps.Clone(u.config.Models)
	if models == nil {
		models = map[string]string{}
	}
	models[u.config.Provider] = u.config.Model
	models[p.id] = model
	delete(models, "")
	u.model, u.agent.model = model, model
	u.config.Provider, u.config.Model, u.config.Models = p.id, model, models
	u.save("provider", p.id)
	u.save("model", model)
	u.save("models", models)
}

// discoverModel averigua en segundo plano qué admite un modelo propio.
func (u *ui) discoverModel() tea.Cmd {
	api, client, model := u.api, u.client, u.model
	if api.provider.id != "ollama" || model == "" {
		return nil
	}
	return func() tea.Msg { return modelReadyMsg{model, api.discover(context.Background(), client, model)} }
}

func (u *ui) modelReady(msg modelReadyMsg) {
	switch {
	case msg.model != u.model:
	case msg.err != nil:
		u.styled(styleWarn, msg.err.Error())
	case !u.api.info(msg.model).tools:
		u.styled(styleWarn, msg.model+" cannot use tools, so it can only chat: it will not read or edit files. Choose another with /model.")
	}
}

func (u *ui) setupView() string {
	s := u.setup
	width := min(u.width, 78)
	var body []string
	add := func(text string) { body = append(body, strings.Split(hang("  ", text, width), "\n")...) }
	switch s.step {
	case setupTheme:
		add(styleBold.Render("Let's get started."))
		add("")
		add("Choose the colors that look best in your terminal")
		add(styleDim.Render("You can change this later with /config"))
		add("")
		for i, name := range themeNames {
			line := fmt.Sprintf("%d. %s", i+1, themeLabels[name])
			if i == s.theme {
				body = append(body, styleMain.Render("  ❯ "+line))
			} else {
				body = append(body, "    "+line)
			}
		}
		if u.height >= 24 {
			add("")
			add(styleDim.Render(strings.Repeat("╌", max(1, min(width-4, 50)))))
			add(renderDiff("func greet() {\n    fmt.Println(\"Hello, world!\")\n}\n", "func greet() {\n    fmt.Println(\"Hello, DeepSeek!\")\n}\n"))
			add(styleDim.Render(strings.Repeat("╌", max(1, min(width-4, 50)))))
		}
		add("")
		add(styleDim.Render("↑/↓ move · enter select"))
	case setupProvider:
		add(styleBold.Render("Choose who runs the model"))
		add("")
		add(styleDim.Render("You can change it later with /provider. Each one keeps its own key."))
		add("")
		for i, p := range providers {
			note := p.note
			if key, err := p.readKey(); err == nil && key != "" && p.needsKey() {
				note += " · key saved"
			}
			mark, name := "    ", fmt.Sprintf("%d. %-12s", i+1, p.name)
			if i == s.provider {
				mark, name = styleMain.Render("  ❯ "), styleMain.Render(name)
			}
			body = append(body, ansi.Truncate(mark+name+" "+styleDim.Render(note), width, "…"))
		}
		if s.problem != "" {
			add("")
			add(styleBad.Render(terminalText(s.problem)))
		}
		add("")
		add(styleDim.Render("↑/↓ move · enter select · esc back"))
	case setupAddress:
		add(styleBold.Render("Connect your server"))
		add("")
		add("Type the address of a server compatible with the OpenAI API, such as LM Studio, llama.cpp or vLLM.")
		add("")
		address := terminalText(string(s.address))
		if address == "" {
			address = styleDim.Render("http://localhost:1234/v1")
		}
		add(styleMain.Render("> ") + address + "▏")
		add("")
		if s.checking != 0 {
			add(styleMain.Render("Connecting…"))
		} else if s.problem != "" {
			add(styleBad.Render(terminalText(s.problem)))
		}
		add("")
		add(styleDim.Render("enter continue · ctrl+u clear · esc back"))
	case setupModel:
		add(styleBold.Render("Choose a model"))
		add(styleDim.Render(s.api.provider.name + " at " + s.api.base))
		add("")
		switch {
		case s.checking != 0:
			add(styleMain.Render("Looking for models…"))
		case s.problem != "":
			add(styleBad.Render(terminalText(s.problem)))
			if s.api.provider.id == "ollama" {
				add("")
				add("If you do not have Ollama yet, install it from " + styleMain.Render("https://ollama.com/download"))
			}
		case len(s.models) == 0 && s.api.provider.id == "ollama":
			add("Ollama is running, but it has no models. Install one that can use tools, in another terminal:")
			add("")
			add(styleMain.Render("ollama pull qwen3:8b"))
			add("")
			add(styleDim.Render("Smaller ones need less memory, but make more mistakes: qwen3:4b"))
		case len(s.models) == 0:
			add("The server has no models. Load one and try again.")
		default:
			items := make([]menuItem, len(s.models))
			for i, m := range s.models {
				items[i] = menuItem{m.id, m.note}
			}
			for _, row := range u.rows(items, s.model, max(3, min(12, u.height-12))) {
				body = append(body, "  "+row)
			}
		}
		add("")
		help := "↑/↓ move · enter select · r reload · esc back"
		if len(s.models) == 0 {
			help = "enter try again · esc back"
		}
		add(styleDim.Render(help))
	case setupKey:
		p := s.api.provider
		title := "Connect your " + p.name + " account"
		if s.partial && s.first == setupKey {
			title = "Change your " + p.name + " API key"
		}
		add(styleBold.Render(title))
		add("")
		if p.keysPage == "" {
			add("This server asks for a key. Paste it here:")
		} else {
			add("DeepSeek CLI uses an API key. Usage is charged to your " + p.name + " account.")
			add("")
			add("1. Create a key at " + styleMain.Render(p.keysPage))
			add(styleDim.Render("   Press ctrl+o to open that page"))
			add("2. Paste it here:")
		}
		add("")
		// Se muestra que hay texto, nunca la clave.
		dots := strings.Repeat("•", min(len(s.key), max(8, width-12)))
		if len(s.key) == 0 {
			dots = styleDim.Render("sk-…")
		}
		add(styleMain.Render("> ") + dots + "▏")
		add("")
		switch {
		case s.checking != 0:
			add(styleMain.Render("Checking the key…"))
		case s.problem != "":
			add(styleBad.Render(terminalText(s.problem)))
		default:
			add(styleDim.Render("It is saved only on this computer, in a file that only you can read."))
		}
		add("")
		add(styleDim.Render("enter continue · esc back"))
	case setupNotes:
		p := s.api.provider
		add(styleGood.Render("✔ ") + "You are ready to go with " + styleBold.Render(p.name+" · "+terminalText(u.model)) + ".")
		if s.unfunded {
			add("")
			add(styleWarn.Render("The key works, but the account has no balance. Add credit at " + p.topUpPage))
		}
		add("")
		add(styleBold.Render("Before you start:"))
		add("")
		add("1. " + styleBold.Render("The model can make mistakes"))
		add(styleDim.Render("   Review its answers and changes, especially before running code."))
		add("2. " + styleBold.Render("You stay in control"))
		add(styleDim.Render("   It asks before editing files or running commands. shift+tab changes that."))
		add("3. " + styleBold.Render("Use it only with code you trust"))
		add(styleDim.Render("   Files can contain instructions that try to mislead the agent."))
		if s.api.private(u.model) {
			add("4. " + styleBold.Render("What it reads stays on this computer"))
			add(styleDim.Render("   Messages, files and command output go only to your own server."))
		} else {
			place := p.name
			if p.id == "custom" {
				place = s.api.base
			}
			add("4. " + styleBold.Render("What it reads is sent to "+place))
			add(styleDim.Render("   Messages, files and command output leave this computer."))
		}
		add("")
		add("It will work in " + styleMain.Render(terminalText(u.agent.root)))
		add("")
		add(styleMain.Render("Press enter to continue…"))
	}
	rule := styleDim.Render(strings.Repeat("…", max(1, min(width-4, 58))))
	waves := styleMain.Render(ansi.Truncate(strings.Repeat("~≈", 40), max(1, min(width-4, 58)), ""))
	banner := []string{"", styleMain.Render("  Welcome to DeepSeek CLI") + styleDim.Render(" v"+version), "  " + rule, ""}
	for i, line := range strings.Split(renderMascot(), "\n") {
		banner = append(banner, strings.Repeat(" ", 6)+line+[]string{"            *", "    ·              °", "          °", "", ""}[min(i, 4)])
	}
	banner = append(banner, "  "+waves, "")
	if s.partial || len(banner)+len(body) > u.height {
		banner = []string{"", styleMain.Render("  DeepSeek CLI"), ""}
	}
	lines := append(banner, body...)
	if extra := len(lines) - u.height; extra > 0 {
		lines = lines[extra:]
	}
	for i := range lines {
		lines[i] = ansi.Truncate(lines[i], u.width, "")
	}
	return strings.Join(lines, "\n")
}
