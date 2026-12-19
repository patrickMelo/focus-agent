package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

type Message struct {
	Role       string     `json:"role"` // system, user, assistant, tool
	Content    string     `json:"content"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`   // assistant only
	ToolCallID string     `json:"tool_call_id,omitempty"` // tool only

	// Images the message carries, kept in .focus/images: pasted with a user
	// message, or read by focus__read into a tool result.
	Images []ImageRef `json:"images,omitempty"`

	// The reasoning before an assistant message. The record keeps it; it is
	// sent back only within its turn, as wireMessages says.
	Thinking string `json:"-"`
}

type ToolCall struct {
	ID        string
	Name      string
	Arguments string // raw JSON, parsed by tools.go
}

// The API nests name and arguments under "function"; ToolCall stays flat for
// the rest of the program.
type wireToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

func (call ToolCall) MarshalJSON() ([]byte, error) {
	var wire wireToolCall

	wire.ID = call.ID
	wire.Type = "function"
	wire.Function.Name = call.Name
	wire.Function.Arguments = call.Arguments

	return json.Marshal(wire)
}

func (call *ToolCall) UnmarshalJSON(data []byte) error {
	var wire wireToolCall

	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}

	call.ID = wire.ID
	call.Name = wire.Function.Name
	call.Arguments = wire.Function.Arguments

	return nil
}

type Delta struct {
	Reasoning bool // true: thinking text, false: answer text
	Text      string

	// Set instead of the text while llama.cpp reads the prompt, before the
	// reply starts.
	Progress *PromptProgress

	// Set instead of the text when the model starts writing a tool call,
	// which arrives whole only when it is done.
	ToolName string
}

// PromptProgress is how far the server has read a prompt: of Total tokens,
// Cached were kept from the last request and Processed are done, cached
// ones included.
type PromptProgress struct {
	Total     int `json:"total"`
	Cached    int `json:"cached"`
	Processed int `json:"processed"`
}

type Usage struct {
	PromptTokens     int     `json:"prompt_tokens"` // whole prompt, cached part included
	CachedTokens     int     `json:"cached_tokens"`
	CompletionTokens int     `json:"completion_tokens"`
	TokensPerSecond  float64 `json:"tokens_per_second"`

	// Why the reply ended, as the server says: "length" when it reached
	// the reply limit.
	FinishReason string `json:"-"`
}

type Request struct {
	Messages    []Message
	Tools       []json.RawMessage // schemas owned by tools.go
	Thinking    bool
	Temperature *float64 // nil leaves it to the server

	// The template's reasoning level, such as low or high; empty sends none.
	ReasoningEffort string

	// Reads a message's image as a data: URL. Nil for a model that cannot
	// see, which gets a line describing each image instead.
	LoadImage func(ImageRef) (string, error)

	MaxTokens int // limit on the reply; zero means no limit

	// The server slot to use, so that the main conversation and a subagent
	// each keep their own cache. Without IsSlotPinned the server chooses.
	IsSlotPinned bool
	Slot         int
}

type Client struct {
	BaseURL string // read and changed through address and SetAddress once in use

	mutex sync.Mutex
}

func (client *Client) address() string {
	client.mutex.Lock()
	defer client.mutex.Unlock()

	return client.BaseURL
}

// SetAddress points the client at another model server, as when the user
// trusts a folder whose config names one, or changes it on the page.
func (client *Client) SetAddress(address string) {
	client.mutex.Lock()
	defer client.mutex.Unlock()

	client.BaseURL = strings.TrimRight(address, "/")
}

