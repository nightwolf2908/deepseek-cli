package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"
)

// Ollama se usa con su propia API. La compatible con OpenAI no permite elegir
// el tamaño del contexto, y el que usa por defecto suele ser muy pequeño.

// ollamaAddress interpreta OLLAMA_HOST como lo hace Ollama.
func ollamaAddress(host string) string {
	scheme, rest, ok := strings.Cut(strings.TrimSpace(host), "://")
	port := "11434"
	if !ok {
		scheme, rest = "http", scheme
	} else if scheme == "https" {
		port = "443"
	} else {
		port = "80"
	}
	rest, path, _ := strings.Cut(rest, "/")
	name, given, err := net.SplitHostPort(rest)
	if err != nil {
		name, given = strings.Trim(rest, "[]"), port
	}
	// Estas direcciones sirven para escuchar, no para conectarse.
	if name == "" || name == "0.0.0.0" || name == "::" {
		name = "127.0.0.1"
	}
	if path != "" {
		path = "/" + path
	}
	return scheme + "://" + net.JoinHostPort(name, orDefault(given, port)) + strings.TrimRight(path, "/")
}

func (c *connection) listOllama(ctx context.Context, client *http.Client) ([]modelInfo, error) {
	var reply struct {
		Models []struct {
			Name    string `json:"name"`
			Size    int64  `json:"size"`
			Remote  string `json:"remote_host"`
			Details struct {
				Parameters string `json:"parameter_size"`
			} `json:"details"`
			Capabilities []string `json:"capabilities"`
		} `json:"models"`
	}
	if err := c.get(ctx, client, c.base+"/api/tags", &reply); err != nil {
		return nil, err
	}
	var models []modelInfo
	for _, m := range reply.Models {
		can := func(what string) bool { return slices.Contains(m.Capabilities, what) }
		if m.Name == "" || len(m.Capabilities) > 0 && !can("completion") {
			continue // por ejemplo, solo para calcular vectores
		}
		var notes []string
		if m.Details.Parameters != "" {
			notes = append(notes, m.Details.Parameters)
		}
		if m.Remote != "" {
			notes = append(notes, "runs in Ollama Cloud")
		} else if m.Size > 0 {
			notes = append(notes, fmt.Sprintf("%.1f GB", float64(m.Size)/1e9))
		}
		tools := len(m.Capabilities) == 0 || can("tools")
		if !tools {
			notes = append(notes, "chat only: it cannot use tools")
		}
		models = append(models, modelInfo{id: m.Name, note: strings.Join(notes, " · "), window: c.window, tools: tools, vision: can("vision")})
	}
	// Primero los que sirven como agente.
	slices.SortStableFunc(models, func(a, b modelInfo) int {
		switch {
		case a.tools == b.tools:
			return 0
		case a.tools:
			return -1
		}
		return 1
	})
	return models, nil
}

