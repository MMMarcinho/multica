package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
)

const testDispatchSession = "b3da7835-54a5-42a0-845e-3ae643cf4598"

// Use the test executable as a deterministic provider, never a CLI from PATH.
func TestDispatchFixture(t *testing.T) {
	scenario := os.Getenv("TEST_NATIVE_SCENARIO")
	if scenario == "" {
		return
	}
	input, _ := io.ReadAll(os.Stdin)
	if string(input) != "--my task\nwithout a prefix" || os.Getenv("MULTICA_TOKEN") != "" || os.Getenv("MULTICA_DISPATCH_RELAY") != "" {
		os.Exit(3)
	}
	fmt.Println(`{"type":"thread.started","thread_id":"` + testDispatchSession + `"}`)
	switch scenario {
	case "success":
		fmt.Println(`{"type":"item.started","item":{"type":"command_execution","command":"private"}}`)
		fmt.Println(`{"type":"item.completed","item":{"type":"file_change","changes":[{"path":"example.go"}]}}`)
		fmt.Println(`{"type":"item.completed","item":{"type":"agent_message","text":"done"}}`)
		fmt.Println(`{"type":"turn.completed","usage":{"input_tokens":11,"output_tokens":4}}`)
	case "failure":
		fmt.Println(`{"type":"turn.failed","error":{"message":"no access"}}`)
	case "malformed":
		fmt.Println("not JSON")
	case "exit":
		fmt.Println(`{"type":"turn.completed"}`)
		os.Exit(4)
	case "cancel":
		for {
			fmt.Println(`{"type":"progress"}`)
		}
	}
	os.Exit(0)
}

func TestNativeDispatch(t *testing.T) {
	for _, scenario := range []string{"success", "failure", "malformed", "exit", "empty", "cancel"} {
		t.Run(scenario, func(t *testing.T) {
			t.Setenv("TEST_NATIVE_SCENARIO", scenario)
			t.Setenv("MULTICA_TOKEN", "private")
			t.Setenv("MULTICA_DISPATCH_RELAY", "private")
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			d := NativeDispatch{Provider: "codex", Workspace: t.TempDir(), Prompt: "--my task\nwithout a prefix"}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var kinds []string
			var last DispatchEvent
			err = d.run(ctx, NewCommand(exe, []string{"-test.run=^TestDispatchFixture$", "--"}), func(e DispatchEvent) error {
				if e.ID == "" || (last.ID != "" && last.ID != e.ID) || strings.Contains(e.Text, "private") {
					t.Errorf("unexpected event: %+v", e)
				}
				kinds = append(kinds, e.Type)
				last = e
				if scenario == "cancel" && e.Type == "session" {
					cancel()
				}
				return nil
			})
			switch scenario {
			case "success":
				if err != nil || !slices.Equal(kinds, []string{"started", "session", "tool", "file", "message", "completed"}) || last.Input != 11 || last.Output != 4 || last.Session != testDispatchSession {
					t.Fatalf("%v %+v %v", kinds, last, err)
				}
			case "cancel":
				if !errors.Is(err, context.Canceled) || last.Type != "cancelled" {
					t.Fatalf("%v %v", kinds, err)
				}
			default:
				if err == nil || last.Type != "failed" || slices.Contains(kinds, "completed") {
					t.Fatalf("%v %v", kinds, err)
				}
			}
		})
	}
}

func TestNativeDispatchArguments(t *testing.T) {
	for provider, want := range map[string][]string{
		"codex":  {"exec", "resume", "--json", "--model", "sample", testDispatchSession, "-"},
		"claude": {"-p", "--verbose", "--output-format", "stream-json", "--resume", testDispatchSession, "--model", "sample"},
	} {
		d := NativeDispatch{Provider: provider, Workspace: ".", Model: "sample", Resume: testDispatchSession, Prompt: "hello"}
		got, err := d.args()
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("%v: %v", got, err)
		}
		d.Resume = "--last"
		if _, err := d.args(); err == nil {
			t.Fatal("accepted invalid session")
		}
	}
}

func TestNativeDispatchClaude(t *testing.T) {
	e := DispatchEvent{Provider: "claude"}
	events, err := parseNativeEvent(e, []byte(`{"type":"assistant","message":{"content":[{"type":"thinking","text":"private"},{"type":"tool_use","name":"Edit"},{"type":"text","text":"done"}]}}`))
	if err != nil || len(events) != 2 || events[0].Text != "Edit" || events[1].Text != "done" {
		t.Fatalf("%v %v", events, err)
	}
	events, err = parseNativeEvent(e, []byte(`{"type":"result","subtype":"success","usage":{"input_tokens":10,"output_tokens":5}}`))
	if err != nil || len(events) != 1 || events[0].Input != 10 || events[0].Output != 5 {
		t.Fatalf("%v %v", events, err)
	}
	if _, err = parseNativeEvent(e, []byte(`{"type":"result","is_error":true}`)); err == nil {
		t.Fatal("accepted error result")
	}
}