type streamChunk struct {
	Choices []struct {
		Delta struct {
			Content   string `json:"content"`
			Reasoning string `json:"reasoning_content"`
			ToolCalls []struct {
				Index int `json:"index"`
				wireToolCall
			} `json:"tool_calls"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
		Details          struct {
			CachedTokens int `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
	} `json:"usage"`
	Timings *struct {
		PredictedPerSecond float64 `json:"predicted_per_second"`
	} `json:"timings"`
	PromptProgress *struct {
		Total     int `json:"total"`
		Cache     int `json:"cache"`
		Processed int `json:"processed"`
	} `json:"prompt_progress"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// maxToolCallsPerReply is far more tool calls than any model makes in one
// reply.
const maxToolCallsPerReply = 256

// send makes one request to the model server, with body sent as JSON when
// there is one. label names the request in its errors.
func (client *Client) send(ctx context.Context, method, path string, body any, label string) (*http.Response, error) {
	var reader io.Reader

	if body != nil {
		data, err := json.Marshal(body)

		if err != nil {
			return nil, fmt.Errorf("encode %s: %w", label, err)
		}

		reader = bytes.NewReader(data)
	}

	httpRequest, err := http.NewRequestWithContext(ctx, method, client.address()+path, reader)

	if err != nil {
		return nil, fmt.Errorf("build %s: %w", label, err)
	}

	if body != nil {
		httpRequest.Header.Set("Content-Type", "application/json")
	}

	response, err := http.DefaultClient.Do(httpRequest)

	if err != nil {
		return nil, fmt.Errorf("%s: %w", label, err)
	}

	return response, nil
}

// sendExpectingOK is send for a request that must succeed. An answer other
// than 200 becomes an error with the server's own words, which say what it
// refused.
func (client *Client) sendExpectingOK(ctx context.Context, method, path string, body any, label string) (*http.Response, error) {
	response, err := client.send(ctx, method, path, body, label)

	if err != nil || response.StatusCode == http.StatusOK {
		return response, err
	}

	defer response.Body.Close()

	errorBody, _ := io.ReadAll(io.LimitReader(response.Body, 4096))

	if text := strings.TrimSpace(string(errorBody)); text != "" {
		return nil, fmt.Errorf("%s: %s: %s", label, response.Status, text)
	}

	return nil, fmt.Errorf("%s: %s", label, response.Status)
}

// Chat sends one request and streams the reply. Text is passed to onDelta as
// it arrives; the returned Message holds the answer and complete tool calls,
// never the reasoning. On error (including cancellation) the Message holds
// whatever was received so far.
func (client *Client) Chat(ctx context.Context, request Request, onDelta func(Delta)) (Message, Usage, error) {
	message := Message{Role: "assistant"}
	var usage Usage

	templateArguments := map[string]any{"enable_thinking": request.Thinking}

	// Some templates refuse a level with thinking off, as a conflict.
	if request.ReasoningEffort != "" && request.Thinking {
		templateArguments["reasoning_effort"] = request.ReasoningEffort
	}

	requestFields := map[string]any{
		"messages":             wireMessages(request.Messages, request.LoadImage),
		"stream":               true,
		"stream_options":       map[string]any{"include_usage": true},
		"chat_template_kwargs": templateArguments,

		// llama.cpp then says how far it has read the prompt, which can take
		// a minute when the cache is lost. Other servers ignore it.
		"return_progress": true,
	}

	if request.Temperature != nil {
		requestFields["temperature"] = *request.Temperature
	}

	// llama.cpp parses one call per reply unless asked for more, and a
	// small model then takes a round for each file it reads.
	if len(request.Tools) > 0 {
		requestFields["tools"] = request.Tools
		requestFields["parallel_tool_calls"] = true
	}

	if request.MaxTokens > 0 {
		requestFields["max_tokens"] = request.MaxTokens
	}

	if request.IsSlotPinned {
		requestFields["id_slot"] = request.Slot
	}

	response, err := client.sendExpectingOK(ctx, http.MethodPost, "/v1/chat/completions", requestFields, "chat request")

	if err != nil {
		return message, usage, err
	}

	defer response.Body.Close()

	var content strings.Builder

	// A call's arguments come a few characters at a time, so they are
	// gathered in builders: adding to a string copies all of it each time.
	var argumentBuilders []*strings.Builder

	// Every way out returns the text that arrived, also with an error.
	finish := func(err error) (Message, Usage, error) {
		message.Content = content.String()

		for position, arguments := range argumentBuilders {
			message.ToolCalls[position].Arguments = arguments.String()
		}

		return message, usage, err
	}

	scanner := bufio.NewScanner(response.Body)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)

	for scanner.Scan() {
		data, isData := strings.CutPrefix(scanner.Text(), "data: ")

		if !isData {
			continue
		}

		if data == "[DONE]" {
			break
		}

		var chunk streamChunk

		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			return finish(fmt.Errorf("decode stream chunk: %w", err))
		}

		if chunk.Error != nil {
			return finish(fmt.Errorf("server error: %s", chunk.Error.Message))
		}

		if chunk.Usage != nil {
			usage.PromptTokens = chunk.Usage.PromptTokens
			usage.CachedTokens = chunk.Usage.Details.CachedTokens
			usage.CompletionTokens = chunk.Usage.CompletionTokens
		}

		if chunk.Timings != nil {
			usage.TokensPerSecond = chunk.Timings.PredictedPerSecond
		}

		if progress := chunk.PromptProgress; progress != nil {
			onDelta(Delta{Progress: &PromptProgress{Total: progress.Total, Cached: progress.Cache, Processed: progress.Processed}})
		}

		for _, choice := range chunk.Choices {
			delta := choice.Delta

			if choice.FinishReason != "" {
				usage.FinishReason = choice.FinishReason
			}

			if delta.Reasoning != "" {
				onDelta(Delta{Reasoning: true, Text: delta.Reasoning})
			}

			if delta.Content != "" {
				content.WriteString(delta.Content)
				onDelta(Delta{Text: delta.Content})
			}

			// A tool call arrives in fragments: id and name first, then the
			// arguments a few characters at a time, all keyed by index.
			for _, fragment := range delta.ToolCalls {
				// The index comes from the server: a negative one would
				// crash Focus, and a huge one fill its memory.
				if fragment.Index < 0 || fragment.Index >= maxToolCallsPerReply {
					return finish(fmt.Errorf("the model server sent a tool call numbered %d; a reply has at most %d", fragment.Index, maxToolCallsPerReply))
				}

				for len(message.ToolCalls) <= fragment.Index {
					message.ToolCalls = append(message.ToolCalls, ToolCall{})
					argumentBuilders = append(argumentBuilders, &strings.Builder{})
				}

				toolCall := &message.ToolCalls[fragment.Index]

				if toolCall.Name == "" && fragment.Function.Name != "" {
					onDelta(Delta{ToolName: fragment.Function.Name})
				}

				if fragment.ID != "" {
					toolCall.ID = fragment.ID
				}

				toolCall.Name += fragment.Function.Name
				argumentBuilders[fragment.Index].WriteString(fragment.Function.Arguments)
			}
		}
	}

	if err := scanner.Err(); err != nil {
		return finish(fmt.Errorf("read stream: %w", err))
	}

	return finish(nil)
}

// How long counting the prompt's parts may hold up the start of a turn.
const tokenizeTimeout = 5 * time.Second

// Tokenize asks the server how many tokens the text is, as its model reads
// it.
func (client *Client) Tokenize(ctx context.Context, text string) (int, error) {
	response, err := client.sendExpectingOK(ctx, http.MethodPost, "/tokenize", map[string]string{"content": text}, "tokenize request")

	if err != nil {
		return 0, err
	}

	defer response.Body.Close()

	var result struct {
		Tokens []json.RawMessage `json:"tokens"`
	}

	if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
		return 0, fmt.Errorf("decode tokenize: %w", err)
	}

	return len(result.Tokens), nil
}

// SlotAction saves a slot's cache to a file in the server's
// --slot-save-path, or restores it from there. A server started without
// that option refuses.
func (client *Client) SlotAction(ctx context.Context, slot int, action, fileName string) error {
	label := "slot " + action
	response, err := client.sendExpectingOK(ctx, http.MethodPost, fmt.Sprintf("/slots/%d?action=%s", slot, action), map[string]string{"filename": fileName}, label)

	if err != nil {
		return err
	}

	response.Body.Close()

	return nil
}

// CanSaveSlots asks whether the server was started with --slot-save-path.
// It asks to restore a file name the server refuses before it looks at any
// slot: 400 says the option is set, 501 that it is not. Anything else, or
// no answer, leaves it unknown.
func (client *Client) CanSaveSlots(ctx context.Context) (canSave bool, isKnown bool) {
	response, err := client.send(ctx, http.MethodPost, "/slots/0?action=restore", map[string]string{"filename": "../focus-probe"}, "slot probe")

	if err != nil {
		return false, false
	}

	response.Body.Close()

	switch response.StatusCode {
	case http.StatusBadRequest:
		return true, true
	case http.StatusNotImplemented:
		return false, true
	}

	return false, false
}

// thinkingSentFrom is where the reasoning sent back starts: after the last
// user message, so within the turn, as the templates of thinking models
// show it. The model then keeps its plan from one tool call to the next,
// and the server's cache matches what it wrote. Reasoning of earlier turns
// is never sent: the templates leave it out, and it would fill the context.
func thinkingSentFrom(messages []Message) int {
	for position := len(messages) - 1; position >= 0; position-- {
		if messages[position].Role == "user" {
			return position + 1
		}
	}

	return 0
}

// wireMessages puts the messages in the form the model server takes: a
// message with images has its text and the images as parts of its content.
// An image that cannot be read, or that the model cannot see, becomes a
// line that says what it was.
func wireMessages(messages []Message, loadImage func(ImageRef) (string, error)) []any {
	wired := make([]any, 0, len(messages))
	thinkingFrom := thinkingSentFrom(messages)

	for position, message := range messages {
		sendsThinking := position >= thinkingFrom && message.Thinking != ""

		if len(message.Images) == 0 && !sendsThinking {
			wired = append(wired, message)
			continue
		}

		parts := []map[string]any{}
		text := message.Content

		for _, ref := range message.Images {
			url := ""

			if loadImage != nil {
				url, _ = loadImage(ref)
			}

			if url == "" {
				text += "\n" + describeImage(ref)
				continue
			}

			parts = append(parts, map[string]any{"type": "image_url", "image_url": map[string]string{"url": url}})
		}

		fields := map[string]any{"role": message.Role, "content": text}

		if len(parts) > 0 {
			fields["content"] = append([]map[string]any{{"type": "text", "text": text}}, parts...)
		}

		if len(message.ToolCalls) > 0 {
			fields["tool_calls"] = message.ToolCalls
		}

		if message.ToolCallID != "" {
			fields["tool_call_id"] = message.ToolCallID
		}

		if sendsThinking {
			fields["reasoning_content"] = message.Thinking
		}

		wired = append(wired, fields)
	}

	return wired
}

// ServerInfo is what the server says of itself and its model, which the
// page's model tag and popup show too.
type ServerInfo struct {
	ModelName   string `json:"name"`
	ContextSize int    `json:"context_size"` // the context window, in tokens, the server was started with
	SlotCount   int    `json:"slots"`        // how many conversations the server keeps at once; zero when it does not say

	// The server unloaded the model after a while unused, and loads it
	// again for the next request, which then takes long.
	IsSleeping bool `json:"sleeping"`

	// The model's chat template has no place for tools, so the model never
	// sees them. False when the server does not say, as older ones do not.
	LacksTools bool `json:"lacks_tools"`

	// For the model popup on the page.
	ModelType    string   `json:"type"`          // its quantization, such as Q4_0
	Build        string   `json:"build"`         // the server's build, such as b12977-1579b02545
	CanSee       bool     `json:"vision"`        // the model takes images
	EffortLevels []string `json:"effort_levels"` // the reasoning levels its template takes; none when it takes none
}

// ServerInfo asks the server which model it runs and how large its context is.
func (client *Client) ServerInfo(ctx context.Context) (ServerInfo, error) {
	var info ServerInfo

	response, err := client.sendExpectingOK(ctx, http.MethodGet, "/props", nil, "props request")

	if err != nil {
		return info, err
	}

	defer response.Body.Close()

	var properties struct {
		ModelAlias string `json:"model_alias"`
		ModelPath  string `json:"model_path"`
		TotalSlots int    `json:"total_slots"`
		IsSleeping bool   `json:"is_sleeping"`
		ModelType  string `json:"model_ftype"`
		Build      string `json:"build_info"`
		Modalities struct {
			Vision bool `json:"vision"`
		} `json:"modalities"`
		Settings struct {
			ContextSize int `json:"n_ctx"`
		} `json:"default_generation_settings"`
		TemplateCapabilities struct {
			SupportsTools   *bool    `json:"supports_tools"`
			SupportsEffort  bool     `json:"supports_reasoning_effort"`
			EffortLevels    []string `json:"reasoning_effort_levels"`
			RejectedEfforts []string `json:"reasoning_effort_rejected"`
		} `json:"chat_template_caps"`
	}

	if err := json.NewDecoder(response.Body).Decode(&properties); err != nil {
		return info, fmt.Errorf("decode props: %w", err)
	}

	info.ContextSize = properties.Settings.ContextSize
	info.SlotCount = properties.TotalSlots
	info.ModelName = properties.ModelAlias
	info.IsSleeping = properties.IsSleeping
	info.ModelType = properties.ModelType
	info.Build = properties.Build
	info.CanSee = properties.Modalities.Vision

	if properties.TemplateCapabilities.SupportsEffort {
		for _, level := range properties.TemplateCapabilities.EffortLevels {
			if !slices.Contains(properties.TemplateCapabilities.RejectedEfforts, level) {
				info.EffortLevels = append(info.EffortLevels, level)
			}
		}
	}

	info.LacksTools = properties.TemplateCapabilities.SupportsTools != nil && !*properties.TemplateCapabilities.SupportsTools

	// A server that names neither would otherwise get the model name ".".
	if info.ModelName == "" && properties.ModelPath != "" {
		info.ModelName = filepath.Base(properties.ModelPath)
	}

	return info, nil
}
