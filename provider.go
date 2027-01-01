package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Niveles de razonamiento de la interfaz. Cada modelo admite solo algunos.
var effortLevels = []string{"off", "low", "high", "max"}

const defaultEffort = "high"

// localWindow es el contexto que se pide para un modelo propio. Ollama usa por
// defecto unos 4000 tokens en muchos equipos: no caben ni las instrucciones.
const localWindow = 32 << 10

type modelInfo struct {
	id, note string
	efforts  []string // vacío: el razonamiento no se puede ajustar
	window   int      // tokens de contexto
	vision   bool
	tools    bool
	levels   []any // valores de "think" que declara un modelo de Ollama
}

// provider es un servicio de modelos. Los que no tienen una lista fija de
// modelos son propios: se pregunta al servidor cuáles hay.
type provider struct {
	id, name, note      string
	base                string
	otherBases          []string // otras regiones; una clave solo sirve en la suya
	baseEnv             string
	keyEnv              string
	keysPage, topUpPage string
	models              []modelInfo
	fast                string // modelo barato para investigar
}

var (
	deepSeekEfforts = []string{"off", "low", "high", "max"}
	kimiEfforts     = []string{"low", "high", "max"} // siempre razona
	switchEfforts   = []string{"off", "high"}
)

// Modelos, direcciones y límites publicados por cada servicio, consultados en
// diciembre de 2026.
var providers = []*provider{
	{
		id: "deepseek", name: "DeepSeek", note: "Pay as you go · includes web search",
		base: "https://api.deepseek.com", baseEnv: "DEEPSEEK_BASE_URL", keyEnv: "DEEPSEEK_API_KEY",
		keysPage: "https://platform.deepseek.com/api_keys", topUpPage: "https://platform.deepseek.com/top_up",
		fast: "deepseek-flash",
		models: []modelInfo{
			{id: "deepseek-flash", note: "Fast and cheap", efforts: deepSeekEfforts, window: 1_000_000, vision: true, tools: true},
			{id: "deepseek-v4-pro", note: "More capable", efforts: deepSeekEfforts, window: 1_000_000, tools: true},
		},
	},
	{
		id: "kimi", name: "Kimi", note: "Moonshot AI · pay as you go",
		base: "https://api.moonshot.ai/v1", otherBases: []string{"https://api.moonshot.cn/v1"},
		baseEnv: "MOONSHOT_BASE_URL", keyEnv: "MOONSHOT_API_KEY",
		keysPage: "https://platform.kimi.ai/console/api-keys", topUpPage: "https://platform.kimi.ai/console",
		fast: "kimi-k3.2-flash",
		models: []modelInfo{
			{id: "kimi-k3.2-flash", note: "Fast and cheap", efforts: kimiEfforts, window: 1_000_000, vision: true, tools: true},
			{id: "kimi-k3.1-pro", note: "More capable", efforts: kimiEfforts, window: 1_000_000, vision: true, tools: true},
			{id: "kimi-k3.1-pro-highspeed", note: "Like pro, faster and twice the price", efforts: kimiEfforts, window: 1_000_000, vision: true, tools: true},
		},
	},
	{
		id: "qwen", name: "Qwen", note: "Alibaba Cloud Model Studio · pay as you go",
		base: "https://dashscope-intl.aliyuncs.com/compatible-mode/v1",
		otherBases: []string{
			"https://dashscope-us.aliyuncs.com/compatible-mode/v1",
			"https://cn-hongkong.dashscope.aliyuncs.com/compatible-mode/v1",
			"https://dashscope.aliyuncs.com/compatible-mode/v1",
		},
		baseEnv: "DASHSCOPE_BASE_URL", keyEnv: "DASHSCOPE_API_KEY",
		keysPage:  "https://modelstudio.console.alibabacloud.com/ap-southeast-1/settings/api-key",
		topUpPage: "https://modelstudio.console.alibabacloud.com",
		fast:      "qwen3.8-flash",
		models: []modelInfo{
			{id: "qwen3.7-plus", note: "Balanced", efforts: switchEfforts, window: 1_000_000, vision: true, tools: true},
			{id: "qwen4-max", note: "More capable", efforts: switchEfforts, window: 1_000_000, vision: true, tools: true},
			{id: "qwen3.8-flash", note: "Fast and cheap", efforts: switchEfforts, window: 1_000_000, vision: true, tools: true},
		},
	},
	{id: "ollama", name: "Ollama", note: "Models on your own computer · free, no key"},
	{id: "custom", name: "Other server", note: "LM Studio, llama.cpp, vLLM… (OpenAI-compatible)"},
}

func findProvider(id string) (*provider, error) {
	names := make([]string, len(providers))
	for i, p := range providers {
		if names[i] = p.id; p.id == id {
			return p, nil
		}
	}
	return nil, fmt.Errorf("unknown provider %q; use %s", id, strings.Join(names, ", "))
}

