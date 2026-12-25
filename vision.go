package main

type completionMessage struct {
	Role       string     `json:"role"`
	Content    any        `json:"content"`
	ToolCalls  []toolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	Reasoning  *string    `json:"reasoning_content,omitempty"`
}

type imageURL struct {
	URL string `json:"url"`
}

type contentPart struct {
	Type     string    `json:"type"`
	Text     string    `json:"text,omitempty"`
	ImageURL *imageURL `json:"image_url,omitempty"`
}

// completionMessages prepara el historial para la API. Con razonamiento activo
// y herramientas, DeepSeek exige recibir el razonamiento de cada respuesta.
func completionMessages(model string, history []message, thinking bool) []completionMessage {
	// Leave room for text and tool data within DeepSeek's 48 MiB request limit.
	budget := 43 << 20
	vision := supportsImages(model)
	messages := make([]completionMessage, len(history))
	for i := len(history) - 1; i >= 0; i-- {
		entry := history[i]
		var content any = entry.Content
		if entry.Image != "" {
			if vision && len(entry.Image) <= budget {
				content = []contentPart{
					{Type: "text", Text: entry.Content},
					{Type: "image_url", ImageURL: &imageURL{URL: entry.Image}},
				}
				budget -= len(entry.Image)
			} else {
				content = entry.Content + "\n[Earlier image omitted from this request.]"
			}
		}
		messages[i] = completionMessage{
			Role: entry.Role, Content: content,
			ToolCalls: entry.ToolCalls, ToolCallID: entry.ToolCallID,
		}
		if thinking && entry.Role == "assistant" {
			messages[i].Reasoning = &history[i].Reasoning
		}
	}
	return messages
}
