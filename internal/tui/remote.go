package tui

import (
	"context"
	"net"
	"net/url"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/anchor-inference/daedalus-cli/internal/auth"
	"github.com/anchor-inference/daedalus-cli/internal/tui/textedit"
)

// RemoteController is what a backend offers whose session can also be shown in the Daedalus app. A
// session that lives on a server is in the app already and has none of this.
type RemoteController interface {
	Remote() RemoteStatus
	// RemoteServers are the addresses to offer, the most likely first.
	RemoteServers(ctx context.Context) []RemoteServer
	// ConnectRemote starts connecting, and pairing first where this machine is not paired. It returns
	// when that is under way; how it goes arrives as RemoteChanged. A name, when given, becomes the
	// session's title.
	ConnectRemote(ctx context.Context, server, name string) error
	// DisconnectRemote ends it. The conversation stays in the app, where it reads as offline.
	DisconnectRemote(ctx context.Context) error
}

// RemoteServer is a Daedalus to connect to: the one used before, or one found on this machine.
type RemoteServer struct {
	Address string
	// Paired is whether this machine has a token for it, so that connecting asks nothing.
	Paired bool
	// Local is one that was found running here.
	Local bool
}

// RemoteState is where remote control stands.
type RemoteState int

const (
	RemoteOff RemoteState = iota
	// RemotePairing waits for the person to allow this terminal in the app.
	RemotePairing
	RemoteConnecting
	RemoteOnline
	// RemoteReconnecting is a lost link. It is tried again for as long as the terminal is open.
	RemoteReconnecting
	// RemoteStopped will not come back by itself; Err says why.
	RemoteStopped
)

// RemoteStatus is what the screen shows of remote control.
type RemoteStatus struct {
	State  RemoteState
	Server string
	// URL opens the conversation in the app.
	URL string
	// Challenge is what to approve while State is RemotePairing.
	Challenge LoginChallenge
	Err       string
}

// RemoteChanged reports a new status.
type RemoteChanged struct{ Status RemoteStatus }

func (RemoteChanged) isEvent() {}

// Builtin reports whether the interface itself answers a slash command, by its name or an alias: such a
// command acts on this terminal and means nothing anywhere else.
func Builtin(name string) bool {
	for _, c := range builtins {
		if c.Name == name || slices.Contains(c.Aliases, name) {
			return true
		}
	}
	return false
}

var remoteBuiltin = Command{Name: "remote-control", Description: "Show this session in the Daedalus app and answer it from there", Args: "[name | off]", Aliases: []string{"rc", "remote"}}

// remoteCommand is /remote-control: it connects when that takes no question, and shows the panel.
func (m *Model) remoteCommand(args string) tea.Cmd {
	control, ok := m.backend.(RemoteController)
	if !ok {
		m.dialog = &panel{title: "Remote control", lines: []string{
			m.theme.Fg(m.theme.Palette.Text).Render("This conversation runs on your Daedalus server, so it is in the app already."),
			m.theme.Dim().Render(strings.TrimRight(m.session.Server, "/") + "/app/agents/" + m.session.ID),
		}}
		return nil
	}
	if args == "off" {
		if control.Remote().State == RemoteOff {
			m.flash("Remote control is not on")
			return m.tick()
		}
		return m.disconnectRemote(control)
	}
	d := &remoteDialog{control: control, name: args, address: textedit.New()}
	m.dialog = d
	if state := control.Remote().State; state != RemoteOff && state != RemoteStopped {
		if args != "" {
			return m.call("remote control", func(ctx context.Context) error { return control.ConnectRemote(ctx, "", args) })
		}
		return m.tick()
	}
	d.looking = true
	return tea.Batch(m.tick(), func() tea.Msg {
		return dialogMsg{kind: "remote", data: control.RemoteServers(m.ctx)}
	})
}

// remoteMsg carries on with remote control on the update loop.
type remoteMsg func(*Model) tea.Cmd

// startRemote is --remote-control: it connects where it can be known where to, and asks where not. The
// panel stays out of the way unless there is something to do in it.
func (m *Model) startRemote() tea.Cmd {
	if m.options.Remote == nil {
		return nil
	}
	name := *m.options.Remote
	control, ok := m.backend.(RemoteController)
	if !ok {
		return func() tea.Msg { return remoteMsg(func(m *Model) tea.Cmd { return m.remoteCommand("") }) }
	}
	return func() tea.Msg {
		servers := control.RemoteServers(m.ctx)
		if len(servers) == 0 {
			return remoteMsg(func(m *Model) tea.Cmd { return m.remoteCommand(name) })
		}
		return resultMsg{op: "remote control", err: control.ConnectRemote(m.ctx, servers[0].Address, name)}
	}
}

