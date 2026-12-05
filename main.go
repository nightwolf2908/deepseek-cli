package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"
)

const endpoint = "https://api.deepseek.com/chat/completions"

func readAPIKey() (string, error) {
	configDir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("could not locate the configuration directory: %w", err)
	}
	dir := filepath.Join(configDir, "deepseek-cli")
	path := filepath.Join(dir, "api-key")
	saved, err := os.ReadFile(path)
	if err == nil {
		key := strings.TrimSpace(string(saved))
		if key != "" {
			return key, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("could not read the saved API key: %w", err)
	}

	terminal, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return "", errors.New("open a terminal to enter your DeepSeek API key")
	}
	defer terminal.Close()

	fmt.Fprint(terminal, "DeepSeek API key: ")
	input, err := bufio.NewReader(terminal).ReadString('\n')
	if err != nil {
		return "", fmt.Errorf("could not read the DeepSeek API key: %w", err)
	}
	key := strings.TrimSpace(input)
	if key == "" {
		return "", errors.New("the DeepSeek API key is empty")
	}
	if err := writePrivateFile(dir, path, []byte(key+"\n")); err != nil {
		return "", fmt.Errorf("could not save the DeepSeek API key: %w", err)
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

type message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	Image      string     `json:"image,omitempty"`
	ToolCalls  []toolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

type apiHTTPError struct {
	status int
	detail string
}

func (e *apiHTTPError) Error() string {
	return fmt.Sprintf("DeepSeek HTTP %d: %s", e.status, e.detail)
}

type apiError struct {
	Message string `json:"message"`
}

func complete(ctx context.Context, client *http.Client, url, key, model string, history []message, output io.Writer) (string, error) {
	res, err := requestCompletion(ctx, client, url, key, "text/event-stream", struct {
		Model    string              `json:"model"`
		Messages []completionMessage `json:"messages"`
		Stream   bool                `json:"stream"`
	}{model, completionMessages(model, history), true})
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	return readStream(res.Body, output)
}

func requestCompletion(ctx context.Context, client *http.Client, url, key, accept string, payload any) (*http.Response, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", accept)

	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		defer res.Body.Close()
		var failure struct {
			Error apiError `json:"error"`
		}
		if json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&failure) == nil && failure.Error.Message != "" {
			return nil, &apiHTTPError{res.StatusCode, failure.Error.Message}
		}
		return nil, &apiHTTPError{res.StatusCode, http.StatusText(res.StatusCode)}
	}
	return res, nil
}

