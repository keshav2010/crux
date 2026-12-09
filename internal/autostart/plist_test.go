package autostart

import (
	"strings"
	"testing"
)

func TestPlistRoundTripsAnAwkwardPath(t *testing.T) {
	exe := `/Users/me/My Apps/crux & co/<crux>`
	p := plist(exe)
	for _, want := range []string{"<string>com.crux.daemon</string>", "<key>RunAtLoad</key>", "<key>AbandonProcessGroup</key>", "<string>daemon</string>", "<string>start</string>"} {
		if !strings.Contains(p, want) {
			t.Errorf("plist lacks %q:\n%s", want, p)
		}
	}
	if strings.Contains(p, "crux & co") || strings.Contains(p, "<crux>") {
		t.Errorf("special characters in the path must be escaped:\n%s", p)
	}
	if got := plistProgram([]byte(p)); got != exe {
		t.Errorf("plistProgram = %q, want %q", got, exe)
	}
	if got := plistProgram([]byte("<plist/>")); got != "" {
		t.Errorf("a plist without a program gave %q", got)
	}
}