func (m *Model) disconnectRemote(control RemoteController) tea.Cmd {
	return m.call("remote control", control.DisconnectRemote)
}

// remoteMark is the status line's word for it: nothing while it is off.
func (m *Model) remoteMark() string {
	control, ok := m.backend.(RemoteController)
	if !ok {
		return ""
	}
	t := m.theme
	mark := "⇄ remote"
	if m.options.ASCII {
		mark = "<> remote"
	}
	switch status := control.Remote(); status.State {
	case RemoteOnline:
		return t.Fg(t.Palette.Success).Render(mark)
	case RemotePairing:
		return t.Fg(t.Palette.Warning).Render(mark + " · waiting for approval")
	case RemoteConnecting, RemoteReconnecting:
		return t.Fg(t.Palette.Warning).Render(mark + " · " + map[bool]string{true: "reconnecting", false: "connecting"}[status.State == RemoteReconnecting])
	case RemoteStopped:
		return t.Fg(t.Palette.Error).Render(mark + " · stopped")
	}
	return ""
}

// remoteWaiting is whether the panel shows something that turns.
func (m *Model) remoteWaiting() bool {
	d, ok := m.dialog.(*remoteDialog)
	if !ok {
		return false
	}
	state := d.control.Remote().State
	return d.looking || state == RemotePairing || state == RemoteConnecting || state == RemoteReconnecting
}

// remoteChanged says in the conversation what the person would otherwise have to open the panel for.
func (m *Model) remoteChanged(status RemoteStatus) {
	_, shown := m.dialog.(*remoteDialog)
	switch {
	case status.State == RemoteStopped && !shown:
		m.addNotice(NoticeWarning, "Remote control stopped: "+status.Err+" · /remote-control to connect again")
	case status.State == RemotePairing && !shown && m.dialog == nil:
		// Started with --remote-control: the code has to be seen.
		if control, ok := m.backend.(RemoteController); ok {
			m.dialog = &remoteDialog{control: control, address: textedit.New()}
		}
	}
}

// remoteDialog is the panel of /remote-control: the address to connect to, then the code to approve,
// then the link to the conversation.
type remoteDialog struct {
	control RemoteController
	name    string
	looking bool
	// asking is whether the address is the question now.
	asking  bool
	servers []RemoteServer
	address *textedit.Editor
	err     string
	cursor  int
}

func (d *remoteDialog) view(m *Model) []string {
	t := m.theme
	text, dim := t.Fg(t.Palette.Text), t.Dim()
	body := []string{t.Fg(t.Palette.Permission).Bold(true).Render("Remote control"), ""}
	status := d.control.Remote()
	waiting := func(what string) string {
		return t.Fg(t.Palette.Accent).Render(t.Glyphs.SpinnerFrame(m.frame)) + dim.Render(" "+what+t.Glyphs.Ellipsis)
	}
	foot := "esc to close"
	switch {
	case d.looking:
		body = append(body, waiting("Looking for Daedalus on this machine"))
	case d.asking:
		body = append(body, text.Render("Show this session in your Daedalus app and answer it from there."),
			dim.Render("The agent, its tools and your model keys stay on this machine."), "",
			text.Render("Address of your Daedalus:"))
		rows, _, _ := d.address.Render(max(m.width-8, 10))
		for _, row := range rows {
			body = append(body, t.Fg(t.Palette.Permission).Render(t.Glyphs.Prompt)+" "+row)
		}
		if d.address.Empty() {
			body = append(body, t.Faint().Render("  http://<host>:<port>, as you open it in the browser"))
		} else if len(d.servers) > 0 && d.servers[0].Local && d.address.Value() == d.servers[0].Address {
			body = append(body, dim.Render("  found on this machine"))
		}
		if d.err != "" {
			body = append(body, "", t.Fg(t.Palette.Error).Render(d.err))
		}
		foot = "enter to connect · esc to cancel"
	case status.State == RemotePairing && status.Challenge.Code != "":
		body = append(body, text.Render("Allow this terminal in Daedalus. The app shows the same code:"), "",
			"    "+t.Fg(t.Palette.Accent).Bold(true).Render(status.Challenge.Code), "")
		body = append(body, m.linkWithCode(status.Challenge.URL, len(body)+6)...)
		body = append(body, "", waiting("Waiting for approval"))
		if left := status.Challenge.ExpiresAt.Sub(m.now()); !status.Challenge.ExpiresAt.IsZero() && left > 0 {
			body = append(body, t.Faint().Render("The code expires in "+formatElapsed(left)+"."))
		}
		foot = "esc to close, and it goes on waiting · d to cancel"
	case status.State == RemoteOnline || status.State == RemoteReconnecting && status.URL != "":
		if status.State == RemoteOnline {
			body = append(body, t.Fg(t.Palette.Success).Render(t.Glyphs.Check+" This session is in your Daedalus app."))
		} else {
			body = append(body, waiting("The connection was lost, reconnecting"), dim.Render("  "+status.Err))
		}
		body = append(body, "")
		body = append(body, m.linkWithCode(status.URL, len(body)+7)...)
		body = append(body, "")
		for i, label := range []string{"Close", "Disconnect"} {
			body = append(body, m.option(i+1, label, i == d.cursor))
		}
		foot = "enter to choose · esc to close"
	case status.State == RemoteStopped:
		body = append(body, t.Fg(t.Palette.Error).Render(t.Glyphs.Cross+" "+status.Err))
		foot = "enter to connect again · esc to close"
	case status.State == RemoteOff:
		body = append(body, dim.Render("Remote control is off."))
		foot = "enter to connect · esc to close"
	default:
		body = append(body, waiting("Connecting to "+status.Server))
		if status.Err != "" {
			body = append(body, dim.Render("  "+status.Err))
		}
		foot = "esc to close, and it goes on trying · d to cancel"
	}
	return m.boxed(t.Palette.Permission, append(body, "", dim.Render(foot)))
}

