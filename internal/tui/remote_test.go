package tui

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// remoteFake is the fake with remote control whose state a test sets.
type remoteFake struct {
	*Fake
	status    RemoteStatus
	servers   []RemoteServer
	connected []string
	refuse    error
}

func (f *remoteFake) Remote() RemoteStatus                         { return f.status }
func (f *remoteFake) RemoteServers(context.Context) []RemoteServer { return f.servers }
func (f *remoteFake) DisconnectRemote(context.Context) error {
	f.status = RemoteStatus{}
	return nil
}
func (f *remoteFake) ConnectRemote(_ context.Context, server, name string) error {
	if f.refuse != nil {
		return f.refuse
	}
	f.connected = append(f.connected, server+"|"+name)
	f.status = RemoteStatus{State: RemoteConnecting, Server: server}
	return nil
}

func remoteHarness(t *testing.T, width, height int) (*harness, *remoteFake) {
	h := newHarness(t, width, height)
	f := &remoteFake{Fake: h.fake}
	h.m.backend = f
	return h, f
}

func (h *harness) slash(line string) {
	h.typeText(line)
	h.key("enter")
}

func (h *harness) shows(want ...string) {
	h.t.Helper()
	frame := h.plain()
	for _, w := range want {
		if !strings.Contains(frame, w) {
			h.t.Errorf("the screen does not say %q:\n%s", w, frame)
		}
	}
}

func TestRemoteFromTheAddressToTheLink(t *testing.T) {
	h, f := remoteHarness(t, 100, 50)
	f.servers = []RemoteServer{{Address: "http://127.0.0.1:8765", Local: true}}
	h.slash("/rc Cursor work")
	h.shows("Address of your Daedalus", "http://127.0.0.1:8765", "found on this machine")
	h.key("enter")
	if len(f.connected) != 1 || f.connected[0] != "http://127.0.0.1:8765|Cursor work" {
		t.Fatalf("connected %q", f.connected)
	}
	h.shows("Connecting to http://127.0.0.1:8765")
	f.status = RemoteStatus{State: RemotePairing, Challenge: LoginChallenge{Code: "WDJB-MJHT", URL: "https://app.example/app/?pair-device=WDJB-MJHT", ExpiresAt: h.clock.now().Add(10 * time.Minute)}}
	h.apply(RemoteChanged{Status: f.status})
	h.shows("WDJB-MJHT", "▀", "https://app.example/app/?pair-device=WDJB-MJHT")
	h.key("esc")
	h.shows("⇄ remote · waiting for approval")
	h.slash("/remote-control")
	f.status = RemoteStatus{State: RemoteOnline, URL: "https://app.example/app/agents/1"}
	h.apply(RemoteChanged{Status: f.status})
	h.shows("This session is in your Daedalus app", "https://app.example/app/agents/1", "▀", "Disconnect")
	h.key("down", "enter")
	if f.status.State != RemoteOff || h.m.dialog != nil {
		t.Fatalf("still %+v", f.status)
	}
	if strings.Contains(h.plain(), "⇄") {
		t.Error("the mark stays after Disconnect")
	}
}

func TestRemoteAsksNothingWhereItIsPaired(t *testing.T) {
	h, f := remoteHarness(t, 100, 30)
	f.servers = []RemoteServer{{Address: "https://app.example", Paired: true}}
	h.slash("/remote-control")
	if len(f.connected) != 1 {
		t.Fatal("a paired machine was asked for an address")
	}
	f.status = RemoteStatus{State: RemoteOnline, URL: "http://127.0.0.1:8765/app/agents/1"}
	h.shows("opens on this machine only")
	h.key("esc")
	h.slash("/remote-control off")
	if f.status.State != RemoteOff {
		t.Fatal("off did not disconnect")
	}
}

func TestRemoteSaysWhatIsWrong(t *testing.T) {
	h, f := remoteHarness(t, 100, 30)
	h.slash("/remote-control")
	h.key("enter")
	h.shows("Type the address of your Daedalus")
	f.refuse = errors.New("no query or fragment")
	h.typeText("nowhere?")
	h.key("enter")
	h.shows("no query or fragment")
	h.key("esc")
	f.status = RemoteStatus{State: RemoteReconnecting, URL: "https://app.example/app/agents/1", Err: "connection refused"}
	h.shows("⇄ remote · reconnecting")
	f.status = RemoteStatus{State: RemoteStopped, Err: "this conversation was deleted in the app"}
	h.apply(RemoteChanged{Status: f.status})
	h.shows("Remote control stopped: this conversation was deleted in the app", "⇄ remote · stopped")
}

func TestRemoteAtTheStart(t *testing.T) {
	h, f := remoteHarness(t, 100, 30)
	name := "Nightly"
	h.m.options.Remote = &name
	f.servers = []RemoteServer{{Address: "http://127.0.0.1:8765", Local: true}}
	h.run(h.m.startRemote(), 0)
	if len(f.connected) != 1 || f.connected[0] != "http://127.0.0.1:8765|Nightly" || h.m.dialog != nil {
		t.Fatalf("connected %q, dialog %T", f.connected, h.m.dialog)
	}
	f.status = RemoteStatus{State: RemotePairing, Challenge: LoginChallenge{Code: "WDJB-MJHT", URL: "http://127.0.0.1:8765/app/"}}
	h.apply(RemoteChanged{Status: f.status})
	h.shows("WDJB-MJHT")
}

func TestRemoteOfASessionThatLivesOnTheServer(t *testing.T) {
	h := newHarness(t, 100, 30)
	h.slash("/remote-control")
	h.shows("it is in the app already", "/app/agents/s-7f3a")
}
