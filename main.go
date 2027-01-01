package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"golang.org/x/term"
)

const version = "0.12.0"

func writePrivateFile(dir, path string, data []byte) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".deepseek-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

func run() error {
	if handled, err := runCommand(os.Args[1:], os.Stdout); handled {
		return err
	}
	config, err := loadSettings()
	if err != nil {
		return err
	}
	hooks, err := loadHooks()
	if err != nil {
		return err
	}
	servers, err := loadMCPConfig()
	if err != nil {
		return err
	}
	providerName := flag.String("provider", config.Provider, "who runs the model: deepseek, kimi, qwen, ollama or custom")
	model := flag.String("model", "", "model to use")
	modeName := flag.String("mode", config.Mode, "permissions: "+strings.Join(modeNames[:], ", ")+"; with a prompt or a pipe it starts in normal unless you choose another")
	sandbox := flag.Bool("sandbox", config.Sandbox, "run commands with Bubblewrap, without network access")
	effort := flag.String("effort", config.Effort, "reasoning effort: "+strings.Join(effortLevels, ", "))
	var resumeLast, chooseSession bool
	flag.BoolVar(&resumeLast, "continue", false, "resume the latest conversation in this directory")
	flag.BoolVar(&resumeLast, "c", false, "same as -continue")
	flag.BoolVar(&chooseSession, "resume", false, "choose a conversation to resume")
	flag.BoolVar(&chooseSession, "r", false, "same as -resume")
	showVersion := flag.Bool("version", false, "show the version")
	flag.Bool("agent", false, "no effect: the agent is already the default")
	flag.Usage = func() {
		fmt.Fprintln(flag.CommandLine.Output(), "Usage: deepseek [options] [prompt]")
		fmt.Fprintln(flag.CommandLine.Output(), "Without a prompt it opens the interactive interface. It also accepts piped text.")
		fmt.Fprintln(flag.CommandLine.Output(), "To connect external tools: deepseek mcp add|list|remove")
		fmt.Fprintln(flag.CommandLine.Output(), "To check your setup: deepseek doctor")
		flag.PrintDefaults()
	}
	flag.Parse()
	if *showVersion {
		fmt.Println("deepseek", version)
		return nil
	}
	if _, err := parseMode(*modeName); err != nil {
		return err
	}
	if !slices.Contains(effortLevels, *effort) {
		return fmt.Errorf("unknown reasoning effort %q; use %s", *effort, strings.Join(effortLevels, ", "))
	}
	if resumeLast && chooseSession {
		return errors.New("use -continue or -resume, not both")
	}
	stdinTTY := term.IsTerminal(int(os.Stdin.Fd()))
	prompt := strings.Join(flag.Args(), " ")
	if !stdinTTY {
		input, err := io.ReadAll(os.Stdin)
		if err != nil {
			return err
		}
		prompt = strings.TrimSpace(prompt + "\n\n" + string(input))
	}
	interactive := stdinTTY && prompt == ""
	modeChosen := false
	flag.Visit(func(f *flag.Flag) { modeChosen = modeChosen || f.Name == "mode" })
	mode, err := config.startMode(*modeName, modeChosen, interactive)
	if err != nil {
		return err
	}
	if !interactive && prompt == "" {
		return errors.New("provide a prompt or pipe text into standard input")
	}
	if !interactive && chooseSession {
		return errors.New("-resume opens a menu; use -continue with a prompt")
	}
	if interactive && !term.IsTerminal(int(os.Stdout.Fd())) {
		return errors.New("the interface needs a terminal; provide a prompt to use pipes")
	}

	service, err := findProvider(*providerName)
	if err != nil {
		return err
	}
	api, err := service.connect(config)
	if err != nil {
		return err
	}
	if *model == "" {
		*model = config.modelFor(service)
	}
	if !interactive {
		if !api.ready() && service.id == "deepseek" {
			return errNoKey
		}
		if !api.ready() {
			return fmt.Errorf("%s is not set up yet. Run deepseek -provider %s without a prompt to do it", service.name, service.id)
		}
		if *model == "" {
			return fmt.Errorf("choose a model for %s with -model", service.name)
		}
	}
	store, err := openSessionStore()
	if err != nil {
		return err
	}
	assistant, err := newAgent(store.workspace, *sandbox)
	if err != nil {
		return err
	}
	assistant.perms.setMode(mode)
	assistant.effort, assistant.language = *effort, config.Language
	assistant.hooks = hooks
	defer assistant.jobs.stopAll()
	assistant.mcp = newMCPHub(servers)
	defer assistant.mcp.close()
	var last sessionEntry
	if resumeLast {
		if last, err = store.latest(); err != nil {
			return err
		}
	}
	client := &http.Client{Timeout: 30 * time.Minute}

	if !interactive {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		front := &plainFrontend{}
		if tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0); err == nil {
			defer tty.Close()
			front.tty = tty
		}
		assistant.front = front
		assistant.mcp.start(func(s *mcpServer) {
			if text := s.describe(); strings.HasPrefix(text, "failed") {
				front.notice("MCP server " + s.name + " " + text)
			}
		})
		question := message{Role: "user", Content: prompt}
		if !resumeLast {
			_, err := assistant.respond(ctx, client, api, *model, []message{question})
			return err
		}
		session, err := store.load(last.id)
		if err != nil {
			return err
		}
		assistant.attach(store, &session, prompt)
		history, err := assistant.respond(ctx, client, api, *model, append(session.Messages, question))
		session.Messages, session.Pending = history, err != nil && !errors.Is(err, errRejected)
		return errors.Join(err, store.save(&session))
	}

	ui := newUI(assistant, store, client, api, *model, config, lipgloss.HasDarkBackground())
	if !api.ready() || *model == "" {
		ui.setup = newSetup(config, api)
	}
	switch {
	case resumeLast:
		if err := ui.resume(last); err != nil {
			return err
		}
	case chooseSession:
		ui.showConversation()
		ui.openSessions()
	}
	program := tea.NewProgram(ui, tea.WithAltScreen(), tea.WithMouseCellMotion(), tea.WithReportFocus())
	ui.send = program.Send
	assistant.mcp.start(func(s *mcpServer) { program.Send(mcpMsg{s}) })
	// Si se cierra la ventana, hay que salir por la vía normal para detener
	// las tareas en segundo plano.
	hangup := make(chan os.Signal, 1)
	signal.Notify(hangup, syscall.SIGHUP)
	go func() {
		<-hangup
		program.Quit()
	}()
	_, err = program.Run()
	ui.shutdown()
	if err == nil && ui.session.ID != "" {
		resume := "deepseek --continue"
		if dir := ui.agent.root; dir != store.workspace {
			resume = "cd " + shellQuote(dir) + " && " + resume
		}
		fmt.Println("Conversation saved. To resume it: " + resume)
	}
	return err
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
