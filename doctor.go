package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
)

var releasesPage = "https://github.com/nightwolf2908/deepseek-cli/releases/latest"

type healthLevel int

const (
	healthGood healthLevel = iota
	healthNote             // opcional: no hace falta arreglarlo
	healthWarn
	healthBad
)

type healthCheck struct {
	level healthLevel
	text  string
	fix   string
}

type healthGroup struct {
	name   string
	checks []healthCheck
}

func (g *healthGroup) add(level healthLevel, text, fix string) {
	g.checks = append(g.checks, healthCheck{level, text, fix})
}

type healthReport []healthGroup

func (r healthReport) count(level healthLevel) int {
	total := 0
	for _, group := range r {
		for _, check := range group.checks {
			if check.level == level {
				total++
			}
		}
	}
	return total
}

func countOf(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

func (r healthReport) summary() string {
	bad, warn := r.count(healthBad), r.count(healthWarn)
	switch {
	case bad > 0 && warn > 0:
		return countOf(bad, "problem") + " and " + countOf(warn, "warning") + " found."
	case bad > 0:
		return countOf(bad, "problem") + " found."
	case warn > 0:
		return "It works, with " + countOf(warn, "warning") + "."
	}
	return "Everything looks good."
}

func (r healthReport) render(width int) string {
	marks := map[healthLevel]string{
		healthGood: styleGood.Render("✔ "), healthNote: styleDim.Render("· "),
		healthWarn: styleWarn.Render("! "), healthBad: styleBad.Render("✘ "),
	}
	var out strings.Builder
	for _, group := range r {
		out.WriteString(styleBold.Render(group.name) + "\n")
		for _, check := range group.checks {
			out.WriteString(hang("  "+marks[check.level], terminalText(check.text), width) + "\n")
			if check.fix != "" {
				out.WriteString(hang("      ", styleDim.Render(terminalText(check.fix)), width) + "\n")
			}
		}
		out.WriteByte('\n')
	}
	style := styleGood
	if r.count(healthBad) > 0 {
		style = styleBad
	} else if r.count(healthWarn) > 0 {
		style = styleWarn
	}
	return out.String() + style.Render(r.summary())
}

// doctor es una copia de lo que necesita la revisión, para poder hacerla fuera
// del bucle de la interfaz. Solo consulta: no arregla nada por su cuenta.
type doctor struct {
	client  *http.Client
	key     string
	agent   *agent
	store   sessionStore
	sandbox bool
	live    bool // los servidores MCP están en marcha
}

func (d doctor) run(ctx context.Context) healthReport {
	// La versión y la cuenta usan la red: se consultan a la vez.
	installation := make(chan healthGroup, 1)
	go func() { installation <- d.checkInstallation(ctx) }()
	account := d.checkAccount(ctx)
	return healthReport{<-installation, account, d.checkSettings(), d.checkTools(), d.checkProject(), checkTerminal()}
}

func (d doctor) checkInstallation(ctx context.Context) healthGroup {
	g := healthGroup{name: "Installation"}
	latest, err := latestVersion(ctx, d.client)
	switch {
	case err != nil:
		g.add(healthNote, "Version "+version+"; could not check for a newer one: "+err.Error(), "")
	case compareVersions(version, latest) < 0:
		g.add(healthWarn, "Version "+version+"; "+latest+" is available", "Update with: curl -fsSL https://raw.githubusercontent.com/nightwolf2908/deepseek-cli/master/install.sh | sh")
	case compareVersions(version, latest) > 0:
		g.add(healthGood, "Version "+version+", newer than the published one ("+latest+")", "")
	default:
		g.add(healthGood, "Version "+version+", up to date", "")
	}
	current, err := os.Executable()
	if err == nil {
		current, err = filepath.EvalSymlinks(current)
	}
	if err != nil {
		g.add(healthNote, "Could not find where the program is installed: "+err.Error(), "")
		return g
	}
	var found []string
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		path, err := exec.LookPath(filepath.Join(dir, "deepseek"))
		if err != nil {
			continue
		}
		if path, err = filepath.EvalSymlinks(path); err == nil && !slices.Contains(found, path) {
			found = append(found, path)
		}
	}
	switch {
	case len(found) == 0:
		g.add(healthWarn, "Running from "+current+", which is not in your PATH", "Add its directory to PATH to start it by typing deepseek.")
	case found[0] != current:
		g.add(healthWarn, "Running from "+current+", but typing deepseek starts "+found[0], "Remove the copy you do not use, or change the order of PATH.")
	case len(found) > 1:
		g.add(healthWarn, "Installed in "+current+", and there are other copies: "+strings.Join(found[1:], ", "), "Remove the ones you do not use.")
	default:
		g.add(healthGood, "Installed in "+current, "")
	}
	return g
}

