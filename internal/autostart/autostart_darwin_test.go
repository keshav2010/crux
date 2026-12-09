//go:build darwin

package autostart

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInstallAndUninstallUseAThrowawayDirectory(t *testing.T) {
	dir := t.TempDir()
	oldDir, oldCtl := agentsDir, launchctl
	agentsDir = func() (string, error) { return filepath.Join(dir, "LaunchAgents"), nil }
	var calls [][]string
	launchctl = func(args ...string) error { calls = append(calls, args); return nil } // never touch the real launchd
	t.Cleanup(func() { agentsDir, launchctl = oldDir, oldCtl })

	if ok, _, err := Installed(); err != nil || ok {
		t.Fatalf("nothing installed yet: %v %v", ok, err)
	}
	if err := Uninstall(); err != nil {
		t.Fatalf("uninstalling when nothing is installed must succeed: %v", err)
	}
	exe := "/Applications/Crux Tools/crux"
	if err := Install(exe); err != nil {
		t.Fatal(err)
	}
	ok, cmd, err := Installed()
	if err != nil || !ok || cmd != `"/Applications/Crux Tools/crux" daemon start` {
		t.Fatalf("Installed = %v %q %v", ok, cmd, err)
	}
	if err := Install(exe); err != nil { // installing twice is fine
		t.Fatal(err)
	}
	if err := Uninstall(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "LaunchAgents", label+".plist")); !os.IsNotExist(err) {
		t.Errorf("the plist should be gone: %v", err)
	}
	if len(calls) == 0 {
		t.Error("launchctl was never used")
	}
}
