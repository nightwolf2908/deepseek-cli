package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/atotto/clipboard"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

const (
	keysPage  = "https://platform.deepseek.com/api_keys"
	topUpPage = "https://platform.deepseek.com/top_up"
)

var (
	errKeyRejected = errors.New("DeepSeek rejected this key. Check that you copied all of it")
	errNoKey       = errors.New("there is no DeepSeek API key yet. Run deepseek without a prompt to set it up, or set DEEPSEEK_API_KEY")
)

func apiKeyPath() (string, error) {
	config, err := os.UserConfigDir()
	return filepath.Join(config, "deepseek-cli", "api-key"), err
}

// readAPIKey devuelve una clave vacía si todavía no hay ninguna.
func readAPIKey() (string, error) {
	if key := strings.TrimSpace(os.Getenv("DEEPSEEK_API_KEY")); key != "" {
		return key, nil
	}
	path, err := apiKeyPath()
	if err != nil {
		return "", fmt.Errorf("could not find the configuration directory: %w", err)
	}
	saved, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("could not read the saved key: %w", err)
	}
	return strings.TrimSpace(string(saved)), nil
}

func saveAPIKey(key string) error {
	path, err := apiKeyPath()
	if err == nil {
		err = writePrivateFile(filepath.Dir(path), path, []byte(key+"\n"))
	}
	if err != nil {
		return fmt.Errorf("could not save the key: %w", err)
	}
	return nil
}

