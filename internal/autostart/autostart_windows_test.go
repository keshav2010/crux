//go:build windows

package autostart

import (
	"testing"

	"golang.org/x/sys/windows/registry"
)

func TestInstallAndUninstallUseAThrowawayKey(t *testing.T) {
	// Never touch the real startup list in a test.
	old := runKey
	runKey = `Software\CruxAutostartTest`
	t.Cleanup(func() {
		runKey = old
		_ = registry.DeleteKey(registry.CURRENT_USER, `Software\CruxAutostartTest`)
	})

	if ok, _, err := Installed(); err != nil || ok {
		t.Fatalf("nothing installed yet: %v %v", ok, err)
	}
	if err := Uninstall(); err != nil {
		t.Fatalf("uninstalling when nothing is installed must succeed: %v", err)
	}
	exe := `C:\Program Files\Crux\crux.exe`
	if err := Install(exe); err != nil {
		t.Fatal(err)
	}
	ok, cmd, err := Installed()
	if err != nil || !ok || cmd != `"C:\Program Files\Crux\crux.exe" daemon start` {
		t.Fatalf("Installed = %v %q %v (paths with spaces must be quoted)", ok, cmd, err)
	}
	if err := Install(exe); err != nil { // installing twice is fine
		t.Fatal(err)
	}
	if err := Uninstall(); err != nil {
		t.Fatal(err)
	}
	if ok, _, _ := Installed(); ok {
		t.Error("still installed after Uninstall")
	}
}
