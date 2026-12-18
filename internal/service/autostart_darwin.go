package service

import (
	"encoding/xml"
	"os"
	"path/filepath"
	"strings"

	"github.com/anchor-inference/daedalus-cli/internal/config"
)

const label = "io.github.anchor-inference.dae"

func agentFile() (string, error) {
	home, err := os.UserHomeDir()
	return filepath.Join(home, "Library", "LaunchAgents", label+".plist"), err
}

func supported() error { return nil }

func enter(exe string) error {
	path, err := agentFile()
	if err != nil {
		return err
	}
	var program strings.Builder
	if err := xml.EscapeText(&program, []byte(exe)); err != nil {
		return err
	}
	text := `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>` + label + `</string>
	<key>ProgramArguments</key>
	<array>
		<string>` + program.String() + `</string>
		<string>service</string>
		<string>run</string>
	</array>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<dict>
		<key>SuccessfulExit</key>
		<false/>
	</dict>
	<key>ProcessType</key>
	<string>Background</string>
</dict>
</plist>
`
	if now, err := os.ReadFile(path); err == nil && string(now) == text {
		return nil
	}
	return config.WriteFile(path, []byte(text), 0o644)
}

func withdraw() error {
	path, err := agentFile()
	if err != nil {
		return err
	}
	return gone(os.Remove(path))
}

func entered() string {
	path, err := agentFile()
	if err != nil {
		return ""
	}
	if _, err := os.Stat(path); err != nil {
		return ""
	}
	return path
}
