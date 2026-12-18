package remote

import (
	"fmt"
	"strings"

	"github.com/anchor-inference/daedalus-cli/internal/tui"
	"github.com/anchor-inference/daedalus-cli/internal/tui/diff"
)

// unified writes a change as the patch the app's diff view reads. Past the limit it ends at a whole
// line with the hunk's counts still true, since a view that trusts them would misnumber the rest.
func unified(change tui.FileChange, limit int) string {
	path := strings.TrimPrefix(change.Path, "/")
	out := strings.Builder{}
	if change.Before == "" {
		out.WriteString("--- /dev/null\n")
	} else {
		fmt.Fprintf(&out, "--- a/%s\n", path)
	}
	if change.After == "" {
		out.WriteString("+++ /dev/null\n")
	} else {
		fmt.Fprintf(&out, "+++ b/%s\n", path)
	}
	head := out.Len()

	var hunk []string
	var oldStart, newStart, oldCount, newCount int
	flush := func() {
		if len(hunk) == 0 {
			return
		}
		fmt.Fprintf(&out, "@@ -%d,%d +%d,%d @@\n%s\n", oldStart, oldCount, newStart, newCount, strings.Join(hunk, "\n"))
		hunk, oldStart, newStart, oldCount, newCount = nil, 0, 0, 0, 0
	}
	const hunkHead = 60
	size := head
	for _, line := range diff.Lines(change.Before, change.After) {
		if line.Op == diff.Elision {
			flush()
			continue
		}
		if len(hunk) == 0 {
			size += hunkHead
		}
		if size += len(line.Text) + 2; size > limit {
			break
		}
		if line.Old > 0 {
			if oldCount++; oldStart == 0 {
				oldStart = line.Old
			}
		}
		if line.New > 0 {
			if newCount++; newStart == 0 {
				newStart = line.New
			}
		}
		hunk = append(hunk, map[diff.Op]string{diff.Context: " ", diff.Add: "+", diff.Remove: "-"}[line.Op]+line.Text)
	}
	flush()
	if out.Len() == head {
		return ""
	}
	return out.String()
}