func (p *provider) needsKey() bool { return p.keyEnv != "" }
func (p *provider) dynamic() bool  { return len(p.models) == 0 }

// defaultModel está vacío en los servidores propios: hay que elegir uno.
func (p *provider) defaultModel() string {
	if p.dynamic() {
		return ""
	}
	return p.models[0].id
}

func (p *provider) has(model string) bool {
	return slices.ContainsFunc(p.models, func(m modelInfo) bool { return m.id == model })
}

// knownModel indica si un modelo es de alguno de los servicios conocidos.
func knownModel(model string) bool {
	return slices.ContainsFunc(providers, func(p *provider) bool { return p.has(model) })
}

// ---- Claves ----

func (p *provider) keyPath() (string, error) {
	name := "api-key"
	if p.id != "deepseek" {
		name += "-" + p.id
	}
	config, err := os.UserConfigDir()
	return filepath.Join(config, "deepseek-cli", name), err
}

// isKeyFile reconoce los archivos con claves, que el agente no puede leer.
func isKeyFile(path string) bool {
	for _, p := range providers {
		if secret, err := p.keyPath(); err == nil {
			if secret, err = resolvePath("/", secret); err == nil && secret == path {
				return true
			}
		}
	}
	return false
}

func (p *provider) envKey() string {
	if p.keyEnv == "" {
		return ""
	}
	return strings.TrimSpace(os.Getenv(p.keyEnv))
}

// readKey devuelve una clave vacía si todavía no hay ninguna.
func (p *provider) readKey() (string, error) {
	if key := p.envKey(); key != "" {
		return key, nil
	}
	path, err := p.keyPath()
	if err != nil {
		return "", fmt.Errorf("could not find the configuration directory: %w", err)
	}
	saved, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("could not read the saved key: %w", err)
	}
	return strings.TrimSpace(string(saved)), nil
}

func (p *provider) saveKey(key string) error {
	path, err := p.keyPath()
	if err == nil {
		err = writePrivateFile(filepath.Dir(path), path, []byte(key+"\n"))
	}
	if err != nil {
		return fmt.Errorf("could not save the key: %w", err)
	}
	return nil
}

// childEnviron es el entorno de los programas que se ejecutan, sin las claves.
func childEnviron() []string {
	return slices.DeleteFunc(os.Environ(), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		return slices.ContainsFunc(providers, func(p *provider) bool { return p.keyEnv != "" && p.keyEnv == name })
	})
}

// ---- Conexión ----

// connection es un servicio con su dirección y su clave. La comparten la
// interfaz, el agente y sus subagentes.
type connection struct {
	provider  *provider
	base, key string
	window    int // contexto de los modelos propios

	mu    sync.Mutex
	known map[string]modelInfo // modelos propios ya consultados
}

func (p *provider) connect(config settings) (*connection, error) {
	key, err := p.readKey()
	if err != nil {
		return nil, err
	}
	c := &connection{provider: p, base: p.base, key: key, window: localWindow, known: map[string]modelInfo{}}
	if config.LocalContext > 0 {
		c.window = config.LocalContext
	}
	if p.id == "ollama" {
		c.base = ollamaAddress(os.Getenv("OLLAMA_HOST"))
	}
	if saved := config.Addresses[p.id]; saved != "" {
		c.base = saved
	}
	if p.baseEnv != "" && os.Getenv(p.baseEnv) != "" {
		c.base = os.Getenv(p.baseEnv)
	}
	c.base = strings.TrimRight(c.base, "/")
	return c, nil
}

// ready indica si se puede usar sin pasar por la configuración inicial.
func (c *connection) ready() bool { return c.base != "" && (c.key != "" || !c.provider.needsKey()) }

func (c *connection) chatURL() string {
	if c.provider.id == "ollama" {
		return c.base + "/api/chat"
	}
	return c.base + "/chat/completions"
}