// linkWithCode is an address and, where another device can open it and the screen has the room, its QR
// code. others is how many lines stand around it.
func (m *Model) linkWithCode(address string, others int) []string {
	t := m.theme
	link := t.Fg(t.Palette.Permission).Underline(true).Render(address)
	if loopback(address) {
		return []string{link, t.Dim().Render("This address opens on this machine only. For a phone, set up remote access in Daedalus.")}
	}
	code, err := auth.QR(address, !t.Plain)
	lines := strings.Split(strings.TrimRight(code, "\n"), "\n")
	if err != nil || len(lines)+others+2 > m.height || strings.Count(lines[0], "")+4 > m.width {
		return []string{link}
	}
	return append(lines, "", link)
}

func loopback(address string) bool {
	u, err := url.Parse(address)
	if err != nil {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	return u.Hostname() == "localhost" || ip != nil && ip.IsLoopback()
}

func (d *remoteDialog) key(m *Model, msg tea.KeyPressMsg) tea.Cmd {
	key := msg.String()
	if key == "esc" {
		m.dialog = nil
		return nil
	}
	if d.asking {
		if key != "enter" {
			d.err = ""
			d.address.HandleKey(msg)
			return nil
		}
		return d.connect(m, strings.TrimSpace(d.address.Value()))
	}
	switch state := d.control.Remote().State; {
	case d.looking:
	case state == RemoteOnline || state == RemoteReconnecting:
		switch key {
		case "up", "down", "tab":
			d.cursor = 1 - d.cursor
		case "1":
			m.dialog = nil
		case "2", "d":
			m.dialog = nil
			return m.disconnectRemote(d.control)
		case "enter":
			m.dialog = nil
			if d.cursor == 1 {
				return m.disconnectRemote(d.control)
			}
		}
	case state == RemoteOff || state == RemoteStopped:
		if key == "enter" {
			return m.remoteCommand(d.name)
		}
	case key == "d":
		m.dialog = nil
		return m.disconnectRemote(d.control)
	}
	return nil
}

func (d *remoteDialog) connect(m *Model, server string) tea.Cmd {
	if server == "" {
		d.err = "Type the address of your Daedalus."
		return nil
	}
	control, name := d.control, d.name
	return tea.Batch(m.tick(), func() tea.Msg {
		return dialogMsg{kind: "remote-connect", err: control.ConnectRemote(m.ctx, server, name)}
	})
}

func (d *remoteDialog) cancel(m *Model) tea.Cmd {
	m.dialog = nil
	return nil
}

func (d *remoteDialog) paste(text string) { d.address.Paste(strings.TrimSpace(text)) }

func (d *remoteDialog) update(m *Model, msg dialogMsg) tea.Cmd {
	switch msg.kind {
	case "remote":
		d.servers, _ = msg.data.([]RemoteServer)
		if len(d.servers) > 0 {
			d.address.SetValue(d.servers[0].Address)
			if d.servers[0].Paired {
				return d.connect(m, d.servers[0].Address)
			}
		}
		d.looking, d.asking = false, true
	case "remote-connect":
		d.looking, d.asking = false, msg.err != nil
		if msg.err != nil {
			d.err = msg.err.Error()
			return nil
		}
	}
	return m.tick()
}
