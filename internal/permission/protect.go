package permission

import (
	"path/filepath"
	"strings"

	"github.com/anchor-inference/daedalus-cli/internal/glob"
	"github.com/anchor-inference/daedalus-cli/internal/ptyd/sidechan"
)

// Writing one of these changes what will run later, on this machine or as this person, without
// anybody looking: a git hook, a shell start file, an editor's task, the rules of this very package.
var (
	protectedFolders = map[string]bool{".git": true, ".claude": true, ".daedalus": true, ".codex": true, ".agents": true,
		".vscode": true, ".idea": true, ".husky": true, ".ssh": true, ".gnupg": true}
	protectedFiles = map[string]bool{".gitconfig": true, ".gitmodules": true, ".mcp.json": true, ".claude.json": true,
		".bashrc": true, ".bash_profile": true, ".bash_login": true, ".bash_logout": true, ".bash_aliases": true, ".profile": true,
		".zshrc": true, ".zshenv": true, ".zprofile": true, ".zlogin": true, ".zlogout": true, ".inputrc": true, ".envrc": true,
		".ripgreprc": true, ".npmrc": true, ".pypirc": true, ".netrc": true, "config.fish": true,
		"microsoft.powershell_profile.ps1": true, "profile.ps1": true}
	// Content people write with the agent's help, inside the folders above.
	openInside = map[string]bool{"skills": true, "agents": true, "commands": true, "rules": true, "worktrees": true, "plans": true}
)

// special reports a path whose changing always asks.
func special(path string) bool {
	parts := strings.Split(strings.ToLower(glob.Slash(path)), "/")
	for i, part := range parts {
		if protectedFolders[part] {
			if i+1 < len(parts) && openInside[parts[i+1]] && part != ".git" {
				return false
			}
			return true
		}
	}
	return protectedFiles[parts[len(parts)-1]]
}

var keyRules = func() []glob.Rule {
	var rules []glob.Rule
	patterns := []string{".env", ".env.*", "*.pem", "*.key", "*.p12", "*.pfx", "*.jks", "*.keystore", "id_rsa", "id_dsa",
		"id_ecdsa", "id_ed25519", ".htpasswd", "credentials.json", "service-account*.json", "*.kdbx"}
	for _, p := range append(patterns, sidechan.DefaultDeny...) {
		if r, ok := glob.ParseRule(p); ok {
			rules = append(rules, r)
		}
	}
	return rules
}()

// holdsKeys reports a file that usually holds a key or a password: reading it sends them to the
// model's provider.
func holdsKeys(path string) bool {
	base := strings.ToLower(filepath.Base(path))
	if strings.HasSuffix(base, ".example") || strings.HasSuffix(base, ".sample") || strings.HasSuffix(base, ".template") || strings.HasSuffix(base, ".pub") {
		return false
	}
	rel := strings.TrimPrefix(glob.Slash(path[len(filepath.VolumeName(path)):]), "/")
	for _, r := range keyRules {
		if r.Match(rel, false) {
			return true
		}
	}
	return false
}