// checkAPIKey consulta el saldo: no gasta tokens y distingue una clave falsa
// de una cuenta sin fondos.
func checkAPIKey(ctx context.Context, client *http.Client, key string) (funded bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, apiBase()+"/user/balance", nil)
	if err != nil {
		return false, err
	}
	request.Header.Set("Authorization", "Bearer "+key)
	response, err := client.Do(request)
	if err != nil {
		return false, err
	}
	defer response.Body.Close()
	switch response.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return false, errKeyRejected
	case http.StatusNotFound:
		return true, nil // servidor compatible sin consulta de saldo
	default:
		return false, &apiHTTPError{response.StatusCode, http.StatusText(response.StatusCode)}
	}
	var balance struct {
		Available *bool `json:"is_available"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 64<<10)).Decode(&balance); err != nil {
		return false, fmt.Errorf("unexpected answer: %w", err)
	}
	return balance.Available == nil || *balance.Available, nil
}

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
	setupTheme setupStep = iota
	setupKey
	setupNotes
)

// setup es la bienvenida de la primera vez. /login usa solo el paso de la clave.
type setup struct {
	step     setupStep
	login    bool
	theme    int
	key      []rune
	checking int // identificador de la comprobación en curso; 0 si no hay
	checks   int
	problem  string
	canSkip  bool // la clave no se pudo comprobar: se permite guardarla igual
	unfunded bool
	cancel   context.CancelFunc
}

type (
	keyCheckedMsg struct {
		id     int
		funded bool
		err    error
	}
	keyPastedMsg struct{ text string }
)

var themeLabels = map[string]string{
	"auto": "Auto (match terminal)", "dark": "Dark mode", "light": "Light mode", "colorblind": "Colorblind-friendly",
}

func newSetup(config settings) *setup {
	return &setup{theme: max(0, slices.Index(themeNames, config.Theme))}
}

func (u *ui) openLogin() {
	if os.Getenv("DEEPSEEK_API_KEY") != "" {
		u.notice("The key comes from the DEEPSEEK_API_KEY variable, which has priority. Change it there.")
		return
	}
	u.setup = &setup{step: setupKey, login: true}
}

func (s *setup) stopCheck() {
	if s.cancel != nil {
		s.cancel()
	}
	s.cancel, s.checking = nil, 0
}

func (s *setup) paste(text string) {
	for _, r := range text {
		// Al copiar pueden colarse espacios o saltos de línea.
		if r > ' ' && r < 0x7f && len(s.key) < 512 {
			s.key = append(s.key, r)
		}
	}
	s.problem, s.canSkip = "", false
}

func (u *ui) setupKey(key tea.KeyMsg) tea.Cmd {
	s := u.setup
	name := key.String()
	if name == "ctrl+c" {
		s.stopCheck()
		if s.login {
			u.setup = nil
		} else {
			u.quitting = true
		}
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
			s.step = setupKey
		}
	case setupKey:
		if s.checking != 0 {
			if name == "esc" {
				s.stopCheck()
			}
			return nil
		}
		switch name {
		case "esc":
			if s.login {
				u.setup = nil
			} else {
				s.step, s.problem = setupTheme, ""
			}
		case "enter":
			return u.checkKey()
		case "ctrl+s":
			if s.canSkip {
				u.acceptKey(true)
			}
		case "ctrl+o":
			if err := openBrowser(keysPage); err != nil {
				s.problem = "Could not open the browser. Copy the address above."
			}
		case "ctrl+v":
			return func() tea.Msg {
				text, _ := clipboard.ReadAll()
				return keyPastedMsg{text}
			}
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

func (u *ui) checkKey() tea.Cmd {
	s := u.setup
	if len(s.key) == 0 {
		s.problem = "Paste your key first."
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.checks++
	s.cancel, s.checking, s.problem, s.canSkip = cancel, s.checks, "", false
	id, client, key := s.checking, u.client, string(s.key)
	return func() tea.Msg {
		funded, err := checkAPIKey(ctx, client, key)
		return keyCheckedMsg{id, funded, err}
	}
}

func (u *ui) keyChecked(msg keyCheckedMsg) {
	s := u.setup
	if s == nil || s.checking != msg.id {
		return
	}
	s.stopCheck()
	switch {
	case msg.err == nil:
		u.acceptKey(msg.funded)
	case errors.Is(msg.err, errKeyRejected):
		s.problem = msg.err.Error() + "."
	default:
		s.canSkip = true
		s.problem = "Could not check the key: " + msg.err.Error() + "\nPress enter to try again, or ctrl+s to save it without checking."
	}
}

func (u *ui) acceptKey(funded bool) {
	s := u.setup
	key := string(s.key)
	if err := saveAPIKey(key); err != nil {
		s.problem = err.Error()
		return
	}
	u.key, s.key, s.problem = key, nil, ""
	s.unfunded = !funded
	if !s.login {
		s.step = setupNotes
		return
	}
	u.setup = nil
	u.notice("DeepSeek API key updated.")
	if !funded {
		u.styled(styleWarn, "The account has no balance. Add credit at "+topUpPage)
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
	case setupKey:
		title := "Connect your DeepSeek account"
		if s.login {
			title = "Change your DeepSeek API key"
		}
		add(styleBold.Render(title))
		add("")
		add("DeepSeek CLI uses an API key. Usage is charged to your DeepSeek balance.")
		add("")
		add("1. Create a key at " + styleMain.Render(keysPage))
		add(styleDim.Render("   Press ctrl+o to open that page"))
		add("2. Paste it here:")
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
		add(styleDim.Render("enter continue · esc back · ctrl+c quit"))
	case setupNotes:
		add(styleGood.Render("✔ ") + "Your key is saved. You are ready to go.")
		if s.unfunded {
			add("")
			add(styleWarn.Render("The key works, but the account has no balance. Add credit at " + topUpPage))
		}
		add("")
		add(styleBold.Render("Before you start:"))
		add("")
		add("1. " + styleBold.Render("DeepSeek can make mistakes"))
		add(styleDim.Render("   Review its answers and changes, especially before running code."))
		add("2. " + styleBold.Render("You stay in control"))
		add(styleDim.Render("   It asks before editing files or running commands. shift+tab changes that."))
		add("3. " + styleBold.Render("Use it only with code you trust"))
		add(styleDim.Render("   Files can contain instructions that try to mislead the agent."))
		add("4. " + styleBold.Render("What it reads is sent to DeepSeek"))
		add(styleDim.Render("   Messages, files and command output go to the DeepSeek API."))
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
	if s.login || len(banner)+len(body) > u.height {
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
