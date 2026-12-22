package daemon

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/pkg/agent"
)

type dispatchBackend struct {
	address string
}

func (b dispatchBackend) Execute(ctx context.Context, _ string, _ agent.ExecOptions) (*agent.Session, error) {
	messages := make(chan agent.Message)
	results := make(chan agent.Result, 1)
	go func() {
		defer close(messages)
		e := agent.DispatchEvent{ID: uuid.NewString(), Provider: "codex", Session: "private-session"}
		for _, kind := range []string{"started", "tool", "message", "completed"} {
			e.Type = kind
			e.Text = "private"
			if kind == "tool" {
				e.Text = "command_execution"
			}
			if kind == "completed" {
				e.Text = "Review complete"
			}
			if err := ReportDispatchProgress(ctx, b.address, e); err != nil {
				results <- agent.Result{Status: "failed", Error: err.Error()}
				return
			}
		}
		results <- agent.Result{Status: "completed"}
	}()
	return &agent.Session{Messages: messages, Result: results}, nil
}

func TestNativeDispatchParentTranscript(t *testing.T) {
	r, err := newDispatchRelay()
	if err != nil {
		t.Fatal(err)
	}
	defer r.close()
	ctx := context.WithValue(t.Context(), dispatchRelayKey{}, r)
	host, _, _ := strings.Cut(r.address, " ")
	if err := ReportDispatchProgress(ctx, host+" wrong", agent.DispatchEvent{ID: uuid.NewString(), Provider: "codex", Type: "started"}); err == nil {
		t.Fatal("accepted wrong token")
	}
	var mu sync.Mutex
	var got []TaskMessageData
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/api/daemon/tasks/parent/messages" {
			t.Errorf("unexpected path %s", req.URL.Path)
		}
		var batch struct{ Messages []TaskMessageData }
		if err := json.NewDecoder(req.Body).Decode(&batch); err != nil {
			t.Error(err)
		}
		mu.Lock()
		got = append(got, batch.Messages...)
		mu.Unlock()
		w.Write([]byte("{}"))
	}))
	defer srv.Close()
	d := &Daemon{client: NewClient(srv.URL), logger: slog.Default()}
	result, _, err := d.executeAndDrain(ctx, dispatchBackend{r.address}, "", agent.ExecOptions{}, d.logger, "parent", "", new(atomic.Int32))
	if err != nil || result.Status != "completed" {
		t.Fatalf("%+v %v", result, err)
	}
	mu.Lock()
	defer mu.Unlock()
	data, _ := json.Marshal(got)
	if len(got) != 3 || !strings.Contains(got[2].Output, "Review complete") {
		t.Fatalf("missing dispatch result: %s", data)
	}
	if len(got) != 3 || got[0].Type != "tool_use" || got[0].CallID == "" || got[0].CallID != got[2].CallID || got[2].Type != "tool_result" || !strings.Contains(got[1].Content, "command_execution") || strings.Contains(string(data), "private") {
		t.Fatalf("unexpected transcript %s", data)
	}
	for i, row := range got {
		if row.Seq != i+1 {
			t.Fatalf("unexpected sequence: %s", data)
		}
	}
}
