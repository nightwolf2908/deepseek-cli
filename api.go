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
	"os"
	"strings"
)

const defaultEndpoint = "https://api.deepseek.com/chat/completions"

var deepSeekModels = []string{"deepseek-flash", "deepseek-v4-pro"}

// Niveles de razonamiento. Los tres últimos son los que admite la API.
var effortLevels = []string{"off", "low", "high", "max"}

const defaultEffort = "high"

// chatEndpoint permite usar un servidor compatible, por ejemplo en las pruebas.
func chatEndpoint() string {
	if base := strings.TrimRight(os.Getenv("DEEPSEEK_BASE_URL"), "/"); base != "" {
		return base + "/chat/completions"
	}
	return defaultEndpoint
}

func toolsEndpoint(name string) string {
	base := strings.TrimRight(os.Getenv("DEEPSEEK_BASE_URL"), "/")
	if base == "" {
		base = "https://api.deepseek.com"
	}
	return base + "/v1/tools/" + name
}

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

func requestCompletion(ctx context.Context, client *http.Client, url, key string, payload any) (*http.Response, error) {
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
	req.Header.Set("Accept", "application/json, text/event-stream")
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

type streamedReply struct {
	message message
	finish  string
	usage   tokenUsage
}

// readStream reconstruye un mensaje a partir de eventos SSE. Si la conexión se
// corta, devuelve también lo recibido hasta ese momento.
func readStream(input io.Reader, onText, onReasoning func(string)) (streamedReply, error) {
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
					ToolCalls []struct {
						Index int `json:"index"`
						toolCall
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			return finish(fmt.Errorf("respuesta no válida de DeepSeek: %w", err))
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
		if choice.Delta.Reasoning != "" {
			reasoning.WriteString(choice.Delta.Reasoning)
			onReasoning(choice.Delta.Reasoning)
		}
		if choice.Delta.Content != "" {
			text.WriteString(choice.Delta.Content)
			onText(choice.Delta.Content)
		}
		for _, delta := range choice.Delta.ToolCalls {
			if delta.Index < 0 || delta.Index > 127 {
				return finish(errors.New("DeepSeek envió un índice de herramienta no válido"))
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
