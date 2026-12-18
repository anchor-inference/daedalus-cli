package hands

import (
	"fmt"
	"path/filepath"
	"strings"
)

// unusable refuses names that are no file on Windows: the devices of DOS, which exist in every folder
// and block whoever opens them, and the alternate streams a second colon names, which would hide what
// is written from every listing.
func unusable(p string) error {
	if strings.HasPrefix(p, `\\.\`) || strings.HasPrefix(p, `\\?\`) {
		return fmt.Errorf("%s names a device, not a file", p)
	}
	if strings.Contains(p[len(filepath.VolumeName(p)):], ":") {
		return fmt.Errorf("%s names a stream of a file, not a file", p)
	}
	for _, part := range strings.Split(p, `\`) {
		name, _, _ := strings.Cut(strings.ToUpper(strings.TrimRight(part, " .")), ".")
		switch name {
		case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
			return fmt.Errorf("%s names a device, not a file", p)
		}
		if len(name) == 4 && (strings.HasPrefix(name, "COM") || strings.HasPrefix(name, "LPT")) && name[3] >= '1' && name[3] <= '9' {
			return fmt.Errorf("%s names a device, not a file", p)
		}
	}
	return nil
}
