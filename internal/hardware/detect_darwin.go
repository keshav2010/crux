//go:build darwin

package hardware

import "golang.org/x/sys/unix"

// Detect reads the installed memory from the hw.memsize sysctl. On Apple silicon this memory is
// shared with the GPU, so it is also what a model can use.
func Detect() Info {
	n, err := unix.SysctlUint64("hw.memsize")
	if err != nil {
		return Info{}
	}
	return Info{RAMBytes: n}
}
