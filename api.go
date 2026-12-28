package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

type toolFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type toolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function toolFunction `json:"function"`
}

type message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	Reasoning  string     `json:"reasoning_content,omitempty"`
	Image      string     `json:"image,omitempty"`
	ToolCalls  []toolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

type tokenUsage struct {
	Prompt     int `json:"prompt_tokens"`
	Completion int `json:"completion_tokens"`
	CacheHit   int `json:"prompt_cache_hit_tokens"`

	Free bool `json:"-"` // modelo propio
}

// UnmarshalJSON admite las dos formas de indicar la parte en caché: la de
// DeepSeek y la de OpenAI.
func (u *tokenUsage) UnmarshalJSON(data []byte) error {
	type plain tokenUsage
	var extra struct {
		plain
		Details struct {
			Cached int `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
	}
	if err := json.Unmarshal(data, &extra); err != nil {
		return err
	}
	*u = tokenUsage(extra.plain)
	u.CacheHit = max(u.CacheHit, extra.Details.Cached)
	return nil
}

type apiHTTPError struct {
	service string
	status  int
	detail  string
	kind    string // tipo y código que indica el servicio
}

func (e *apiHTTPError) Error() string {
	return fmt.Sprintf("%s HTTP %d: %s", e.service, e.status, e.detail)
}

// unfunded reconoce una cuenta sin saldo. Reintentar no sirve.
func (e *apiHTTPError) unfunded() bool {
	return e.status == http.StatusPaymentRequired || strings.Contains(e.kind, "exceeded_current_quota") ||
		strings.Contains(e.kind, "insufficient_quota") || strings.Contains(e.kind, "Arrearage")
}

type apiError struct {
	Message string `json:"message"`
	Type    any    `json:"type"`
	Code    any    `json:"code"`
}

// UnmarshalJSON admite también un texto, que es lo que envía Ollama.
func (e *apiError) UnmarshalJSON(data []byte) error {
	if json.Unmarshal(data, &e.Message) == nil {
		return nil
	}
	type plain apiError
	return json.Unmarshal(data, (*plain)(e))
}

func (c *connection) post(ctx context.Context, client *http.Client, address string, payload any) (*http.Response, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	return c.do(client, req)
}

// do envía una petición y convierte en error cualquier respuesta que no sea 200.
func (c *connection) do(client *http.Client, req *http.Request) (*http.Response, error) {
	if c.key != "" {
		req.Header.Set("Authorization", "Bearer "+c.key)
	}
	if req.Body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json, text/event-stream")
	res, err := client.Do(req)
	if err != nil {
		if c.provider.id == "ollama" && req.Context().Err() == nil {
			return nil, fmt.Errorf("could not connect to Ollama at %s. Is it running? Start it with: ollama serve (%w)", c.base, err)
		}
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		defer res.Body.Close()
		var failure struct {
			Error   apiError `json:"error"`
			Message string   `json:"message"`
		}
		_ = json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&failure)
		detail := orDefault(failure.Error.Message, orDefault(failure.Message, http.StatusText(res.StatusCode)))
		return nil, &apiHTTPError{c.provider.name, res.StatusCode, detail, fmt.Sprint(failure.Error.Type, " ", failure.Error.Code)}
	}
	return res, nil
}

type streamedReply struct {
	message message
	finish  string
	usage   tokenUsage
}

// readStream reconstruye un mensaje a partir de eventos SSE. Si la conexión se
// corta, devuelve también lo recibido hasta ese momento.
func readStream(service string, input io.Reader, onText, onReasoning func(string)) (streamedReply, error) {
	reply := streamedReply{message: message{Role: "assistant"}}
	var text, reasoning strings.Builder
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 64<<10), 8<<20)
	finish := func(err error) (streamedReply, error) {
		reply.message.Content, reply.message.Reasoning = text.String(), reasoning.String()
		return reply, err
	}
	for scanner.Scan() {
		data, ok := strings.CutPrefix(scanner.Text(), "data:")
		if !ok {
			continue
		}
		data = strings.TrimSpace(data)
		if data == "[DONE]" {
			if reply.finish == "" {
				return finish(io.ErrUnexpectedEOF)
			}
			return finish(nil)
		}
		var chunk struct {
			Error   *apiError   `json:"error"`
			Usage   *tokenUsage `json:"usage"`
			Choices []struct {
				Finish string `json:"finish_reason"`
				Delta  struct {
					Content   string `json:"content"`
					Reasoning string `json:"reasoning_content"`
					Thought   string `json:"reasoning"` // nombre que usan otros servidores
					ToolCalls []struct {
						Index int `json:"index"`
						toolCall
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			return finish(fmt.Errorf("invalid response from %s: %w", service, err))
		}
		if chunk.Error != nil {
			return finish(errors.New(chunk.Error.Message))
		}
		if chunk.Usage != nil {
			reply.usage = *chunk.Usage
		}
		if len(chunk.Choices) == 0 {
			continue
		}
		choice := chunk.Choices[0]
		if choice.Finish != "" {
			reply.finish = choice.Finish
		}
		if thought := orDefault(choice.Delta.Reasoning, choice.Delta.Thought); thought != "" {
			reasoning.WriteString(thought)
			onReasoning(thought)
		}
		if choice.Delta.Content != "" {
			text.WriteString(choice.Delta.Content)
			onText(choice.Delta.Content)
		}
		for _, delta := range choice.Delta.ToolCalls {
			if delta.Index < 0 || delta.Index > 127 {
				return finish(errors.New(service + " sent an invalid tool index"))
			}
			for len(reply.message.ToolCalls) <= delta.Index {
				reply.message.ToolCalls = append(reply.message.ToolCalls, toolCall{Type: "function"})
			}
			call := &reply.message.ToolCalls[delta.Index]
			if delta.ID != "" {
				call.ID = delta.ID
			}
			call.Function.Name += delta.Function.Name
			call.Function.Arguments += delta.Function.Arguments
		}
	}
	if err := scanner.Err(); err != nil {
		return finish(err)
	}
	return finish(io.ErrUnexpectedEOF)
}