func (c *connection) showOllama(ctx context.Context, client *http.Client, model string) (modelInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	info := modelInfo{id: model, window: c.window}
	body, err := json.Marshal(map[string]string{"model": model})
	if err != nil {
		return info, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/api/show", bytes.NewReader(body))
	if err != nil {
		return info, err
	}
	response, err := c.do(client, request)
	var failure *apiHTTPError
	if errors.As(err, &failure) && failure.status == http.StatusNotFound {
		return info, fmt.Errorf("the model %s is not installed in Ollama. Install it with: ollama pull %s", model, model)
	}
	if err != nil {
		return info, err
	}
	defer response.Body.Close()
	var reply struct {
		Capabilities []string                   `json:"capabilities"`
		Remote       string                     `json:"remote_host"`
		Info         map[string]json.RawMessage `json:"model_info"`
		Thinking     struct {
			Values []any `json:"values"`
		} `json:"thinking"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 64<<20)).Decode(&reply); err != nil {
		return info, fmt.Errorf("unexpected answer from Ollama: %w", err)
	}
	info.tools = len(reply.Capabilities) == 0 || slices.Contains(reply.Capabilities, "tools")
	info.vision = slices.Contains(reply.Capabilities, "vision")
	if slices.Contains(reply.Capabilities, "thinking") {
		info.levels = reply.Thinking.Values
		info.efforts = ollamaEfforts(info.levels)
	}
	for name, value := range reply.Info {
		limit := 0
		if strings.HasSuffix(name, ".context_length") && json.Unmarshal(value, &limit) == nil && limit > 0 {
			// En la nube de Ollama el contexto no ocupa memoria de este equipo.
			if reply.Remote != "" || limit < info.window {
				info.window = limit
			}
		}
	}
	return info, nil
}

// ollamaEfforts traduce los valores que declara un modelo. Sin declararlos,
// solo se puede activar o desactivar.
func ollamaEfforts(levels []any) []string {
	if len(levels) == 0 {
		return switchEfforts
	}
	var efforts []string
	if slices.Contains(levels, any(false)) || slices.Contains(levels, any("none")) {
		efforts = append(efforts, "off")
	}
	for _, level := range effortLevels[1:] {
		if slices.Contains(levels, any(level)) || level == "high" && slices.Contains(levels, any(true)) {
			efforts = append(efforts, level)
		}
	}
	return efforts
}

type ollamaCall struct {
	ID       string `json:"id,omitempty"`
	Function struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	} `json:"function"`
}

type ollamaMessage struct {
	Role       string       `json:"role"`
	Content    string       `json:"content"`
	Thinking   string       `json:"thinking,omitempty"`
	Images     []string     `json:"images,omitempty"`
	ToolCalls  []ollamaCall `json:"tool_calls,omitempty"`
	ToolName   string       `json:"tool_name,omitempty"`
	ToolCallID string       `json:"tool_call_id,omitempty"`
}

func ollamaPayload(info modelInfo, effort string, r chatRequest) map[string]any {
	names := map[string]string{} // herramienta de cada llamada
	messages := make([]ollamaMessage, len(r.messages))
	for i, entry := range r.messages {
		m := ollamaMessage{Role: entry.Role, Content: entry.Content, ToolCallID: entry.ToolCallID, ToolName: names[entry.ToolCallID]}
		if len(info.efforts) > 0 && effort != "off" {
			m.Thinking = entry.Reasoning
		}
		if _, data, ok := strings.Cut(entry.Image, ";base64,"); ok && info.vision {
			m.Images = []string{data}
		} else if entry.Image != "" {
			m.Content += "\n[Earlier image omitted from this request.]"
		}
		for _, call := range entry.ToolCalls {
			names[call.ID] = call.Function.Name
			c := ollamaCall{ID: call.ID}
			c.Function.Name, c.Function.Arguments = call.Function.Name, json.RawMessage("{}")
			var object map[string]json.RawMessage
			if json.Unmarshal([]byte(call.Function.Arguments), &object) == nil && object != nil {
				c.Function.Arguments = json.RawMessage(call.Function.Arguments)
			}
			m.ToolCalls = append(m.ToolCalls, c)
		}
		messages[i] = m
	}
	options := map[string]int{"num_ctx": info.window}
	if r.limit > 0 {
		options["num_predict"] = r.limit
	}
	body := map[string]any{"model": r.model, "messages": messages, "stream": r.stream, "options": options}
	// No existe tool_choice: para impedir su uso se omiten.
	if len(r.tools) > 0 && r.choice != "none" && info.tools {
		body["tools"] = r.tools
	}
	if len(info.efforts) > 0 {
		switch {
		case slices.Contains(info.levels, any(effort)):
			body["think"] = effort
		default:
			body["think"] = effort != "off"
		}
	}
	return body
}

// readOllama lee una respuesta: un objeto JSON por línea.
func readOllama(input io.Reader, onText, onReasoning func(string)) (streamedReply, error) {
	reply := streamedReply{message: message{Role: "assistant"}}
	var text, reasoning strings.Builder
	finish := func(err error) (streamedReply, error) {
		reply.message.Content, reply.message.Reasoning = text.String(), reasoning.String()
		return reply, err
	}
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 64<<10), 8<<20)
	for scanner.Scan() {
		if len(bytes.TrimSpace(scanner.Bytes())) == 0 {
			continue
		}
		var chunk struct {
			Error   string        `json:"error"`
			Message ollamaMessage `json:"message"`
			Done    bool          `json:"done"`
			Reason  string        `json:"done_reason"`
			Prompt  int           `json:"prompt_eval_count"`
			Cached  int           `json:"prompt_eval_cached_count"`
			Output  int           `json:"eval_count"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &chunk); err != nil {
			return finish(fmt.Errorf("invalid response from Ollama: %w", err))
		}
		if chunk.Error != "" {
			return finish(errors.New(chunk.Error))
		}
		if chunk.Message.Thinking != "" {
			reasoning.WriteString(chunk.Message.Thinking)
			onReasoning(chunk.Message.Thinking)
		}
		if chunk.Message.Content != "" {
			text.WriteString(chunk.Message.Content)
			onText(chunk.Message.Content)
		}
		for _, call := range chunk.Message.ToolCalls {
			id := orDefault(call.ID, fmt.Sprintf("call_%d_%d", time.Now().UnixNano(), len(reply.message.ToolCalls)))
			reply.message.ToolCalls = append(reply.message.ToolCalls, toolCall{ID: id, Type: "function",
				Function: toolFunction{call.Function.Name, orDefault(string(call.Function.Arguments), "{}")}})
		}
		if chunk.Done {
			reply.usage = tokenUsage{Prompt: chunk.Prompt, Completion: chunk.Output, CacheHit: chunk.Cached, Free: true}
			reply.finish = orDefault(chunk.Reason, "stop")
			if len(reply.message.ToolCalls) > 0 && reply.finish == "stop" {
				reply.finish = "tool_calls"
			}
			return finish(nil)
		}
	}
	if err := scanner.Err(); err != nil {
		return finish(err)
	}
	return finish(io.ErrUnexpectedEOF)
}
