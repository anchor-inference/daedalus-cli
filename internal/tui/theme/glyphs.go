package theme

// Glyphs are the markers that open each kind of line, in two sets.
//
// The layout is the one people know from Claude Code; the marks are our own. The crest, a filled
// triangle, is the mark of the program: it stands in the window title and at the end of a turn, and
// while the agent works it turns on its corner. The bullet of macOS is U+23FA, which the system fonts
// carry there and no common monospace font on Linux does; the filled circle is in every font. The
// platform is an option rather than read here, so a test pins it: reading the running system made
// every golden frame differ on the macOS runner.
type Glyphs struct {
	// Bullet opens a tool call and an answer.
	Bullet string
	// Result hangs a tool's result under its call.
	Result string
	// Prompt opens the input line and a past prompt.
	Prompt string
	// Pointer marks the selected row of a list.
	Pointer string
	// Spinner is the animation of a working turn, played round and round.
	Spinner []string
	// Star is the program's mark: the crest.
	Star string
	// Notice opens a line of the program itself, as opposed to the agent's.
	Notice string
	// Thought opens the model's reasoning in the detailed transcript.
	Thought    string
	Ellipsis   string
	Separator  string
	Check      string
	Cross      string
	Box        string
	BoxChecked string
	BoxActive  string
	Pause      string
	Play       string
	Warning    string
	Bang       string
	ArrowUp    string
	ArrowDown  string
	ArrowRight string
	Rule       string
	// Corners are those of a card, from the top left and by rows; Side is its upright.
	Corners [4]string
	Side    string
	// Gauge is a cell of a meter, full and empty.
	Gauge [2]string
	// Dashed frames the quoted part of a dialog, Edge tops a panel.
	Dashed string
	Edge   string
	// Branch, LastBranch and Trunk draw a tree.
	Branch     string
	LastBranch string
	Trunk      string
	Bar        string
	// Cell, CellPart, CellFree and CellHeld are the squares of the context grid.
	Cell     string
	CellPart string
	CellFree string
	CellHeld string
	// Levels are the dials of a low to a maximal effort.
	Levels []string
	// Loudness are the steps of a voice, from silence.
	Loudness []string
	// Logo is the three rows beside the name at the start.
	Logo [3]string
}

// UnicodeGlyphs is the drawn set.
var UnicodeGlyphs = Glyphs{
	Bullet:     "●",
	Result:     "⎿",
	Prompt:     "❯",
	Pointer:    "❯",
	Spinner:    []string{"◢", "◣", "◤", "◥"},
	Star:       "▲",
	Notice:     "▪",
	Thought:    "∴",
	Ellipsis:   "…",
	Separator:  "·",
	Check:      "✔",
	Cross:      "✘",
	Box:        "☐",
	BoxChecked: "☒",
	BoxActive:  "◼",
	Pause:      "⏸",
	Play:       "⏵⏵",
	Warning:    "⚠",
	Bang:       "!",
	ArrowUp:    "↑",
	ArrowDown:  "↓",
	ArrowRight: "→",
	Rule:       "─",
	Corners:    [4]string{"╭", "╮", "╰", "╯"},
	Side:       "│",
	Gauge:      [2]string{"▰", "▱"},
	Dashed:     "╌",
	Edge:       "▔",
	Branch:     "├─",
	LastBranch: "└─",
	Trunk:      "│ ",
	Bar:        "│",
	Cell:       "■",
	CellPart:   "▪",
	CellFree:   "□",
	CellHeld:   "▨",
	Levels:     []string{"○", "◔", "◑", "◕", "●"},
	Loudness:   []string{"▁", "▂", "▃", "▄", "▅", "▆", "▇", "█"},
	Logo:       [3]string{"▚▖ ▟▙ ▗▞", "▝▜▛▘▝▜▛▘", "  ▜▄▄▛  "},
}

// ASCIIGlyphs stands in where multi-byte characters cannot be drawn, cell for cell where it can.
var ASCIIGlyphs = Glyphs{
	Bullet:     "*",
	Result:     "L",
	Prompt:     ">",
	Pointer:    ">",
	Spinner:    []string{"|", "/", "-", "\\"},
	Star:       "^",
	Notice:     "-",
	Thought:    "~",
	Ellipsis:   "...",
	Separator:  "|",
	Check:      "v",
	Cross:      "x",
	Box:        "[ ]",
	BoxChecked: "[x]",
	BoxActive:  "[>]",
	Pause:      "||",
	Play:       ">>",
	Warning:    "!",
	Bang:       "!",
	ArrowUp:    "^",
	ArrowDown:  "v",
	ArrowRight: "->",
	Rule:       "-",
	Corners:    [4]string{"+", "+", "+", "+"},
	Side:       "|",
	Gauge:      [2]string{"#", "."},
	Dashed:     "-",
	Edge:       "=",
	Branch:     "|-",
	LastBranch: "`-",
	Trunk:      "| ",
	Bar:        "|",
	Cell:       "#",
	CellPart:   "+",
	CellFree:   ".",
	CellHeld:   "/",
	Levels:     []string{".", ":", "-", "=", "#"},
	Loudness:   []string{"_", ".", "-", "=", "+", "*", "#"},
	Logo:       [3]string{"\\\\ /\\ //", " ||o o||", "  \\__/  "},
}

// macBullet is the record mark, which the macOS system fonts carry.
const macBullet = "⏺"

// SpinnerFrame is the n-th frame of the spinner.
func (g Glyphs) SpinnerFrame(n int) string {
	n %= len(g.Spinner)
	if n < 0 {
		n += len(g.Spinner)
	}
	return g.Spinner[n]
}

// Level is the dial for the i-th of n effort levels.
func (g Glyphs) Level(i, n int) string {
	if n <= 1 {
		return g.Levels[len(g.Levels)/2]
	}
	return g.Levels[min(max(i*(len(g.Levels)-1)/(n-1), 0), len(g.Levels)-1)]
}
