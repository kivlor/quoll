package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// toolCall mirrors the API's tool_calls entry.
type toolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type,omitempty"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

// message is one entry of the chat messages array, and of a transcript record.
type message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	ToolCalls  []toolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	Name       string     `json:"name,omitempty"`
}

type chatRequest struct {
	Model      string    `json:"model"`
	Messages   []message `json:"messages"`
	Tools      []toolDef `json:"tools,omitempty"`
	ToolChoice string    `json:"tool_choice,omitempty"`
}

type chatResponse struct {
	Choices []struct {
		Message message `json:"message"`
	} `json:"choices"`
}

// loop runs the agent loop (PRD §2): model -> tool calls -> tool results ->
// model -> ... until the model replies without tool calls.
type loop struct {
	BaseURL  string
	APIKey   string
	Model    string
	Root     string
	Tools    []toolDef
	MaxSteps int
	MaxTool  int
	Backoff  []time.Duration // sleep before each retry
	Client   *http.Client
	OnAppend func(message) // transcript hook, called after every turn
}

// Run drives msgs through the loop and returns the final assistant message.
func (l *loop) Run(ctx context.Context, msgs []message) (message, error) {
	for step := 1; step <= l.MaxSteps; step++ {
		resp, err := l.chat(ctx, msgs)
		if err != nil {
			return message{}, err
		}
		if len(resp.Choices) == 0 {
			return message{}, fmt.Errorf("API returned no choices")
		}
		assistant := resp.Choices[0].Message
		assistant.Role = "assistant"
		msgs = l.append(msgs, assistant)
		if len(assistant.ToolCalls) == 0 {
			return assistant, nil // final answer
		}
		for _, tc := range assistant.ToolCalls {
			// finish ends the run: tiny models under tool_choice=required can
			// only stop by calling a tool, so this is the loop's exit hatch.
			if tc.Function.Name == "finish" {
				var args struct {
					Summary string `json:"summary"`
				}
				if err := json.Unmarshal([]byte(tc.Function.Arguments), &args); err != nil || args.Summary == "" {
					args.Summary = tc.Function.Arguments
				}
				final := message{Role: "assistant", Content: args.Summary}
				l.append(msgs, final) // transcript hook fires via OnAppend
				return final, nil
			}
			msgs = l.append(msgs, message{
				Role:       "tool",
				Content:    runTool(l.Root, tc.Function.Name, tc.Function.Arguments, l.MaxTool),
				ToolCallID: tc.ID,
				Name:       tc.Function.Name,
			})
		}
	}
	return message{}, fmt.Errorf("max-steps (%d) exhausted without a final answer", l.MaxSteps)
}

func (l *loop) append(msgs []message, m message) []message {
	msgs = append(msgs, m)
	if l.OnAppend != nil {
		l.OnAppend(m)
	}
	return msgs
}

// chat posts one request, retrying len(Backoff) times on network or non-2xx
// errors, then failing with the last error (including the response body).
func (l *loop) chat(ctx context.Context, msgs []message) (chatResponse, error) {
	body, err := json.Marshal(chatRequest{
		Model: l.Model, Messages: msgs, Tools: l.Tools, ToolChoice: "required",
	})
	if err != nil {
		return chatResponse{}, err
	}
	var lastErr error
	for attempt := 0; ; attempt++ {
		resp, err := l.post(ctx, body)
		if err == nil {
			return resp, nil
		}
		lastErr = err
		if attempt >= len(l.Backoff) {
			return chatResponse{}, lastErr
		}
		select {
		case <-time.After(l.Backoff[attempt]):
		case <-ctx.Done():
			return chatResponse{}, ctx.Err()
		}
	}
}

func (l *loop) post(ctx context.Context, body []byte) (chatResponse, error) {
	url := strings.TrimSuffix(l.BaseURL, "/") + "/chat/completions"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return chatResponse{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if l.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+l.APIKey)
	}
	resp, err := l.Client.Do(req)
	if err != nil {
		return chatResponse{}, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return chatResponse{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return chatResponse{}, fmt.Errorf("API returned %s: %s",
			resp.Status, strings.TrimSpace(string(data)))
	}
	var out chatResponse
	if err := json.Unmarshal(data, &out); err != nil {
		return chatResponse{}, fmt.Errorf("invalid JSON from API: %v", err)
	}
	return out, nil
}
