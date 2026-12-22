package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/daemon"
	"github.com/multica-ai/multica/server/internal/daemon/execenv"
	"github.com/multica-ai/multica/server/pkg/agent"
	"github.com/multica-ai/multica/server/pkg/redact"
)

func init() { agentCmd.AddCommand(newDispatchCommand()) }

func newDispatchCommand() *cobra.Command {
	var d agent.NativeDispatch
	cmd := &cobra.Command{
		Use: "dispatch", Short: "Run a native Codex or Claude Code turn and stream JSON lines",
		Long: "Run a local provider in a trusted checkout with its own permissions and configuration. No Multica agent is created. Use a separate checkout if the parent has injected instructions. Ctrl+C cancels the turn.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			dir, err := filepath.Abs(d.Workspace)
			if err != nil {
				return err
			}
			dir, err = filepath.EvalSymlinks(dir)
			if err != nil {
				return err
			}
			if err := execenv.CheckNativeWorkspace(dir, d.Provider); err != nil {
				return err
			}
			d.Workspace = dir
			ctx, stop := notifyShutdownContext(cmd.Context())
			defer stop()
			enc := json.NewEncoder(cmd.OutOrStdout())
			relay := os.Getenv("MULTICA_DISPATCH_RELAY")
			return d.Run(ctx, func(e agent.DispatchEvent) error {
				e.Text = redact.Text(e.Text)
				if err := daemon.ReportDispatchProgress(context.WithoutCancel(ctx), relay, e); err != nil {
					fmt.Fprintln(cmd.ErrOrStderr(), "Dispatch transcript unavailable:", err)
					relay = ""
				}
				return enc.Encode(e)
			})
		},
	}
	f := cmd.Flags()
	f.StringVar(&d.Provider, "provider", "", "Local CLI to invoke (codex or claude)")
	f.StringVar(&d.Workspace, "workspace", "", "Trusted working directory")
	f.StringVar(&d.Prompt, "prompt", "", "Task text passed unchanged on standard input")
	f.StringVar(&d.Model, "model", "", "Optional native model")
	f.StringVar(&d.Resume, "resume", "", "Continue a native session by UUID")
	for _, flag := range []string{"provider", "workspace", "prompt"} {
		_ = cmd.MarkFlagRequired(flag)
	}
	return cmd
}
