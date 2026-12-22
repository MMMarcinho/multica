package daemon

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/pkg/agent"
	"github.com/multica-ai/multica/server/pkg/redact"
)

// One ephemeral listener per opted-in parent run. It accepts progress only:
// no execution, task selection, credentials or access to other runs.
type dispatchRelayKey struct{}
type dispatchRelay struct {
	address  string
	messages chan TaskMessageData
	server   *http.Server
}

func (r *dispatchRelay) close() { r.server.Close() }

func newDispatchRelay() (*dispatchRelay, error) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	secret := rand.Text()
	r := &dispatchRelay{address: ln.Addr().String() + " " + secret, messages: make(chan TaskMessageData)}
	r.server = &http.Server{ReadTimeout: 3 * time.Second, WriteTimeout: 4 * time.Second, MaxHeaderBytes: 4096, Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost || req.Header.Get("Authorization") != "Bearer "+secret {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		var e agent.DispatchEvent
		// Allow for JSON escaping of a bounded tool result preview.
		if json.NewDecoder(http.MaxBytesReader(w, req.Body, 8*toolOutputPreviewBudget)).Decode(&e) != nil || uuid.Validate(e.ID) != nil || (e.Provider != "codex" && e.Provider != "claude") {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		prefix := "Native " + e.Provider + " [" + e.ID[:8] + "] "
		row := TaskMessageData{CallID: "dispatch:" + e.ID, Tool: "NativeDispatch"}
		switch e.Type {
		case "started":
			row.Type = "tool_use"
			row.Input = map[string]any{"provider": e.Provider, "dispatch_id": e.ID}
		case "failed", "cancelled", "completed":
			row.Type = "tool_result"
			summary := fmt.Sprintf("%s%s in %d ms", prefix, e.Type, e.Elapsed)
			if e.Input != 0 || e.Output != 0 {
				summary += fmt.Sprintf(" · %d input / %d output tokens", e.Input, e.Output)
			}
			preview, truncated := toolOutputPreview(summary + "\n" + redact.Text(e.Text))
			row.Output, row.OutputTruncated = preview, &truncated
		case "tool", "file":
			row = TaskMessageData{Type: "text", Content: prefix + e.Type + " " + redact.Text(strings.Join(strings.Fields(e.Text), " ")) + "\n\n"}
		default:
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		select {
		case r.messages <- row:
			w.WriteHeader(http.StatusNoContent)
		case <-req.Context().Done():
		case <-time.After(2 * time.Second):
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	})}
	go r.server.Serve(ln)
	return r, nil
}

// ReportDispatchProgress leaves intermediate model text and session IDs on the CLI.
// A lost relay must not fail (and thereby retry) an otherwise successful turn.
func ReportDispatchProgress(ctx context.Context, address string, e agent.DispatchEvent) error {
	if address == "" || e.Type == "message" || e.Type == "session" {
		return nil
	}
	host, secret, _ := strings.Cut(address, " ")
	addr, err := netip.ParseAddrPort(host)
	if err != nil || !addr.Addr().IsLoopback() || secret == "" {
		return errors.New("invalid dispatch relay")
	}
	// The summary added on receipt guarantees an over-budget preview
	// remains marked truncated, even after this first local bound.
	e.Text, _ = toolOutputPreview(redact.Text(e.Text))
	e.Session = ""
	data, err := json.Marshal(e)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+addr.String()+"/", bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+secret)
	transport := &http.Transport{DisableKeepAlives: true}
	client := http.Client{Transport: transport, Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("dispatch relay returned %s", resp.Status)
	}
	return nil
}