// latestVersion lee la redirección de GitHub: no descarga nada ni necesita
// una cuenta.
func latestVersion(ctx context.Context, client *http.Client) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodHead, releasesPage, nil)
	if err != nil {
		return "", err
	}
	request.Header.Set("User-Agent", "deepseek-cli")
	direct := *client
	direct.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	response, err := direct.Do(request)
	if errors.Is(err, context.DeadlineExceeded) {
		return "", errors.New("GitHub did not answer in time")
	}
	if err != nil {
		return "", err
	}
	response.Body.Close()
	_, tag, ok := strings.Cut(response.Header.Get("Location"), "/tag/v")
	if _, valid := parseVersion(tag); !ok || !valid {
		return "", errors.New("GitHub did not report a version")
	}
	return tag, nil
}

func parseVersion(text string) (parts [3]int, ok bool) {
	var rest string
	n, _ := fmt.Sscanf(text+" .", "%d.%d.%d %s", &parts[0], &parts[1], &parts[2], &rest)
	return parts, n == 4 && rest == "."
}

func compareVersions(a, b string) int {
	left, _ := parseVersion(a)
	right, _ := parseVersion(b)
	return slices.Compare(left[:], right[:])
}

func (d doctor) checkAccount(ctx context.Context) healthGroup {
	g := healthGroup{name: "DeepSeek account"}
	if d.key == "" {
		g.add(healthBad, "There is no API key", "Run deepseek to set it up, or use /login.")
		return g
	}
	source := "the saved key"
	if os.Getenv("DEEPSEEK_API_KEY") != "" {
		source = "the DEEPSEEK_API_KEY variable"
	} else if path, err := apiKeyPath(); err == nil {
		if info, err := os.Stat(path); err == nil && info.Mode().Perm()&0077 != 0 {
			g.add(healthWarn, "Other users of this computer can read your API key", "Run: chmod 600 "+shellQuote(path))
		}
	}
	funded, err := checkAPIKey(ctx, d.client, d.key)
	switch {
	case errors.Is(err, errKeyRejected):
		g.add(healthBad, "DeepSeek rejected "+source, "Use /login to change it, or update the variable if it comes from there.")
	case err != nil:
		g.add(healthBad, "Could not connect to DeepSeek: "+err.Error(), "Check your connection and try again.")
	case !funded:
		g.add(healthBad, "Connected with "+source+", but the account has no balance", "Add credit at "+topUpPage)
	default:
		g.add(healthGood, "Connected with "+source+"; the account has balance", "")
	}
	if os.Getenv("DEEPSEEK_BASE_URL") != "" {
		g.add(healthNote, "Using another server, from DEEPSEEK_BASE_URL", "")
	}
	return g
}

func (d doctor) checkSettings() healthGroup {
	g := healthGroup{name: "Settings"}
	path, err := settingsPath()
	if err != nil {
		g.add(healthBad, "Could not find the configuration directory: "+err.Error(), "")
		return g
	}
	_, err = loadSettings()
	hooks, hookErr := loadHooks()
	servers, serverErr := loadMCPConfig()
	if err == nil {
		err = errors.Join(hookErr, serverErr)
	}
	_, statErr := os.Stat(path)
	switch {
	case err != nil:
		g.add(healthBad, err.Error(), "Fix the file; the README has an example of each option.")
	case errors.Is(statErr, fs.ErrNotExist):
		g.add(healthGood, "Using the default preferences", "")
	default:
		total := 0
		for _, list := range hooks {
			total += len(list)
		}
		g.add(healthGood, fmt.Sprintf("settings.json is valid · %s · %s", countOf(total, "hook"), countOf(len(servers), "MCP server")), "")
	}
	if d.live {
		for _, s := range d.agent.mcp.servers {
			switch state := s.describe(); {
			case strings.HasPrefix(state, "failed"):
				g.add(healthBad, "MCP server "+s.name+" "+clipLines(state, 3), "Use /mcp to reconnect it.")
			case state == "connecting":
				g.add(healthNote, "MCP server "+s.name+" is still connecting", "")
			default:
				g.add(healthGood, "MCP server "+s.name+" "+state, "")
			}
		}
	}
	dir := filepath.Dir(path)
	if file, err := os.CreateTemp(dir, ".doctor-*"); err == nil {
		file.Close()
		os.Remove(file.Name())
	} else if !errors.Is(err, fs.ErrNotExist) {
		g.add(healthBad, "Cannot write in "+dir+": conversations and preferences will not be saved", "Check who owns the directory and its permissions.")
	}
	conversations, size := 0, int64(0)
	_ = filepath.WalkDir(filepath.Dir(d.store.dir), func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return nil
		}
		if info, err := entry.Info(); err == nil {
			size += info.Size()
		}
		if id, ok := strings.CutSuffix(entry.Name(), ".json"); ok && validSessionID(id) {
			conversations++
		}
		return nil
	})
	g.add(healthGood, fmt.Sprintf("%s saved, %.1f MB", countOf(conversations, "conversation"), float64(size)/(1<<20)), "")
	return g
}

