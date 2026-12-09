//go:build !windows && !darwin

package hardware

import (
	"bufio"
	"os"
	"strconv"
	"strings"
)

// Detect reads MemTotal from /proc/meminfo where available; elsewhere RAM is unknown.
func Detect() Info {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return Info{}
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if rest, ok := strings.CutPrefix(sc.Text(), "MemTotal:"); ok {
			fields := strings.Fields(rest)
			if len(fields) > 0 {
				if kb, err := strconv.ParseUint(fields[0], 10, 64); err == nil {
					return Info{RAMBytes: kb * 1024}
				}
			}
		}
	}
	return Info{}
}
