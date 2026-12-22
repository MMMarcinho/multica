package main

import (
	"strings"
	"testing"
)

func TestNativeDispatchCommand(t *testing.T) {
	cmd, _, err := rootCmd.Find([]string{"agent", "dispatch"})
	if err != nil || cmd.CommandPath() != "multica agent dispatch" {
		t.Fatalf("command registration: %v %v", cmd, err)
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--provider", "codex", "--workspace", "."}, "required flag"},
		{[]string{"--provider", "unknown", "--workspace", t.TempDir(), "--prompt", "text"}, "unknown provider"},
		{[]string{"--provider", "codex", "--workspace", t.TempDir(), "--prompt", "text", "--resume", "bad"}, "session UUID"},
	} {
		c := newDispatchCommand()
		c.SilenceUsage = true
		c.SilenceErrors = true
		c.SetArgs(tc.args)
		if err := c.Execute(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("expected %s, got %v", tc.want, err)
		}
	}
}
