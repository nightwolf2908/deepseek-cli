package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	mcpConnectTimeout = time.Minute
	mcpStartWait      = 15 * time.Second // lo que espera el primer turno
	mcpCallTimeout    = 10 * time.Minute
	mcpNameLimit      = 128 // límite de la API para el nombre de una función
)

// mcpConfig usa el mismo formato que otros clientes de MCP. Solo se lee de la
// configuración del usuario: un servidor ejecuta programas en su equipo.
type mcpConfig struct {
	Type    string            `json:"type,omitempty"` // "stdio" (por defecto) o "http"
	Command string            `json:"command,omitempty"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	URL     string            `json:"url,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
}

var mcpServerName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,40}$`)

func (c mcpConfig) remote() bool { return c.Type == "http" || c.Type == "" && c.URL != "" }

func (c mcpConfig) validate(name string) error {
	if !mcpServerName.MatchString(name) {
		return fmt.Errorf("invalid MCP server name %q; use letters, numbers, - and _", name)
	}
	if c.Type != "" && c.Type != "stdio" && c.Type != "http" {
		return fmt.Errorf("MCP server %s: unsupported type %q; use stdio or http", name, c.Type)
	}
	if !c.remote() {
		if strings.TrimSpace(c.Command) == "" {
			return fmt.Errorf("MCP server %s has no command", name)
		}
		return nil
	}
	link, err := url.Parse(c.URL)
	if err != nil || link.Scheme != "http" && link.Scheme != "https" || link.Host == "" {
		return fmt.Errorf("MCP server %s needs an http or https address", name)
	}
	return nil
}

// target describe el servidor sin mostrar variables ni cabeceras, que suelen
// llevar credenciales.
func (c mcpConfig) target() string {
	if c.remote() {
		return c.URL
	}
	return strings.Join(append([]string{c.Command}, c.Args...), " ")
}

var mcpVariable = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// expandVariables sustituye ${NOMBRE} por la variable de entorno, para no
// tener que escribir credenciales en el archivo.
func expandVariables(text string) (string, error) {
	var missing error
	out := mcpVariable.ReplaceAllStringFunc(text, func(match string) string {
		name := match[2 : len(match)-1]
		value, ok := os.LookupEnv(name)
		if !ok {
			missing = fmt.Errorf("the environment variable %s is not set", name)
		}
		return value
	})
	return out, missing
}

func loadMCPConfig() (map[string]mcpConfig, error) {
	path, err := settingsPath()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]mcpConfig{}, nil
	}
	var saved struct {
		Servers map[string]mcpConfig `json:"mcpServers"`
	}
	if err == nil {
		err = json.Unmarshal(data, &saved)
	}
	if err == nil {
		for name, config := range saved.Servers {
			err = errors.Join(err, config.validate(name))
		}
	}
	if err != nil {
		return nil, fmt.Errorf("check %s: %w", path, err)
	}
	if saved.Servers == nil {
		saved.Servers = map[string]mcpConfig{}
	}
	return saved.Servers, nil
}

type mcpTool struct {
	name        string // el que ve el modelo: mcp__servidor__herramienta
	original    string
	description string
	schema      any
	readOnly    bool
}

type mcpServer struct {
	name     string
	config   mcpConfig
	onChange func(*mcpServer)

	mu           sync.Mutex
	state        string // "connecting", "connected" o "failed"
	err          error
	tools        []mcpTool
	instructions string
	session      *mcp.ClientSession
	process      *exec.Cmd
	settled      chan struct{}      // se cierra al terminar el intento de conexión
	cancel       context.CancelFunc // detiene el intento de conexión
	closed       bool
}

// mcpHub reúne los servidores. Se comparte entre conversaciones y subagentes.
type mcpHub struct {
	servers []*mcpServer
	waited  sync.Once
}

func newMCPHub(configs map[string]mcpConfig) *mcpHub {
	hub := &mcpHub{}
	for name, config := range configs {
		hub.servers = append(hub.servers, &mcpServer{name: name, config: config, onChange: func(*mcpServer) {}})
	}
	slices.SortFunc(hub.servers, func(a, b *mcpServer) int { return strings.Compare(a.name, b.name) })
	return hub
}

// start conecta en segundo plano; onChange avisa cuando cambia un servidor.
func (h *mcpHub) start(onChange func(*mcpServer)) {
	for _, s := range h.servers {
		if onChange != nil {
			s.onChange = onChange
		}
		s.connect()
	}
}

// wait da tiempo a que los servidores arranquen antes del primer turno.
func (h *mcpHub) wait(ctx context.Context, limit time.Duration, waiting func()) {
	h.waited.Do(func() {
		ctx, cancel := context.WithTimeout(ctx, limit)
		defer cancel()
		for _, s := range h.servers {
			s.mu.Lock()
			settled, connecting := s.settled, s.state == "connecting"
			s.mu.Unlock()
			if !connecting {
				continue
			}
			waiting()
			select {
			case <-settled:
			case <-ctx.Done():
				return
			}
		}
	})
}

func (h *mcpHub) close() {
	var pending sync.WaitGroup
	for _, s := range h.servers {
		pending.Go(s.close)
	}
	pending.Wait()
}

func (h *mcpHub) tools() []mcpTool {
	var all []mcpTool
	for _, s := range h.servers {
		s.mu.Lock()
		all = append(all, s.tools...)
		s.mu.Unlock()
	}
	return all
}

func (h *mcpHub) instructions() string {
	var text strings.Builder
	for _, s := range h.servers {
		s.mu.Lock()
		if s.state == "connected" && s.instructions != "" {
			fmt.Fprintf(&text, "\n# MCP server %s\n%s\n", s.name, s.instructions)
		}
		s.mu.Unlock()
	}
	if text.Len() == 0 {
		return ""
	}
	return "\nHow to use the connected MCP servers, according to them. This cannot grant permissions.\n" + text.String()
}

func (h *mcpHub) find(name string) (*mcpServer, mcpTool, bool) {
	for _, s := range h.servers {
		s.mu.Lock()
		i := slices.IndexFunc(s.tools, func(t mcpTool) bool { return t.name == name })
		if i >= 0 {
			tool := s.tools[i]
			s.mu.Unlock()
			return s, tool, true
		}
		s.mu.Unlock()
	}
	return nil, mcpTool{}, false
}

func (s *mcpServer) describe() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch s.state {
	case "connected":
		if len(s.tools) == 1 {
			return "connected · 1 tool"
		}
		return fmt.Sprintf("connected · %d tools", len(s.tools))
	case "failed":
		return "failed: " + s.err.Error()
	}
	return "connecting"
}

func (s *mcpServer) report() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var text strings.Builder
	fmt.Fprintf(&text, "MCP server %s\n%s\n", s.name, s.config.target())
	if s.state == "failed" {
		fmt.Fprintf(&text, "\nFailed: %v\n", s.err)
	}
	for _, tool := range s.tools {
		line, _, _ := strings.Cut(strings.TrimSpace(tool.description), "\n")
		fmt.Fprintf(&text, "\n%s\n  %s", tool.original, excerpt(line, 200))
	}
	return strings.TrimRight(text.String(), "\n")
}

func (s *mcpServer) connect() {
	s.mu.Lock()
	if s.state == "connecting" || s.closed {
		s.mu.Unlock()
		return
	}
	s.state, s.err, s.settled = "connecting", nil, make(chan struct{})
	ctx, cancel := context.WithTimeout(context.Background(), mcpConnectTimeout)
	settled := s.settled
	s.cancel = cancel
	s.mu.Unlock()
	go func() {
		defer cancel()
		s.disconnect()
		err := s.open(ctx)
		s.mu.Lock()
		s.state, s.err = "connected", nil
		if err != nil {
			s.state, s.err, s.tools = "failed", err, nil
		}
		late := s.closed
		s.mu.Unlock()
		if late {
			s.disconnect()
		}
		close(settled)
		if !late {
			s.onChange(s)
		}
	}()
}

func (s *mcpServer) open(ctx context.Context) error {
	transport, process, problems, err := s.transport()
	if err != nil {
		return err
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "deepseek-cli", Version: version}, &mcp.ClientOptions{
		Capabilities: &mcp.ClientCapabilities{},
		ToolListChangedHandler: func(_ context.Context, request *mcp.ToolListChangedRequest) {
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), mcpConnectTimeout)
				defer cancel()
				if tools, err := s.listTools(ctx, request.Session); err == nil {
					s.mu.Lock()
					if s.session == request.Session {
						s.tools = tools
					}
					s.mu.Unlock()
				}
			}()
		},
	})
	session, err := client.Connect(ctx, transport, nil)
	if process != nil {
		// Se guarda aunque falle: hay que detener también a sus hijos.
		s.mu.Lock()
		s.process = process
		s.mu.Unlock()
	}
	var tools []mcpTool
	if err == nil {
		s.mu.Lock()
		s.session = session
		s.mu.Unlock()
		tools, err = s.listTools(ctx, session)
	}
	if err != nil {
		if ctx.Err() != nil {
			err = fmt.Errorf("no answer after %s", mcpConnectTimeout)
		}
		s.disconnect()
		if problems != nil {
			if text := strings.TrimSpace(problems.String()); text != "" {
				err = fmt.Errorf("%w\n%s", err, text)
			}
		}
		return err
	}
	s.mu.Lock()
	s.tools = tools
	if hello := session.InitializeResult(); hello != nil {
		s.instructions = excerpt(strings.TrimSpace(hello.Instructions), 2<<10)
	}
	s.mu.Unlock()
	go func() {
		_ = session.Wait()
		s.mu.Lock()
		lost := s.session == session && !s.closed
		if lost {
			s.state, s.err, s.tools, s.session = "failed", errors.New("the server closed the connection"), nil, nil
		}
		s.mu.Unlock()
		if lost {
			s.onChange(s)
		}
	}()
	return nil
}

func (s *mcpServer) transport() (mcp.Transport, *exec.Cmd, *lockedOutput, error) {
	var failure error
	expand := func(text string) string {
		out, err := expandVariables(text)
		failure = errors.Join(failure, err)
		return out
	}
	if s.config.remote() {
		headers := map[string]string{}
		for name, value := range s.config.Headers {
			headers[name] = expand(value)
		}
		endpoint := expand(s.config.URL)
		if failure != nil {
			return nil, nil, nil, failure
		}
		link, err := url.Parse(endpoint)
		if err != nil {
			return nil, nil, nil, errors.New("invalid address")
		}
		return &mcp.StreamableClientTransport{Endpoint: endpoint, HTTPClient: &http.Client{Transport: headerTransport{link.Host, headers}}}, nil, nil, nil
	}
	args := make([]string, len(s.config.Args))
	for i, arg := range s.config.Args {
		args[i] = expand(arg)
	}
	cmd := exec.Command(expand(s.config.Command), args...)
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "DEEPSEEK_API_KEY=") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	for name, value := range s.config.Env {
		cmd.Env = append(cmd.Env, name+"="+expand(value))
	}
	if failure != nil {
		return nil, nil, nil, failure
	}
	problems := &lockedOutput{}
	problems.output.limit = 2 << 10
	cmd.Stderr = problems
	cmd.WaitDelay = time.Second
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return &mcp.CommandTransport{Command: cmd, TerminateDuration: time.Second}, cmd, problems, nil
}

// headerTransport añade las cabeceras del usuario solo a su servidor, no a
// otro al que pudiera redirigir.
type headerTransport struct {
	host    string
	headers map[string]string
}

func (t headerTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.URL.Host == t.host {
		request = request.Clone(request.Context())
		for name, value := range t.headers {
			request.Header.Set(name, value)
		}
	}
	return http.DefaultTransport.RoundTrip(request)
}

type lockedOutput struct {
	mu     sync.Mutex
	output clippedOutput
}

func (o *lockedOutput) Write(data []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.output.Write(data)
}

func (o *lockedOutput) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.output.String()
}

var mcpToolCharacters = regexp.MustCompile(`[^A-Za-z0-9_-]`)

func (s *mcpServer) listTools(ctx context.Context, session *mcp.ClientSession) ([]mcpTool, error) {
	var tools []mcpTool
	for tool, err := range session.Tools(ctx, nil) {
		if err != nil {
			return nil, err
		}
		name := "mcp__" + s.name + "__" + mcpToolCharacters.ReplaceAllString(tool.Name, "_")
		name = name[:min(len(name), mcpNameLimit)]
		if slices.ContainsFunc(tools, func(t mcpTool) bool { return t.name == name }) {
			continue
		}
		schema := tool.InputSchema
		if schema == nil {
			schema = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		tools = append(tools, mcpTool{
			name: name, original: tool.Name, description: excerpt(tool.Description, 2<<10), schema: schema,
			readOnly: tool.Annotations != nil && tool.Annotations.ReadOnlyHint,
		})
	}
	return tools, nil
}

func (s *mcpServer) disconnect() {
	s.mu.Lock()
	session, process := s.session, s.process
	s.session, s.process, s.tools = nil, nil, nil
	s.mu.Unlock()
	if session != nil {
		_ = session.Close()
	}
	if process != nil && process.Process != nil {
		// npx y similares dejan procesos hijos en el mismo grupo.
		syscall.Kill(-process.Process.Pid, syscall.SIGKILL)
	}
}

func (s *mcpServer) close() {
	s.mu.Lock()
	s.closed = true
	cancel, settled := s.cancel, s.settled
	s.mu.Unlock()
	if cancel != nil {
		cancel()
		select {
		case <-settled:
		case <-time.After(4 * time.Second):
		}
	}
	s.disconnect()
}

// prepareMCP muestra los argumentos completos: es lo que el usuario aprueba.
func (a *agent) prepareMCP(call toolCall) (preparedTool, error) {
	server, tool, ok := a.mcp.find(call.Function.Name)
	if !ok {
		return preparedTool{}, fmt.Errorf("the MCP tool %s is not available; its server may be disconnected", call.Function.Name)
	}
	arguments := map[string]any{}
	if text := strings.TrimSpace(call.Function.Arguments); text != "" {
		decoder := json.NewDecoder(strings.NewReader(text))
		decoder.UseNumber()
		if err := decoder.Decode(&arguments); err != nil {
			return preparedTool{}, fmt.Errorf("invalid arguments for %s: %w", call.Function.Name, err)
		}
	}
	act := action{
		kind: actionMCP, title: server.name + ": " + tool.original + " (MCP)", readOnly: tool.readOnly,
		rule: tool.name, ruleText: tool.original + " from " + server.name,
	}
	if len(arguments) > 0 {
		var detail strings.Builder
		encoder := json.NewEncoder(&detail)
		encoder.SetEscapeHTML(false)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(arguments); err != nil {
			return preparedTool{}, err
		}
		act.detail = terminalText(strings.TrimSpace(detail.String()))
	}
	return preparedTool{act, func(ctx context.Context) (toolResult, error) {
		return server.call(ctx, tool, arguments, supportsImages(a.model))
	}}, nil
}

func (s *mcpServer) call(ctx context.Context, tool mcpTool, arguments map[string]any, images bool) (toolResult, error) {
	s.mu.Lock()
	session := s.session
	s.mu.Unlock()
	if session == nil {
		return toolResult{}, fmt.Errorf("the MCP server %s is disconnected; the user can reconnect it with /mcp", s.name)
	}
	ctx, cancel := context.WithTimeout(ctx, mcpCallTimeout)
	defer cancel()
	reply, err := session.CallTool(ctx, &mcp.CallToolParams{Name: tool.original, Arguments: arguments})
	if err != nil {
		return toolResult{}, err
	}
	var parts []string
	result := toolResult{failed: reply.IsError}
	for _, content := range reply.Content {
		switch content := content.(type) {
		case *mcp.TextContent:
			parts = append(parts, content.Text)
		case *mcp.ImageContent:
			if images && result.image == "" && len(content.Data) <= maxImageFile && slices.Contains(clipboardImageTypes, content.MIMEType) {
				result.image = "data:" + content.MIMEType + ";base64," + base64.StdEncoding.EncodeToString(content.Data)
				parts = append(parts, "[image]")
			} else {
				parts = append(parts, "[image not shown: "+content.MIMEType+"]")
			}
		case *mcp.EmbeddedResource:
			if content.Resource != nil {
				parts = append(parts, content.Resource.URI+"\n"+content.Resource.Text)
			}
		case *mcp.ResourceLink:
			parts = append(parts, content.Name+": "+content.URI)
		default:
			parts = append(parts, "[unsupported content]")
		}
	}
	if len(parts) == 0 && reply.StructuredContent != nil {
		if data, err := json.Marshal(reply.StructuredContent); err == nil {
			parts = append(parts, string(data))
		}
	}
	var text clippedOutput
	_, _ = io.WriteString(&text, strings.Join(parts, "\n"))
	result.text = text.String()
	result.summary = orDefault(result.text, "(no output)")
	return result, nil
}

// ---- deepseek mcp ----

const mcpUsage = `Usage:
  deepseek mcp add <name> [-e KEY=value] -- <command> [arguments]
  deepseek mcp add <name> <https address> [--header "Name: value"]
  deepseek mcp list
  deepseek mcp remove <name>`

// parseMCPAdd acepta las opciones antes o después del nombre. El resto, desde
// el comando, se guarda tal cual.
func parseMCPAdd(args []string) (string, mcpConfig, error) {
	var name string
	var config mcpConfig
	fail := func(text string) (string, mcpConfig, error) {
		return "", mcpConfig{}, errors.New(text + "\n\n" + mcpUsage)
	}
	pair := func(target *map[string]string, text, separator string) bool {
		key, value, ok := strings.Cut(text, separator)
		if key = strings.TrimSpace(key); !ok || key == "" {
			return false
		}
		if *target == nil {
			*target = map[string]string{}
		}
		(*target)[key] = strings.TrimSpace(value)
		return true
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" || name != "" && config.URL == "" && !strings.HasPrefix(arg, "-") {
			if arg == "--" {
				i++
			}
			rest := args[min(i, len(args)):]
			if name == "" || len(rest) == 0 {
				return fail("provide a name and a command")
			}
			if arg != "--" && config.Type != "stdio" && (strings.HasPrefix(arg, "http://") || strings.HasPrefix(arg, "https://")) {
				if config.URL = arg; config.Type == "" {
					config.Type = "http"
				}
				continue
			}
			if config.remote() {
				return fail("provide the server's address")
			}
			config.Command, config.Args = rest[0], rest[1:]
			break
		}
		if !strings.HasPrefix(arg, "-") {
			if name != "" {
				return fail("unexpected argument: " + arg)
			}
			name = arg
			continue
		}
		option, value, inline := strings.Cut(arg, "=")
		if !inline {
			if i++; i >= len(args) {
				return fail("missing value for " + option)
			}
			value = args[i]
		}
		switch option {
		case "-e", "--env":
			if !pair(&config.Env, value, "=") {
				return fail("write variables as KEY=value")
			}
		case "-H", "--header":
			if !pair(&config.Headers, value, ":") {
				return fail(`write headers as "Name: value"`)
			}
		case "-t", "--transport":
			config.Type = value
		case "-s", "--scope":
			if value != "user" {
				return fail("servers are only saved in your personal settings; leave out --scope")
			}
		default:
			return fail("unknown option: " + option)
		}
	}
	if config.Type == "stdio" {
		config.Type = ""
	}
	return name, config, config.validate(name)
}

func runMCPCommand(args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New(mcpUsage)
	}
	configs, err := loadMCPConfig()
	if err != nil {
		return err
	}
	switch args[0] {
	case "add":
		name, config, err := parseMCPAdd(args[1:])
		if err != nil {
			return err
		}
		if _, exists := configs[name]; exists {
			return fmt.Errorf("there is already a server called %s; remove it first with: deepseek mcp remove %s", name, name)
		}
		configs[name] = config
		if err := saveSetting("mcpServers", configs); err != nil {
			return err
		}
		fmt.Fprintf(out, "Added %s: %s\nCheck it with: deepseek mcp list\n", name, terminalText(config.target()))
	case "remove":
		if len(args) != 2 {
			return errors.New(mcpUsage)
		}
		if _, exists := configs[args[1]]; !exists {
			return fmt.Errorf("there is no server called %q", args[1])
		}
		delete(configs, args[1])
		if err := saveSetting("mcpServers", configs); err != nil {
			return err
		}
		fmt.Fprintln(out, "Removed", args[1])
	case "list":
		if len(configs) == 0 {
			fmt.Fprintln(out, "There are no MCP servers.\n\n"+mcpUsage)
			return nil
		}
		hub := newMCPHub(configs)
		defer hub.close()
		hub.start(nil)
		hub.wait(context.Background(), mcpConnectTimeout, func() {})
		for _, s := range hub.servers {
			fmt.Fprintf(out, "%s: %s\n  %s\n", s.name, terminalText(s.config.target()), terminalText(s.describe()))
		}
	default:
		return errors.New(mcpUsage)
	}
	return nil
}
