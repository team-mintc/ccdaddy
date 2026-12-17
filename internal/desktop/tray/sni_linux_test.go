//go:build linux

package tray

import (
	"bufio"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

// backendFor is a backend with no bus, for the methods a host calls: they
// read the model and never touch the connection.
func backendFor(m Model) *sniBackend {
	return &sniBackend{model: m, clicks: newClickQueue(), done: make(chan struct{})}
}

func TestTheMenuLayoutIsTheModel(t *testing.T) {
	m := Build(Input{View: view(nil), Now: time.Now()})
	b := backendFor(m)
	_, root, derr := sniMenu{b}.GetLayout(rootID, -1, nil)
	if derr != nil {
		t.Fatal(derr)
	}
	if len(root.Children) != len(m.Items) {
		t.Fatalf("%d children, want %d", len(root.Children), len(m.Items))
	}
	first := root.Children[0].Value().(menuLayout)
	if first.ID != 1 || first.Props["toggle-type"].Value() != "radio" || first.Props["toggle-state"].Value() != int32(1) {
		t.Fatalf("the live account row is %+v", first)
	}
	if got := first.Props["label"].Value(); got != "a@example.com  five__hour 42%" {
		t.Fatalf("label %q: the underscore must be doubled for dbusmenu", got)
	}
	sep := root.Children[2].Value().(menuLayout)
	if sep.Props["type"].Value() != "separator" {
		t.Fatalf("item 3 is %+v, want a separator", sep)
	}
	if _, n, derr := (sniMenu{b}).GetLayout(actionIDBase+int32(ActionOpen), 0, nil); derr != nil || n.Props["label"].Value() != "Open ccdad" {
		t.Fatalf("GetLayout(Open ccdad) = %+v %v", n, derr)
	}
}

func TestAMenuClickBecomesItsAction(t *testing.T) {
	m := Build(Input{View: view(nil), Now: time.Now()})
	b := backendFor(m)
	menu := sniMenu{b}
	// Item 1 is an account row: informational, nothing is sent.
	compact, quit := actionIDBase+int32(ActionOpenMini), actionIDBase+int32(ActionQuit)
	_ = menu.Event(1, "clicked", dbus.MakeVariant(""), 0)
	_ = menu.Event(compact, "hovered", dbus.MakeVariant(""), 0)
	_ = menu.Event(compact, "clicked", dbus.MakeVariant(""), 0)
	bad, _ := menu.EventGroup([]menuEvent{{ID: 99, EventID: "clicked"}, {ID: quit, EventID: "clicked"}})
	if len(bad) != 1 || bad[0] != 99 {
		t.Fatalf("idErrors %v", bad)
	}
	_ = sniItem{b}.Activate(0, 0)
	var got []Action
	for len(b.clicks) > 0 {
		got = append(got, <-b.clicks)
	}
	want := []Action{ActionOpenMini, ActionQuit, ActionOpen}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Fatalf("clicks %v, want %v", got, want)
	}
}

// privateBus starts a dbus-daemon of the test's own and returns its address.
// It skips when the machine has none; the CI image's Ubuntu has one.
func privateBus(t *testing.T) string {
	t.Helper()
	bin, err := exec.LookPath("dbus-daemon")
	if err != nil {
		t.Skip("no dbus-daemon on this machine")
	}
	dir := t.TempDir()
	conf := filepath.Join(dir, "bus.conf")
	sock := filepath.Join(dir, "bus")
	if err := os.WriteFile(conf, []byte(`<!DOCTYPE busconfig PUBLIC "-//freedesktop//DTD D-Bus Bus Configuration 1.0//EN"
 "http://www.freedesktop.org/standards/dbus/1.0/busconfig.dtd">
<busconfig>
  <type>session</type>
  <listen>unix:path=`+sock+`</listen>
  <auth>EXTERNAL</auth>
  <policy context="default">
    <allow send_destination="*" eavesdrop="true"/>
    <allow eavesdrop="true"/>
    <allow own="*"/>
  </policy>
</busconfig>`), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "--config-file="+conf, "--nofork", "--print-address")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatalf("dbus-daemon printed no address: %v", err)
	}
	return strings.TrimSpace(line)
}

