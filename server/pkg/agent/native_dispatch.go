package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
)

// NativeDispatch is one foreground turn. The caller owns the issue lifecycle.
// No provider-specific Multica hooks, instructions or permission overrides.
type NativeDispatch struct {
	Provider, Workspace, Model, Resume, Prompt string
}

// DispatchEvent deliberately excludes raw tool inputs, stderr and reasoning.
type DispatchEvent struct {
	ID       string `json:"dispatch_id"`
	Provider string `json:"provider"`
	Type     string `json:"type"`
	Session  string `json:"session,omitempty"`
	Text     string `json:"text,omitempty"`
	Input    int64  `json:"input_tokens,omitempty"`
	Output   int64  `json:"output_tokens,omitempty"`
	Elapsed  int64  `json:"elapsed_ms,omitempty"`
}

func (d NativeDispatch) args() ([]string, error) {
	if strings.TrimSpace(d.Prompt) == "" || d.Workspace == "" {
		return nil, errors.New("provide a prompt and workspace")
	}
	if d.Resume != "" && uuid.Validate(d.Resume) != nil {
		return nil, errors.New("expected a native session UUID for --resume")
	}
	if strings.HasPrefix(d.Model, "-") {
		return nil, errors.New("invalid model name")
	}
	var args []string
	switch d.Provider {
	case "codex":
		args = []string{"exec"}
		if d.Resume != "" {
			args = append(args, "resume")
		}
		args = append(args, "--json")
	case "claude":
		args = []string{"-p", "--verbose", "--output-format", "stream-json"}
		if d.Resume != "" {
			args = append(args, "--resume", d.Resume)
		}
	default:
		return nil, errors.New("provider must be codex or claude")
	}
	if d.Model != "" {
		args = append(args, "--model", d.Model)
	}
	if d.Provider == "codex" {
		if d.Resume != "" {
			args = append(args, d.Resume)
		}
		args = append(args, "-")
	}
	return args, nil
}

func (d NativeDispatch) Run(ctx context.Context, emit func(DispatchEvent) error) error {
	return d.run(ctx, NewCommand(d.Provider, nil), emit)
}

func (d NativeDispatch) run(ctx context.Context, executable Command, emit func(DispatchEvent) error) error {
	args, err := d.args()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := executable.exec(ctx, args...)
	cmd.Dir = d.Workspace
	cmd.Stdin = strings.NewReader(d.Prompt)
	cmd.Env = []string{}
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if !strings.HasPrefix(strings.ToUpper(key), "MULTICA_") && key != "CLAUDECODE" && key != "PWD" {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	start := time.Now()
	base := DispatchEvent{ID: uuid.NewString(), Provider: d.Provider, Type: "started", Session: d.Resume}
	if err := emit(base); err != nil {
		return err
	}
	reader, writer := io.Pipe()
	cmd.Stdout = writer
	done := make(chan error, 1)
	go func() {
		err := runOwned(cmd, slog.Default())
		writer.Close()
		done <- err
	}()
	result := base
	result.Type = ""
	var lastMessage string
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(nil, 8<<20)
	for scanner.Scan() {
		var events []DispatchEvent
		events, err = parseNativeEvent(base, scanner.Bytes())
		if err != nil {
			break
		}
		for _, e := range events {
			if e.Session != "" {
				base.Session = e.Session
			}
			if e.Type == "message" {
				lastMessage = e.Text
			}
			if e.Type == "completed" {
				if e.Text == "" {
					e.Text = lastMessage
				}
				result = e
				continue
			}
			if err = emit(e); err != nil {
				break
			}
		}
		if err != nil {
			break
		}
	}
	if err == nil {
		err = scanner.Err()
	}
	if err != nil {
		cancel()
	}
	reader.Close()
	processErr := <-done
	switch {
	case err != nil:
	case ctx.Err() != nil:
		err = ctx.Err()
	case processErr != nil:
		err = processErr
	case result.Type == "":
		err = errors.New("provider exited without a final result")
	}
	if err != nil {
		result = base
		result.Type = "failed"
		if errors.Is(err, context.Canceled) {
			result.Type = "cancelled"
		}
		result.Text = err.Error()
	}
	result.Elapsed = time.Since(start).Milliseconds()
	if emitErr := emit(result); emitErr != nil {
		return emitErr
	}
	return err
}

func parseNativeEvent(e DispatchEvent, line []byte) ([]DispatchEvent, error) {
	var out []DispatchEvent
	add := func(kind, text string) { e.Type = kind; e.Text = text; out = append(out, e) }
	if e.Provider == "claude" {
		var msg claudeSDKMessage
		if err := json.Unmarshal(line, &msg); err != nil {
			return nil, err
		}
		if msg.SessionID != "" {
			e.Session = msg.SessionID
		}
		switch msg.Type {
		case "system":
			if msg.Subtype == "init" {
				add("session", "")
			}
		case "assistant":
			var m struct {
				Content []struct{ Type, Name, Text string }
			}
			if err := json.Unmarshal(msg.Message, &m); err != nil {
				return nil, err
			}
			for _, part := range m.Content {
				switch part.Type {
				case "tool_use":
					add("tool", part.Name)
				case "text":
					add("message", part.Text)
				}
			}
		case "result":
			if msg.IsError || msg.Subtype != "success" || claudeTerminalReasonFailure(msg.TerminalReason, msg.ResultText) != "" || claudeRefusalFailure(msg.StopReason, false, msg.IsError, msg.ResultText) != "" {
				return nil, fmt.Errorf("claude failed (%s): %s", msg.Subtype, msg.ResultText)
			}
			if msg.Usage != nil {
				e.Input = msg.Usage.InputTokens
				e.Output = msg.Usage.OutputTokens
			}
			add("completed", msg.ResultText)
		}
		return out, nil
	}
	var msg struct {
		Type     string
		ThreadID string `json:"thread_id"`
		Item     struct {
			Type, Text string
			Changes    []struct{ Path string }
		}
		Error struct{ Message string }
		Usage struct {
			InputTokens  int64 `json:"input_tokens"`
			OutputTokens int64 `json:"output_tokens"`
		}
	}
	if err := json.Unmarshal(line, &msg); err != nil {
		return nil, err
	}
	switch msg.Type {
	case "thread.started":
		e.Session = msg.ThreadID
		add("session", "")
	case "item.started", "item.completed":
		switch msg.Item.Type {
		case "agent_message":
			if msg.Type == "item.completed" {
				add("message", msg.Item.Text)
			}
		case "file_change":
			if msg.Type == "item.completed" {
				for _, change := range msg.Item.Changes {
					add("file", change.Path)
				}
			}
		case "command_execution", "mcp_tool_call", "web_search":
			add("tool", msg.Item.Type+" "+strings.TrimPrefix(msg.Type, "item."))
		}
	case "turn.failed":
		return nil, fmt.Errorf("codex failed: %s", msg.Error.Message)
	case "turn.completed":
		e.Input = msg.Usage.InputTokens
		e.Output = msg.Usage.OutputTokens
		add("completed", "")
	}
	return out, nil
}
