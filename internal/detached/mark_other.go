//go:build unix && !linux

package detached

import (
	"strconv"

	"github.com/anchor-inference/daedalus-cli/internal/ptyd/proto/procstat"
)

// mark is the time the process began.
func mark(pid int) string {
	p, ok := procstat.Read(pid)
	if !ok {
		return ""
	}
	return strconv.FormatUint(p.Start, 10)
}
