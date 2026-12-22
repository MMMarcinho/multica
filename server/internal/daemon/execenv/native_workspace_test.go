package execenv

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNativeDispatchWorkspace(t *testing.T) {
	for _, p := range []string{"codex", "claude"} {
		dir := t.TempDir()
		sub := filepath.Join(dir, "src")
		if err := os.Mkdir(sub, 0700); err != nil {
			t.Fatal(err)
		}
		file := runtimeConfigPath(dir, p)
		if err := os.WriteFile(file, []byte("Project instructions"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := CheckNativeWorkspace(sub, p); err != nil {
			t.Fatal(err)
		}
		if err := writeRuntimeConfigFile(file, "parent instructions"); err != nil {
			t.Fatal(err)
		}
		before, _ := os.ReadFile(file)
		if err := CheckNativeWorkspace(sub, p); err == nil {
			t.Fatal("accepted an inherited Multica brief")
		}
		after, err := os.ReadFile(file)
		if err != nil || string(after) != string(before) {
			t.Fatal("changed parent instructions")
		}
	}
}
