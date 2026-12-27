// Package provider implements a minimal OpenAI-compatible chat completions client
// with streaming and tool calls.
package provider

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
)

type FunctionDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Parameters  map[string]any `json:"parameters,omitempty"`
}

type Tool struct {
	Type     string      `json:"type"`
	Function FunctionDef `json:"function"`
}

type FunctionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type ToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function FunctionCall `json:"function"`
}

type Message struct {
	Role       string
	Content    string
	Reasoning  string
	ToolCalls  []ToolCall
	ToolCallID string
	Name       string
}

type Usage struct {
	InputTokens  int `json:"prompt_tokens"`
	OutputTokens int `json:"completion_tokens"`
}

type Request struct {
	Model        string
	Messages     []Message
	Tools        []Tool
	MaxOutput    int
	Temperature  *float64
	ExtraHeaders map[string]string
}

type Response struct {
	Message Message
	Usage   Usage
}

type DeltaFunc func(content, reasoning string)

type APIError struct {
	Status int
	Body   string
}

func (e *APIError) Error() string {
	body := e.Body
	if len(body) > 600 {
		body = body[:600] + "..."
	}
	return fmt.Sprintf("provider HTTP %d: %s", e.Status, strings.TrimSpace(body))
}

type Client struct {
	BaseURL string
	APIKey  string
	HTTP    *http.Client
	Headers map[string]string
}

func New(baseURL, apiKey string) *Client {
	return &Client{
		BaseURL: strings.TrimRight(baseURL, "/"),
		APIKey:  apiKey,
		HTTP:    &http.Client{Timeout: 0}, // per-request timeout via context
	}
}

func (m Message) wire() map[string]any {
	obj := map[string]any{"role": m.Role, "content": m.Content}
	if m.Role == "tool" {
		obj["tool_call_id"] = m.ToolCallID
		if m.Name != "" {
			obj["name"] = m.Name
		}
		return obj
	}
	if len(m.ToolCalls) > 0 {
		obj["tool_calls"] = m.ToolCalls
	}
	return obj
}

type chunk struct {
	Choices []struct {
		Delta struct {
			Content          string `json:"content"`
			ReasoningContent string `json:"reasoning_content"`
			ToolCalls        []struct {
				Index    int    `json:"index"`
				ID       string `json:"id"`
				Type     string `json:"type"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
	} `json:"usage"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func retryableStatus(s int) bool {
	return s == 429 || s == 408 || s == 500 || s == 502 || s == 503 || s == 504
}

// Stream sends the request and streams the response. onDelta may be nil.
func (c *Client) Stream(ctx context.Context, req Request, onDelta DeltaFunc) (Response, error) {
	var zero Response
	bodyObj := map[string]any{
		"model":         req.Model,
		"messages":      wireMessages(req.Messages),
		"stream":        true,
		"stream_options": map[string]any{"include_usage": true},
	}
	if len(req.Tools) > 0 {
		bodyObj["tools"] = req.Tools
	}
	if req.MaxOutput > 0 {
		bodyObj["max_tokens"] = req.MaxOutput
	}
	if req.Temperature != nil {
		bodyObj["temperature"] = *req.Temperature
	}
	payload, err := json.Marshal(bodyObj)
	if err != nil {
		return zero, err
	}

	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			// backoff only before any token was received (the whole request is retried)
			select {
			case <-ctx.Done():
				return zero, ctx.Err()
			case <-time.After(time.Duration(1<<(attempt-1)) * time.Second):
			}
		}
		resp, err := c.doOnce(ctx, req, payload, onDelta)
		if err == nil {
			return resp, nil
		}
		lastErr = err
		var apiErr *APIError
		if errors.As(err, &apiErr) {
			if !retryableStatus(apiErr.Status) {
				return zero, err
			}
		} else if ctx.Err() != nil {
			return zero, err
		}
	}
	return zero, lastErr
}

func (c *Client) doOnce(ctx context.Context, req Request, payload []byte, onDelta DeltaFunc) (Response, error) {
	var zero Response
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/chat/completions", bytes.NewReader(payload))
	if err != nil {
		return zero, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")
	if c.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	for k, v := range c.Headers {
		httpReq.Header.Set(k, v)
	}
	for k, v := range req.ExtraHeaders {
		httpReq.Header.Set(k, v)
	}

	resp, err := c.HTTP.Do(httpReq)
	if err != nil {
		return zero, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		return zero, &APIError{Status: resp.StatusCode, Body: string(b)}
	}

	msg := Message{Role: "assistant"}
	var usage Usage
	calls := map[int]*ToolCall{}
	var order []int

	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(line[len("data:"):])
		if data == "" {
			continue
		}
		if data == "[DONE]" {
			break
		}
		var ch chunk
		if err := json.Unmarshal([]byte(data), &ch); err != nil {
			return zero, fmt.Errorf("bad stream chunk: %w", err)
		}
		if ch.Error != nil {
			return zero, fmt.Errorf("provider stream error: %s", ch.Error.Message)
		}
		if ch.Usage != nil {
			usage = Usage{InputTokens: ch.Usage.PromptTokens, OutputTokens: ch.Usage.CompletionTokens}
		}
		for _, choice := range ch.Choices {
			d := choice.Delta
			if d.Content != "" {
				msg.Content += d.Content
				if onDelta != nil {
					onDelta(d.Content, "")
				}
			}
			if d.ReasoningContent != "" {
				msg.Reasoning += d.ReasoningContent
				if onDelta != nil {
					onDelta("", d.ReasoningContent)
				}
			}
			for _, tc := range d.ToolCalls {
				cur := calls[tc.Index]
				if cur == nil {
					cur = &ToolCall{Type: "function"}
					calls[tc.Index] = cur
					order = append(order, tc.Index)
				}
				if tc.ID != "" {
					cur.ID = tc.ID
				}
				if tc.Type != "" {
					cur.Type = tc.Type
				}
				if tc.Function.Name != "" {
					cur.Function.Name += tc.Function.Name
				}
				cur.Function.Arguments += tc.Function.Arguments
			}
		}
	}
	if err := sc.Err(); err != nil {
		return zero, fmt.Errorf("stream read: %w", err)
	}
	sort.Ints(order)
	for _, idx := range order {
		c := calls[idx]
		if c.ID == "" {
			c.ID = fmt.Sprintf("call_%d", idx)
		}
		msg.ToolCalls = append(msg.ToolCalls, *c)
	}
	return Response{Message: msg, Usage: usage}, nil
}

func wireMessages(ms []Message) []map[string]any {
	out := make([]map[string]any, 0, len(ms))
	for _, m := range ms {
		out = append(out, m.wire())
	}
	return out
}

// ListModels calls GET /models and returns the raw decoded JSON (used by doctor/init).
func (c *Client) ListModels(ctx context.Context) (map[string]any, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+"/models", nil)
	if err != nil {
		return nil, err
	}
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	for k, v := range c.Headers {
		req.Header.Set(k, v)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, &APIError{Status: resp.StatusCode, Body: string(body)}
	}
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, err
	}
	return out, nil
}