func readStream(input io.Reader, output io.Writer) (string, error) {
	var answer strings.Builder
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 64<<10), 8<<20)
	for scanner.Scan() {
		data, ok := strings.CutPrefix(scanner.Text(), "data:")
		if !ok {
			continue
		}
		data = strings.TrimSpace(data)
		if data == "[DONE]" {
			if answer.Len() == 0 {
				return "", errors.New("DeepSeek finished without a text response")
			}
			return answer.String(), nil
		}
		var chunk struct {
			Error   *apiError `json:"error"`
			Choices []struct {
				Delta struct {
					Content string `json:"content"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			return "", fmt.Errorf("invalid response from DeepSeek: %w", err)
		}
		if chunk.Error != nil {
			return "", errors.New(chunk.Error.Message)
		}
		if len(chunk.Choices) > 0 {
			content := chunk.Choices[0].Delta.Content
			if _, err := io.WriteString(output, content); err != nil {
				return "", err
			}
			answer.WriteString(content)
		}
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}
	return "", io.ErrUnexpectedEOF
}

const welcomeArt = "        .\n" +
	"       \":\"\n" +
	"    ___ : ___     |\"\\/\"|\n" +
	"  ,'         `.    \\  /\n" +
	"\n" +
	"  |  o        \\___/  |\n" +
	"~^~^~^~^~^~^~^~^~^~^~^~^~\n"

func run(ctx context.Context) error {
	agentMode := flag.Bool("agent", false, "start in agent mode with automatic edits and standard checks")
	model := flag.String("model", "deepseek-flash", "DeepSeek model")
	flag.Usage = func() {
		fmt.Fprintln(flag.CommandLine.Output(), "Usage: deepseek [-agent] [-model MODEL] [prompt]")
		fmt.Fprintln(flag.CommandLine.Output(), "Without a prompt, opens an interactive chat. Piped input is used as the prompt or context.")
		flag.PrintDefaults()
	}
	flag.Parse()

	inputInfo, err := os.Stdin.Stat()
	if err != nil {
		return err
	}
	interactive := flag.NArg() == 0 && inputInfo.Mode()&os.ModeCharDevice != 0
	terminalUI := interactive && keyboardAvailable(os.Stdin, os.Stdout)
	key, err := readAPIKey()
	if err != nil {
		return err
	}
	store, err := openSessionStore()
	if err != nil {
		return err
	}
	activeStore := store
	workspace := store.workspace
	var screen io.Writer = os.Stdout
	var notices io.Writer = os.Stderr
	var transcript *terminalTranscript
	if terminalUI {
		fmt.Print("\x1b[?1049h\x1b[2J\x1b[H")
		defer fmt.Print("\x1b[0m\x1b[?25h\x1b[?1049l")
		transcript = &terminalTranscript{output: os.Stdout}
		screen, notices = transcript, transcript
	}
	client := &http.Client{Timeout: 10 * time.Minute}
	var input *lineInput
	var keyboard *terminalKeyboard
	var agent *workspaceAgent
	closeAgent := func() {
		if agent != nil {
			agent.root.Close()
			agent = nil
		}
	}
	stopAgent := func() {
		closeAgent()
		fmt.Fprintln(notices, "Chat mode.")
	}
	startAgent := func(announce bool) error {
		if agent != nil {
			return nil
		}
		opened, err := openWorkspaceAgent(workspace, input, os.Stderr)
		if err != nil {
			return err
		}
		opened.keyboard = keyboard
		agent = opened
		if announce {
			fmt.Fprintf(notices, "Agent workspace: %q. Tool results are sent to DeepSeek.\n", workspace)
		}
		return nil
	}
	if *agentMode {
		if err := startAgent(!terminalUI); err != nil {
			return err
		}
	}
	defer closeAgent()

	send := func(ctx context.Context, history []message) ([]message, error) {
		var output io.Writer = os.Stdout
		if terminalUI {
			rich := &terminalAnswer{output: screen}
			defer rich.finish()
			output = rich
		}
		if agent != nil {
			info, _ := os.Stderr.Stat()
			agent.activity = &workingDisplay{output: os.Stderr, animate: info != nil && info.Mode()&os.ModeCharDevice != 0}
			if terminalUI {
				fmt.Fprintln(screen)
			}
			agent.activity.describe("Preparing the response")
			agent.activity.start()
			defer agent.activity.stop()
			return agent.respond(ctx, client, endpoint, key, *model, history, output)
		}
		chatHistory := []message{{Role: "system", Content: responseLanguage}}
		for _, entry := range history {
			if entry.Role != "tool" && entry.Content != "" {
				chatHistory = append(chatHistory, message{Role: entry.Role, Content: entry.Content, Image: entry.Image})
			}
		}
		answer, err := complete(ctx, client, endpoint, key, *model, chatHistory, output)
		fmt.Fprintln(output)
		return append(history, message{Role: "assistant", Content: answer}), err
	}

	prompt := strings.Join(flag.Args(), " ")
	if inputInfo.Mode()&os.ModeCharDevice == 0 {
		input, err := io.ReadAll(os.Stdin)
		if err != nil {
			return err
		}
		prompt += "\n\n" + string(input)
	}
	if !interactive {
		prompt = strings.TrimSpace(prompt)
		if prompt == "" {
			return errors.New("provide a prompt or pipe text into standard input")
		}
		if agent != nil && inputInfo.Mode()&os.ModeCharDevice == 0 {
			terminal, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
			if err != nil {
				agent.confirmInput = nil
			} else {
				defer terminal.Close()
				agent.confirmInput = scanInput(ctx, terminal)
				agent.confirmOutput = terminal
			}
		}
		if agent != nil && inputInfo.Mode()&os.ModeCharDevice != 0 {
			agent.confirmInput = scanInput(ctx, os.Stdin)
		}
		_, err := send(ctx, []message{{Role: "user", Content: prompt}})
		return err
	}

	if terminalUI {
		keyboard = newTerminalKeyboard(ctx, os.Stdin, os.Stdout)
		keyboard.transcript = transcript
		keyboard.acceptsImages = func() bool { return supportsImages(*model) }
	} else {
		input = scanInput(ctx, os.Stdin)
	}
	if agent != nil {
		agent.confirmInput = input
		agent.keyboard = keyboard
	}
	mode := func() string {
		if agent != nil {
			return "Agent"
		}
		return "Chat"
	}
	if terminalUI {
		fmt.Fprintf(screen, "\x1b[48;5;24m\x1b[97;1m  DeepSeek  ·  %s mode  ·  %s\x1b[K\x1b[0m\n\n", mode(), terminalText(*model))
		fmt.Fprintf(screen, "\x1b[96m%s\x1b[0m\n", welcomeArt)
		fmt.Fprintln(screen, "Type / for commands · Mouse wheel or PgUp/PgDn to scroll.")
		if agent != nil {
			fmt.Fprintf(screen, "Agent workspace: %q. Tool results are sent to DeepSeek.\n", workspace)
		}
	} else {
		fmt.Fprintf(screen, "DeepSeek · %s mode · %s\nConversations are saved locally. Type /help for commands.\n", mode(), *model)
	}
	var session savedSession
	newSession := func() error {
		wasAgent := agent != nil
		changedDirectory := workspace != store.workspace
		closeAgent()
		session = savedSession{}
		activeStore, workspace = store, store.workspace
		if wasAgent {
			return startAgent(changedDirectory)
		}
		return nil
	}
	resume := func(entry sessionEntry) error {
		saved, err := entry.store.load(entry.id)
		if err != nil {
			return err
		}
		closeAgent()
		session, activeStore, workspace = saved, entry.store, saved.Workspace
		fmt.Fprintf(screen, "Resumed: %s\n", shortSessionTitle(session.Title))
		if saved.Agent {
			if err := startAgent(true); err != nil {
				fmt.Fprintf(notices, "Resumed in Chat mode: %v\n", err)
			}
		}
		if session.Pending && workspace != "" {
			fmt.Fprintln(screen, "An agent turn is unfinished. Use /continue or give new instructions.")
		}
		return nil
	}
	for {
		promptLabel := fmt.Sprintf("[%s] You> ", mode())
		var line inputLine
		var ok bool
		if keyboard != nil {
			fmt.Fprintln(screen)
			line, ok = keyboard.readLine(ctx, promptLabel, true)
		} else {
			fmt.Fprint(screen, "\n"+promptLabel)
			line, ok = input.next(ctx)
		}
		if !ok || line.err != nil {
			fmt.Fprintln(screen)
			return line.err
		}
		if transcript != nil {
			if line.image != "" {
				promptLabel += "{image} "
			}
			fmt.Fprintf(&transcript.history, "\x1b[96;1m%s\x1b[0m%s\n", promptLabel, terminalText(line.text))
		}
		prompt := strings.TrimSpace(line.text)
		command, _, _ := strings.Cut(prompt, " ")
		if line.image != "" {
			command = "\x00"
			if prompt == "" {
				prompt = "Describe esta imagen."
			}
		}
		switch command {
		case "":
			continue
		case "/exit":
			return nil
		case "/help":
			fmt.Fprintf(screen, "\nCurrent mode: %s\n\n", mode())
			fmt.Fprintln(screen, "Chat   Answers your messages. It cannot run commands, access your files, or take actions on your computer.")
			fmt.Fprintln(screen, "Agent  Can read and edit the current project, run sandboxed commands, and search the web.")
			fmt.Fprintln(screen)
			for _, option := range slashCommands {
				fmt.Fprintf(screen, "%-14s%s\n", option.usage, option.description)
			}
			fmt.Fprintln(screen, "Type / to open the command menu. Use ↑/↓ and Enter to select.")
			fmt.Fprintln(screen, "←/→           Move within the prompt. Backspace and Delete edit at the cursor.")
			fmt.Fprintln(screen, "Mouse         Select text, then use your terminal's copy shortcut.")
			fmt.Fprintln(screen, "Ctrl+V        Attach a clipboard image with deepseek-flash.")
			fmt.Fprintln(screen, "Ctrl+C        Stop the current turn and return to the prompt")
			continue
		case "/agent":
			if err := startAgent(true); err != nil {
				fmt.Fprintln(notices, err)
			}
			continue
		case "/chat":
			stopAgent()
			continue
		case "/model":
			selected, err := selectModel(os.Stdin, os.Stdout, *model)
			if err != nil {
				fmt.Fprintln(notices, err)
			} else if selected != "" {
				*model = selected
				fmt.Fprintf(screen, "Model: %s\n", *model)
			}
			continue

		case "/sessions":
			selected, err := store.browseSessions(os.Stdin, os.Stdout, func(entry sessionEntry) {
				if entry.id == session.ID && entry.store.dir == activeStore.dir {
					if err := newSession(); err != nil {
						fmt.Fprintln(notices, err)
					}
				}
			})
			if err == nil && selected != nil {
				err = resume(*selected)
			}
			if err != nil {
				fmt.Fprintln(notices, err)
			}
			continue
		case "/continue":
			if !session.Pending {
				fmt.Fprintln(screen, "There is no unfinished agent turn in this session.")
				continue
			}
			if err := startAgent(true); err != nil {
				fmt.Fprintln(notices, err)
				continue
			}
			prompt = "Continue the unfinished task from the saved progress. Inspect the current state before retrying any operation whose outcome is unknown."
		case "/new":
			if err := newSession(); err != nil {
				fmt.Fprintln(notices, err)
			}
			fmt.Fprintln(screen, "New conversation.")
			continue
		default:
			if strings.HasPrefix(command, "/") && !strings.Contains(command[1:], "/") {
				fmt.Fprintln(screen, "Unknown command. Type /help for commands.")
				continue
			}
		}

		turn, stop := signal.NotifyContext(ctx, os.Interrupt)
		if terminalUI {
			if agent == nil {
				fmt.Fprint(screen, "\x1b[96;1mDeepSeek\x1b[0m\n")
			}
		} else if agent == nil {
			fmt.Fprint(screen, "DeepSeek> ")
		}
		pending := append(session.Messages, message{Role: "user", Content: prompt, Image: line.image})
		if agent != nil {
			agent.memory = &session.Memory
			agent.checkpoint = func(history []message) error {
				session.Messages, session.Agent, session.Pending = history, true, true
				return activeStore.save(&session)
			}
		}
		updated, err := send(turn, pending)
		canceled := turn.Err() != nil
		stop()
		if canceled {
			fmt.Fprintln(notices, "\nTurn stopped. You can give new instructions now.")
			if agent == nil {
				continue
			}
		} else if err != nil {
			fmt.Fprintln(notices, err)
			if agent == nil {
				continue
			}
		}
		session.Messages = updated
		session.Agent = agent != nil
		session.Pending = agent != nil && (canceled || err != nil)
		if session.Pending {
			fmt.Fprintln(notices, "Use /continue to pick up this agent turn.")
		}
		if err := activeStore.save(&session); err != nil {
			fmt.Fprintln(notices, err)
		}
	}
}

type inputLine struct {
	text  string
	image string
	err   error
}

// Request a line only when the caller needs it so terminal menus can read
// single keypresses without competing with a background terminal read.
type lineInput struct {
	requests chan struct{}
	lines    chan inputLine
	pending  bool
}

func (in *lineInput) next(ctx context.Context) (inputLine, bool) {
	if !in.pending {
		select {
		case <-ctx.Done():
			return inputLine{err: ctx.Err()}, false
		case in.requests <- struct{}{}:
			in.pending = true
		}
	}
	select {
	case <-ctx.Done():
		return inputLine{err: ctx.Err()}, false
	case line, ok := <-in.lines:
		in.pending = false
		return line, ok
	}
}

func scanInput(ctx context.Context, reader io.Reader) *lineInput {
	in := &lineInput{requests: make(chan struct{}, 1), lines: make(chan inputLine)}
	go func() {
		defer close(in.lines)
		scanner := bufio.NewScanner(reader)
		scanner.Buffer(make([]byte, 64<<10), 8<<20)
		for {
			select {
			case <-ctx.Done():
				return
			case <-in.requests:
			}
			if !scanner.Scan() {
				if err := scanner.Err(); err != nil {
					select {
					case <-ctx.Done():
					case in.lines <- inputLine{err: err}:
					}
				}
				return
			}
			select {
			case <-ctx.Done():
				return
			case in.lines <- inputLine{text: scanner.Text()}:
			}
		}
	}()
	return in
}

func main() {
	if err := run(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