func (d doctor) checkTools() healthGroup {
	g := healthGroup{name: "Programs"}
	check := func(program, use string, missing healthLevel, fix string) {
		if _, err := exec.LookPath(program); err == nil {
			g.add(healthGood, program+": "+use, "")
			return
		}
		g.add(missing, program+" is not installed: "+use, fix)
	}
	check("rg", "searches the project", healthBad, "Install ripgrep; without it the agent cannot find files.")
	check("git", "version control", healthNote, "")
	check("bash", "runs commands", healthNote, "sh is used instead.")
	check("pdftotext", "reads PDF files", healthNote, "Optional. It is part of poppler.")
	if d.sandbox {
		check("bwrap", "sandboxed commands", healthBad, "The sandbox is on, so commands will fail. Install bubblewrap or turn it off in /config.")
	} else {
		check("bwrap", "sandboxed commands", healthNote, "Optional. Install bubblewrap to use -sandbox.")
	}
	switch {
	case os.Getenv("WAYLAND_DISPLAY") != "":
		check("wl-copy", "copies text and pastes images", healthNote, "Optional. It is part of wl-clipboard.")
	case os.Getenv("DISPLAY") != "":
		check("xclip", "copies text and pastes images", healthNote, "Optional.")
	}
	return g
}

func (d doctor) checkProject() healthGroup {
	g := healthGroup{name: "Project"}
	g.add(healthGood, "Working in "+d.agent.root, "")
	if home, err := os.UserHomeDir(); err == nil {
		if home, err = filepath.EvalSymlinks(home); err == nil && insideDir(d.agent.root, home) {
			g.add(healthWarn, "This directory contains your whole home directory", "Work inside a project: use /cd <path>.")
		}
	}
	files := d.agent.memoryFiles()
	for _, file := range files {
		if info, err := os.Stat(file.path); err == nil && info.Size() > maxToolText {
			g.add(healthWarn, fmt.Sprintf("%s is too long: only %d KB of it are used", file.path, maxToolText>>10), "Shorten it. It is sent with every message.")
			continue
		}
		g.add(healthGood, fmt.Sprintf("Instructions: %s (about %d tokens per message)", file.path, len(file.text)/4), "")
	}
	if len(files) == 0 {
		g.add(healthNote, "There are no project instructions", "Optional. /init creates them in DEEPSEEK.md.")
	}
	if commands, skills := len(d.agent.commands()), len(d.agent.skills()); commands+skills > 0 {
		g.add(healthGood, countOf(commands, "custom command")+" and "+countOf(skills, "skill"), "")
	}
	return g
}

func checkTerminal() healthGroup {
	g := healthGroup{name: "Terminal"}
	name := orDefault(os.Getenv("TERM"), "unknown")
	switch lipgloss.ColorProfile() {
	case termenv.TrueColor:
		g.add(healthGood, name+", with full color", "")
	case termenv.ANSI256:
		g.add(healthGood, name+", with 256 colors", "")
	default:
		g.add(healthNote, name+", with few or no colors", "")
	}
	locale := orDefault(os.Getenv("LC_ALL"), orDefault(os.Getenv("LC_CTYPE"), os.Getenv("LANG")))
	if lower := strings.ToLower(locale); !strings.Contains(lower, "utf-8") && !strings.Contains(lower, "utf8") {
		g.add(healthWarn, "The locale is not UTF-8, so some characters may look wrong", "Set LANG to a UTF-8 locale, such as C.UTF-8.")
	}
	return g
}

type doctorMsg struct {
	report   healthReport
	canceled bool
}

func (u *ui) examine() tea.Cmd {
	ctx, tick := u.startWorking()
	u.status = "Checking your setup"
	u.screen.follow = true
	over := make(chan struct{})
	u.turnOver = over
	d := doctor{u.client, u.key, u.agent, u.store, u.agent.sandbox, true}
	return tea.Batch(tick, func() tea.Msg {
		defer close(over)
		report := d.run(ctx)
		return doctorMsg{report, ctx.Err() != nil}
	})
}

func (u *ui) showDoctor(msg doctorMsg) tea.Cmd {
	u.stopWorking()
	if msg.canceled {
		u.styled(styleWarn, "Check interrupted.")
	} else {
		u.print(func() string { return "\n" + hang("  ", msg.report.render(u.width-2), u.width) })
	}
	return u.nextQueued()
}

// runDoctorCommand permite revisar la instalación aunque la interfaz no pueda
// arrancar, por ejemplo por un error en settings.json.
func runDoctorCommand(out io.Writer) error {
	config, err := loadSettings()
	if err != nil {
		config = defaultSettings()
	}
	applyTheme(config.Theme)
	store, err := openSessionStore()
	if err != nil {
		return err
	}
	assistant, err := newAgent(store.workspace, config.Sandbox)
	if err != nil {
		return err
	}
	key, keyErr := readAPIKey()
	report := doctor{&http.Client{}, key, assistant, store, config.Sandbox, false}.run(context.Background())
	fmt.Fprintln(out, report.render(100))
	if keyErr != nil {
		return keyErr
	}
	if report.count(healthBad) > 0 {
		return errors.New("fix the problems marked with ✘")
	}
	return nil
}
