# 0005: macOS support

Status: **accepted; built but not run on a Mac.** SCOPE.md put other platforms after v1; the user asked for macOS.

## Context
Crux avoids CGO, and most of it already cross-compiled. What differed by OS was small, and was already behind per-OS files: autostart, RAM detection and detaching the daemon.

## Decision
- **Autostart:** `crux daemon install` writes a per-user LaunchAgent, `~/Library/LaunchAgents/com.crux.daemon.plist`, which runs `<crux> daemon start` at login, then loads it with `launchctl bootstrap gui/<uid>`. `uninstall` runs `launchctl bootout` and removes the file. `AbandonProcessGroup` is set because `daemon start` exits right after launching the daemon, and launchd would otherwise kill what is left of that job. No administrator rights.
- **RAM detection:** `hw.memsize` through `golang.org/x/sys/unix` (already a dependency). On Apple silicon this memory is shared with the GPU, so the "fits your computer" labels use all of it; they are not tuned for unified memory.
- **Unchanged and expected to work:** the keychain (`go-keyring` calls the macOS `security` tool), opening a browser (`open`), detaching the daemon (`Setsid`), `~/.crux`, SIGTERM handling.
- **Linux:** still builds, with autostart reporting "not supported". Not claimed.

## Consequences
- The plist is generated and parsed by code that has tests on every OS; the LaunchAgent install test only compiles on macOS and was **not run**.

## Not verified
There was no Mac. Checked: `GOOS=darwin` builds and `go vet ./...` for arm64 and amd64, and the plist generator tests. Not run: the daemon, the keychain, `launchctl`, `open`, `sysctl`, the UI. Whether `launchctl bootstrap` loads the agent as intended on the macOS versions in use, and whether the daemon survives its login job ending, needs a Mac to confirm.