// info describe un modelo. Si es propio y aún no se ha consultado, supone lo
// necesario para poder probarlo.
func (c *connection) info(model string) modelInfo {
	for _, m := range c.provider.models {
		if m.id == model {
			return m
		}
	}
	if !c.provider.dynamic() {
		m := c.provider.models[0]
		return modelInfo{id: model, efforts: m.efforts, window: m.window, tools: true, vision: strings.HasPrefix(model, "deepseek-v4-flash")}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if m, ok := c.known[model]; ok {
		return m
	}
	return modelInfo{id: model, window: c.window, tools: true}
}

// effort ajusta el nivel elegido al más parecido que admite el modelo.
func (c *connection) effort(model, level string) string {
	efforts := c.info(model).efforts
	if len(efforts) == 0 || slices.Contains(efforts, level) {
		return level
	}
	at, best := slices.Index(effortLevels, level), ""
	distance := len(effortLevels)
	for _, option := range efforts {
		d := slices.Index(effortLevels, option) - at
		if d = max(d, -d); d <= distance {
			best, distance = option, d
		}
	}
	return best
}

func (c *connection) imageHint(model string) string {
	for _, m := range c.provider.models {
		if m.vision {
			return "choose " + m.id + " with /model to use images"
		}
	}
	return model + " does not support images"
}

type chatRequest struct {
	model, effort string
	messages      []message
	tools         []json.RawMessage
	choice        string // "auto" o "none"
	limit         int    // máximo de tokens de respuesta; 0 si no hay
	stream        bool
}

// payload traduce la petición a lo que espera cada servicio.
func (c *connection) payload(r chatRequest) map[string]any {
	info := c.info(r.model)
	effort := c.effort(r.model, r.effort)
	if c.provider.id == "ollama" {
		return ollamaPayload(info, effort, r)
	}
	thinks := c.provider.id == "kimi" || c.provider.id != "custom" && effort != "off"
	body := map[string]any{"model": r.model, "messages": completionMessages(info.vision, r.messages, thinks)}
	if c.provider.id == "kimi" {
		fillReasoning(body["messages"].([]completionMessage))
	}
	if r.stream {
		body["stream"], body["stream_options"] = true, map[string]bool{"include_usage": true}
	}
	if len(r.tools) > 0 {
		body["tools"], body["tool_choice"] = r.tools, r.choice
	}
	limit := "max_tokens"
	switch c.provider.id {
	case "deepseek":
		body["thinking"] = map[string]string{"type": "disabled"}
		if thinks {
			body["thinking"], body["reasoning_effort"] = map[string]string{"type": "enabled"}, effort
		}
	case "kimi":
		body["reasoning_effort"] = effort
		limit = "max_completion_tokens"
		if r.limit > 0 {
			r.limit += 8000 // el razonamiento cuenta y no se puede desactivar
		}
	case "qwen":
		body["enable_thinking"] = thinks
	}
	if r.limit > 0 {
		body[limit] = r.limit
	}
	return body
}

// fillReasoning completa los mensajes de otro servicio: Kimi exige recibir el
// razonamiento de cada respuesta que usó herramientas.
func fillReasoning(messages []completionMessage) {
	for i := range messages {
		if r := messages[i].Reasoning; r != nil && *r == "" {
			blank := " "
			messages[i].Reasoning = &blank
		}
	}
}

// read interpreta una respuesta en curso.
func (c *connection) read(body io.Reader, onText, onReasoning func(string)) (streamedReply, error) {
	if c.provider.id == "ollama" {
		return readOllama(body, onText, onReasoning)
	}
	return readStream(c.provider.name, body, onText, onReasoning)
}

// readWhole interpreta una respuesta completa.
func (c *connection) readWhole(body io.Reader) (string, tokenUsage, error) {
	if c.provider.id == "ollama" {
		reply, err := readOllama(body, func(string) {}, func(string) {})
		return reply.message.Content, reply.usage, err
	}
	var reply struct {
		Choices []struct {
			Message message `json:"message"`
		} `json:"choices"`
		Usage tokenUsage `json:"usage"`
	}
	if err := json.NewDecoder(io.LimitReader(body, 1<<20)).Decode(&reply); err != nil || len(reply.Choices) == 0 {
		return "", reply.Usage, err
	}
	return reply.Choices[0].Message.Content, reply.Usage, nil
}

func (c *connection) get(ctx context.Context, client *http.Client, address string, into any) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return err
	}
	response, err := c.do(client, request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if err := json.NewDecoder(io.LimitReader(response.Body, 8<<20)).Decode(into); err != nil {
		return fmt.Errorf("unexpected answer: %w", err)
	}
	return nil
}

var errKeyRejected = errors.New("the key was rejected. Check that you copied all of it")

func rejectedKey(err error) bool {
	var failure *apiHTTPError
	return errors.As(err, &failure) && failure.status == http.StatusUnauthorized
}

// check comprueba la clave sin gastar tokens. Una clave solo sirve en su
// región, así que prueba las demás y devuelve la dirección que la acepta.
func (c *connection) check(ctx context.Context, client *http.Client) (base string, funded bool, err error) {
	bases := []string{c.base}
	if c.base == c.provider.base {
		bases = append(bases, c.provider.otherBases...)
	}
	for _, base := range bases {
		probe := &connection{provider: c.provider, base: base, key: c.key}
		funded, err := probe.checkBase(ctx, client)
		if !rejectedKey(err) {
			return base, funded, err
		}
	}
	return c.base, false, errKeyRejected
}

