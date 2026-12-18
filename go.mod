module github.com/anchor-inference/daedalus-cli

// The Go of the terminal daemon, whose side channels this module carries a copy of (internal/ptyd).
go 1.26.0

require (
	// The terminal interface: the program loop, its styles, and markdown with highlighted code.
	charm.land/bubbletea/v2 v2.1.0
	charm.land/glamour/v2 v2.0.1
	charm.land/lipgloss/v2 v2.0.6
	github.com/alecthomas/chroma/v2 v2.14.0
	// The cells a screen is made of, for the picture tool.
	github.com/charmbracelet/ultraviolet v0.0.0-20261008173134-6b8d4baf91b4
	// The terminal's escape sequences, and the screen emulator the interface's tests read frames with.
	github.com/charmbracelet/x/ansi v0.11.9
	// A key typed without being shown.
	github.com/charmbracelet/x/term v0.2.2
	github.com/charmbracelet/x/vt v0.1.0
	// The device connection: an outbound WebSocket, context-aware and without dependencies of its own.
	github.com/coder/websocket v1.8.14
	// A pty: the one the side channels' commands run in, and the one the interface's tests run the
	// program in.
	github.com/creack/pty v1.1.24
	// Which of two versions is the newer one.
	golang.org/x/mod v0.44.0
	// Windows: the pseudoconsole, job objects and access lists the side channels need, which the
	// standard library leaves out.
	golang.org/x/sys v0.48.0
	// The pairing QR code printed in the terminal.
	rsc.io/qr v0.2.0
)

require golang.org/x/crypto/x509roots/fallback v0.0.0-20261216131220-24b868333c62

require (
	github.com/aymerick/douceur v0.2.0 // indirect
	github.com/charmbracelet/colorprofile v0.4.3 // indirect
	github.com/charmbracelet/x/exp/ordered v0.1.0 // indirect
	github.com/charmbracelet/x/exp/slice v0.0.0-20250327172914-2fdc97757edf // indirect
	github.com/charmbracelet/x/termios v0.1.1 // indirect
	github.com/charmbracelet/x/windows v0.2.2 // indirect
	github.com/clipperhouse/displaywidth v0.11.0 // indirect
	github.com/clipperhouse/uax29/v2 v2.7.0 // indirect
	github.com/dlclark/regexp2 v1.11.0 // indirect
	github.com/gorilla/css v1.0.1 // indirect
	github.com/lucasb-eyer/go-colorful v1.4.1 // indirect
	github.com/mattn/go-runewidth v0.0.30 // indirect
	github.com/microcosm-cc/bluemonday v1.0.27 // indirect
	github.com/muesli/cancelreader v0.2.2 // indirect
	github.com/rivo/uniseg v0.4.7 // indirect
	github.com/xo/terminfo v1.0.0 // indirect
	github.com/yuin/goldmark v1.7.8 // indirect
	github.com/yuin/goldmark-emoji v1.0.5 // indirect
	golang.org/x/net v0.39.0 // indirect
	golang.org/x/sync v0.22.0 // indirect
	golang.org/x/text v0.24.0 // indirect
)
