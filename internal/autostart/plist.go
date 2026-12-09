package autostart

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"regexp"
)

// label names the macOS LaunchAgent; the plist file is "<label>.plist".
const label = "com.crux.daemon"

// plist is the LaunchAgent that runs `exe daemon start` at login. `daemon start` launches the
// daemon detached and exits, so AbandonProcessGroup stops launchd from killing the daemon when
// that short job ends. It is plain text so it can be built and tested on any OS.
func plist(exe string) string {
	var esc bytes.Buffer
	_ = xml.EscapeText(&esc, []byte(exe))
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>%s</string>
	<key>ProgramArguments</key>
	<array>
		<string>%s</string>
		<string>daemon</string>
		<string>start</string>
	</array>
	<key>RunAtLoad</key>
	<true/>
	<key>AbandonProcessGroup</key>
	<true/>
</dict>
</plist>
`, label, esc.String())
}

var programRE = regexp.MustCompile(`(?s)<key>ProgramArguments</key>\s*<array>\s*<string>(.*?)</string>`)

// plistProgram returns the executable a plist built by plist runs, or "" if it has none.
func plistProgram(data []byte) string {
	m := programRE.FindSubmatch(data)
	if m == nil {
		return ""
	}
	var out bytes.Buffer
	d := xml.NewDecoder(bytes.NewReader(append(append([]byte("<s>"), m[1]...), "</s>"...)))
	for {
		tok, err := d.Token()
		if err != nil {
			break
		}
		if c, ok := tok.(xml.CharData); ok {
			out.Write(c)
		}
	}
	return out.String()
}