func (c *connection) checkBase(ctx context.Context, client *http.Client) (funded bool, err error) {
	if c.provider.id != "deepseek" && c.provider.id != "kimi" {
		// Qwen no publica cómo consultar el saldo.
		_, err = c.list(ctx, client)
		return true, err
	}
	funded, _, err = c.balance(ctx, client)
	return funded, err
}

// balance consulta el saldo de la cuenta, sin gastar tokens. Los importes
// quedan vacíos si el servidor no los da.
func (c *connection) balance(ctx context.Context, client *http.Client) (funded bool, amounts []string, err error) {
	var reply struct {
		Available *bool `json:"is_available"`
		Infos     []struct {
			Currency string `json:"currency"`
			Total    any    `json:"total_balance"` // DeepSeek lo envía como texto
		} `json:"balance_infos"`
		Data struct {
			Available *float64 `json:"available_balance"`
		} `json:"data"`
	}
	path := "/user/balance"
	if c.provider.id == "kimi" {
		path = "/users/me/balance"
	}
	err = c.get(ctx, client, c.base+path, &reply)
	var failure *apiHTTPError
	if errors.As(err, &failure) && failure.status == http.StatusNotFound {
		return true, nil, nil // servidor compatible sin consulta de saldo
	}
	if reply.Data.Available != nil {
		return *reply.Data.Available > 0, []string{money(*reply.Data.Available, "USD")}, err
	}
	for _, info := range reply.Infos {
		if total, parseErr := strconv.ParseFloat(fmt.Sprint(info.Total), 64); parseErr == nil {
			amounts = append(amounts, money(total, info.Currency))
		}
	}
	return reply.Available == nil || *reply.Available, amounts, err
}

func money(amount float64, currency string) string {
	symbol := map[string]string{"USD": "$", "CNY": "¥"}[currency]
	return strings.TrimSpace(fmt.Sprintf("%s%.2f %s", symbol, amount, currency))
}

// balanceText explica el saldo para /cost.
func (c *connection) balanceText(ctx context.Context, client *http.Client) string {
	switch c.provider.id {
	case "deepseek", "kimi":
	case "qwen":
		return "Qwen does not offer a way to check it; see " + c.provider.topUpPage
	case "ollama":
		return "not needed with Ollama"
	default:
		return "not available with this server"
	}
	if !c.ready() {
		return "there is no API key yet; use /login"
	}
	funded, amounts, err := c.balance(ctx, client)
	switch {
	case rejectedKey(err):
		return "the key was rejected; use /login"
	case err != nil:
		return "could not check it: " + excerpt(err.Error(), 120)
	case len(amounts) == 0:
		return "not available with this server"
	}
	text := strings.Join(amounts, " + ") + " (the whole account)"
	if !funded {
		text += "; add credit at " + c.provider.topUpPage
	}
	return text
}

// list pregunta al servidor qué modelos tiene.
func (c *connection) list(ctx context.Context, client *http.Client) ([]modelInfo, error) {
	if c.provider.id == "ollama" {
		return c.listOllama(ctx, client)
	}
	var reply struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := c.get(ctx, client, c.base+"/models", &reply); err != nil {
		return nil, err
	}
	var models []modelInfo
	for _, m := range reply.Data {
		if m.ID != "" && !strings.Contains(strings.ToLower(m.ID), "embed") {
			models = append(models, modelInfo{id: m.ID, window: c.window, tools: true})
		}
	}
	return models, nil
}

// discover averigua qué admite un modelo propio, una sola vez.
func (c *connection) discover(ctx context.Context, client *http.Client, model string) error {
	if c.provider.id != "ollama" {
		return nil
	}
	c.mu.Lock()
	_, ok := c.known[model]
	c.mu.Unlock()
	if ok {
		return nil
	}
	info, err := c.showOllama(ctx, client, model)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.known[model] = info
	return nil
}

// serverAddress acepta "localhost:1234" y añade lo que falta.
func serverAddress(text string) (string, error) {
	text = strings.TrimRight(strings.TrimSpace(text), "/")
	if !strings.Contains(text, "://") {
		text = "http://" + text
	}
	link, err := url.Parse(text)
	if err != nil || link.Scheme != "http" && link.Scheme != "https" || link.Hostname() == "" || link.User != nil || link.RawQuery != "" {
		return "", errors.New("Type an address such as http://localhost:1234/v1")
	}
	if link.Path == "" {
		link.Path = "/v1"
	}
	return link.String(), nil
}

// private indica si lo que se envía se queda en este equipo.
func (c *connection) private(model string) bool {
	link, err := url.Parse(c.base)
	return c.provider.dynamic() && err == nil && slices.Contains([]string{"localhost", "127.0.0.1", "::1"}, link.Hostname()) && !strings.HasSuffix(model, "cloud")
}
