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
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"golang.org/x/term"
)

const version = "0.4.0"

func readAPIKey() (string, error) {
	if key := strings.TrimSpace(os.Getenv("DEEPSEEK_API_KEY")); key != "" {
		return key, nil
	}
	configDir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("no se encontró el directorio de configuración: %w", err)
	}
	dir := filepath.Join(configDir, "deepseek-cli")
	path := filepath.Join(dir, "api-key")
	saved, err := os.ReadFile(path)
	if err == nil {
		if key := strings.TrimSpace(string(saved)); key != "" {
			return key, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("no se pudo leer la clave guardada: %w", err)
	}

	terminal, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return "", errors.New("abre una terminal para escribir tu clave de DeepSeek, o define DEEPSEEK_API_KEY")
	}
	defer terminal.Close()
	fmt.Fprint(terminal, "Clave de la API de DeepSeek (no se mostrará): ")
	input, err := term.ReadPassword(int(terminal.Fd()))
	fmt.Fprintln(terminal)
	if err != nil {
		return "", fmt.Errorf("no se pudo leer la clave: %w", err)
	}
	key := strings.TrimSpace(string(input))
	if key == "" {
		return "", errors.New("la clave está vacía")
	}
	if err := writePrivateFile(dir, path, []byte(key+"\n")); err != nil {
		return "", fmt.Errorf("no se pudo guardar la clave: %w", err)
	}
	return key, nil
}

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
	config, err := loadSettings()
	if err != nil {
		return err
	}
	model := flag.String("model", config.Model, "modelo de DeepSeek")
	modeName := flag.String("mode", config.Mode, "permisos: "+strings.Join(modeNames[:], ", "))
	sandbox := flag.Bool("sandbox", config.Sandbox, "ejecuta los comandos con Bubblewrap, sin red")
	effort := flag.String("effort", config.Effort, "razonamiento: "+strings.Join(effortLevels, ", "))
	var resumeLast, chooseSession bool
	flag.BoolVar(&resumeLast, "continue", false, "retoma la última conversación de este directorio")
	flag.BoolVar(&resumeLast, "c", false, "igual que -continue")
	flag.BoolVar(&chooseSession, "resume", false, "elige qué conversación retomar")
	flag.BoolVar(&chooseSession, "r", false, "igual que -resume")
	showVersion := flag.Bool("version", false, "muestra la versión")
	flag.Bool("agent", false, "sin efecto: el agente ya es el modo predeterminado")
	flag.Usage = func() {
		fmt.Fprintln(flag.CommandLine.Output(), "Uso: deepseek [opciones] [consulta]")
		fmt.Fprintln(flag.CommandLine.Output(), "Sin consulta abre la interfaz interactiva. También acepta texto por una tubería.")
		flag.PrintDefaults()
	}
	flag.Parse()
	if *showVersion {
		fmt.Println("deepseek", version)
		return nil
	}
	mode, err := parseMode(*modeName)
	if err != nil {
		return err
	}
	if !slices.Contains(effortLevels, *effort) {
		return fmt.Errorf("nivel de razonamiento desconocido %q; usa %s", *effort, strings.Join(effortLevels, ", "))
	}
	if resumeLast && chooseSession {
		return errors.New("usa -continue o -resume, no los dos")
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
	if !interactive && prompt == "" {
		return errors.New("escribe una consulta o pasa texto por la entrada estándar")
	}
	if !interactive && chooseSession {
		return errors.New("-resume abre un menú; con una consulta usa -continue")
	}
	if interactive && !term.IsTerminal(int(os.Stdout.Fd())) {
		return errors.New("la interfaz necesita una terminal; indica una consulta para usar tuberías")
	}

	key, err := readAPIKey()
	if err != nil {
		return err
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
	defer assistant.jobs.stopAll()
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
		question := message{Role: "user", Content: prompt}
		if !resumeLast {
			_, err := assistant.respond(ctx, client, chatEndpoint(), key, *model, []message{question})
			return err
		}
		session, err := store.load(last.id)
		if err != nil {
			return err
		}
		assistant.attach(store, &session, prompt)
		history, err := assistant.respond(ctx, client, chatEndpoint(), key, *model, append(session.Messages, question))
		session.Messages, session.Pending = history, err != nil && !errors.Is(err, errRejected)
		return errors.Join(err, store.save(&session))
	}

	ui := newUI(assistant, store, client, key, *model, config, lipgloss.HasDarkBackground())
	switch {
	case resumeLast:
		if err := ui.resume(last); err != nil {
			return err
		}
	case chooseSession:
		ui.showConversation()
		ui.openSessions()
	}
	program := tea.NewProgram(ui, tea.WithAltScreen(), tea.WithMouseCellMotion())
	ui.send = program.Send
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
		fmt.Println("Conversación guardada. Para retomarla: deepseek --continue")
	}
	return err
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