func connect(t *testing.T, addr string) *dbus.Conn {
	t.Helper()
	c, err := dbus.Connect(addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

// watcher is a minimal StatusNotifierWatcher: it records registrations.
type watcher struct {
	mu    sync.Mutex
	names []string
	got   chan string
}

func (w *watcher) RegisterStatusNotifierItem(service string) *dbus.Error {
	w.mu.Lock()
	w.names = append(w.names, service)
	w.mu.Unlock()
	w.got <- service
	return nil
}

func TestWithoutAWatcherThereIsNoHost(t *testing.T) {
	addr := privateBus(t)
	if _, err := newSNI(connect(t, addr), nil, 4242); !errors.Is(err, ErrNoHost) {
		t.Fatalf("newSNI = %v, want ErrNoHost", err)
	}
}

// TestAHostSeesTheItemOverARealBus is the protocol end to end on a private
// bus: the item registers with the watcher, the host reads its properties
// and its menu, a click on the menu reaches the tray, and Show announces
// the change.
func TestAHostSeesTheItemOverARealBus(t *testing.T) {
	addr := privateBus(t)
	host := connect(t, addr)
	w := &watcher{got: make(chan string, 4)}
	if err := host.Export(w, watcherPath, watcherIface); err != nil {
		t.Fatal(err)
	}
	if r, err := host.RequestName(watcherName, dbus.NameFlagDoNotQueue); err != nil || r != dbus.RequestNameReplyPrimaryOwner {
		t.Fatalf("owning the watcher name: %v %v", r, err)
	}
	signals := make(chan *dbus.Signal, 16)
	host.Signal(signals)
	if err := host.AddMatchSignal(dbus.WithMatchInterface(menuIface)); err != nil {
		t.Fatal(err)
	}
	if err := host.AddMatchSignal(dbus.WithMatchInterface(itemIface)); err != nil {
		t.Fatal(err)
	}

	pix := map[State][]Pixmap{StateOK: {{Width: 1, Height: 1, Pixels: []byte{0xff, 1, 2, 3}}}}
	b, err := newSNI(connect(t, addr), pix, 4242)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	var name string
	select {
	case name = <-w.got:
	case <-time.After(5 * time.Second):
		t.Fatal("the item never registered")
	}
	if name != "org.kde.StatusNotifierItem-4242-1" {
		t.Fatalf("registered %q", name)
	}

	m := Build(Input{View: view(nil), Now: time.Now()})
	if err := b.Show(m); err != nil {
		t.Fatal(err)
	}
	item := host.Object(name, itemPath)
	var tip tooltipWire
	if err := item.Call(propsIface+".Get", 0, itemIface, "ToolTip").Store(&tip); err != nil {
		t.Fatal(err)
	}
	if tip.Text != m.Tooltip {
		t.Fatalf("tooltip %q, want %q", tip.Text, m.Tooltip)
	}
	var icon []Pixmap
	if err := item.Call(propsIface+".Get", 0, itemIface, "IconPixmap").Store(&icon); err != nil {
		t.Fatal(err)
	}
	if len(icon) != 1 || icon[0].Width != 1 || len(icon[0].Pixels) != 4 {
		t.Fatalf("IconPixmap %+v", icon)
	}
	var menuPathGot dbus.ObjectPath
	if err := item.Call(propsIface+".Get", 0, itemIface, "Menu").Store(&menuPathGot); err != nil || menuPathGot != menuPath {
		t.Fatalf("Menu = %q %v", menuPathGot, err)
	}

	menu := host.Object(name, menuPath)
	var rev uint32
	var root menuLayout
	if err := menu.Call(menuIface+".GetLayout", 0, int32(0), int32(-1), []string{}).Store(&rev, &root); err != nil {
		t.Fatal(err)
	}
	if len(root.Children) != len(m.Items) {
		t.Fatalf("the host sees %d items, want %d", len(root.Children), len(m.Items))
	}
	if call := menu.Call(menuIface+".Event", 0, actionIDBase+int32(ActionQuit), "clicked", dbus.MakeVariant(int32(0)), uint32(0)); call.Err != nil {
		t.Fatal(call.Err)
	}
	select {
	case a := <-b.Clicks():
		if a != ActionQuit {
			t.Fatalf("click %v, want quit", a)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the click never reached the tray")
	}

	// A new state and a new menu are announced.
	if err := b.Show(Build(Input{Err: errors.New("gone"), Now: time.Now()})); err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{itemIface + ".NewIcon": false, menuIface + ".LayoutUpdated": false}
	deadline := time.After(5 * time.Second)
	for !want[itemIface+".NewIcon"] || !want[menuIface+".LayoutUpdated"] {
		select {
		case s := <-signals:
			if _, ok := want[s.Name]; ok {
				want[s.Name] = true
			}
		case <-deadline:
			t.Fatalf("signals seen: %v", want)
		}
	}
}

// TestAClickOnAStaleMenuKeepsItsAction: the host drew the healthy menu, the
// daemon went away and Show replaced it with a shorter one, and only then
// did the click arrive. It must still be the action the user saw.
func TestAClickOnAStaleMenuKeepsItsAction(t *testing.T) {
	healthy := Build(Input{View: view(nil), Now: time.Now()})
	_, drawn, _ := sniMenu{backendFor(healthy)}.GetLayout(rootID, -1, nil)
	var compact int32 = -1
	for _, c := range drawn.Children {
		n := c.Value().(menuLayout)
		if n.Props["label"].Value() == "Open compact" {
			compact = n.ID
		}
	}
	b := backendFor(Build(Input{Err: errors.New("gone"), Now: time.Now()}))
	if len(b.model.Items) == len(healthy.Items) {
		t.Fatal("the two menus are the same length, so this proves nothing")
	}
	_ = sniMenu{b}.Event(compact, "clicked", dbus.MakeVariant(""), 0)
	select {
	case a := <-b.clicks:
		if a != ActionOpenMini {
			t.Fatalf("the stale click became %v", a)
		}
	default:
		t.Fatal("the stale click was lost")
	}
}
