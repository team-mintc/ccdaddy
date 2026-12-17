//go:build linux

package tray

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/introspect"

	"github.com/team-mintc/ccdaddy/internal/desktop"
)

// The StatusNotifierItem protocol: the item exports an object, registers its
// bus name with the watcher, and the host (a panel, or GNOME's AppIndicator
// extension) reads the object's properties and draws the icon. The menu is a
// second object, com.canonical.dbusmenu, which the host reads and renders
// itself.
const (
	watcherName  = "org.kde.StatusNotifierWatcher"
	watcherPath  = dbus.ObjectPath("/StatusNotifierWatcher")
	watcherIface = "org.kde.StatusNotifierWatcher"
	itemPath     = dbus.ObjectPath("/StatusNotifierItem")
	itemIface    = "org.kde.StatusNotifierItem"
	menuPath     = dbus.ObjectPath("/MenuBar")
	menuIface    = "com.canonical.dbusmenu"
	propsIface   = "org.freedesktop.DBus.Properties"
)

// sniBackend is the Linux Backend. Every exported method on sniItem and
// sniMenu is called by godbus from its own goroutine, so the state they read
// is behind mu.
type sniBackend struct {
	conn    *dbus.Conn
	busName string
	pixmaps map[State][]Pixmap

	mu       sync.Mutex
	model    Model
	revision uint32

	clicks  clickQueue
	done    chan struct{}
	closeMu sync.Once
	signals chan *dbus.Signal
}

// NewBackend connects to the session bus and puts the icon up. It returns
// ErrNoHost when nothing on the bus would draw it.
func NewBackend(icons fs.FS) (Backend, error) {
	pixmaps, err := loadPixmaps(icons)
	if err != nil {
		return nil, err
	}
	// Not dbus.ConnectSessionBus: its discovery falls back to dbus-launch,
	// and a tray must not start a bus nobody asked for.
	addr := desktop.SessionBusAddress(os.Getenv("DBUS_SESSION_BUS_ADDRESS"), os.Getenv("XDG_RUNTIME_DIR"))
	if addr == "" {
		return nil, errors.New("no session bus: DBUS_SESSION_BUS_ADDRESS and XDG_RUNTIME_DIR are both unset")
	}
	conn, err := dbus.Connect(addr)
	if err != nil {
		return nil, fmt.Errorf("connecting to the session bus: %w", err)
	}
	b, err := newSNI(conn, pixmaps, os.Getpid())
	if err != nil {
		conn.Close()
		return nil, err
	}
	return b, nil
}

// newSNI exports the item and the menu on conn and registers with the
// watcher. On error the caller closes conn.
func newSNI(conn *dbus.Conn, pixmaps map[State][]Pixmap, pid int) (*sniBackend, error) {
	var hasHost bool
	if err := conn.BusObject().Call("org.freedesktop.DBus.NameHasOwner", 0, watcherName).Store(&hasHost); err != nil {
		return nil, fmt.Errorf("asking the session bus for %s: %w", watcherName, err)
	}
	if !hasHost {
		return nil, ErrNoHost
	}
	b := &sniBackend{
		conn:    conn,
		busName: fmt.Sprintf("org.kde.StatusNotifierItem-%d-1", pid),
		pixmaps: pixmaps,
		model:   Model{State: StateError, Tooltip: productName},
		clicks:  newClickQueue(),
		done:    make(chan struct{}),
		signals: make(chan *dbus.Signal, 8),
	}
	item, menu := sniItem{b}, sniMenu{b}
	for _, e := range []struct {
		v     any
		path  dbus.ObjectPath
		iface string
	}{
		{item, itemPath, itemIface},
		{properties{itemIface, b.itemProperties}, itemPath, propsIface},
		{introspect.Introspectable(itemIntrospection), itemPath, "org.freedesktop.DBus.Introspectable"},
		{menu, menuPath, menuIface},
		{properties{menuIface, menuProperties}, menuPath, propsIface},
		{introspect.Introspectable(menuIntrospection), menuPath, "org.freedesktop.DBus.Introspectable"},
	} {
		if err := conn.Export(e.v, e.path, e.iface); err != nil {
			return nil, err
		}
	}
	reply, err := conn.RequestName(b.busName, dbus.NameFlagDoNotQueue)
	if err != nil {
		return nil, fmt.Errorf("requesting %s: %w", b.busName, err)
	}
	if reply != dbus.RequestNameReplyPrimaryOwner {
		return nil, fmt.Errorf("the bus name %s is taken", b.busName)
	}
	// A watcher that restarts -- a panel crash, a shell reload -- forgets
	// every item; the item has to register again when the name comes back.
	if err := conn.AddMatchSignal(
		dbus.WithMatchInterface("org.freedesktop.DBus"),
		dbus.WithMatchMember("NameOwnerChanged"),
		dbus.WithMatchArg(0, watcherName),
	); err != nil {
		return nil, err
	}
	conn.Signal(b.signals)
	if err := b.register(); err != nil {
		return nil, err
	}
	go b.watch()
	return b, nil
}

// registerTimeout bounds the call to the watcher: one that never answers must
// not hang the tray's start, or the goroutine that re-registers.
const registerTimeout = 5 * time.Second

func (b *sniBackend) register() error {
	ctx, cancel := context.WithTimeout(context.Background(), registerTimeout)
	defer cancel()
	call := b.conn.Object(watcherName, watcherPath).CallWithContext(ctx, watcherIface+".RegisterStatusNotifierItem", 0, b.busName)
	if call.Err != nil {
		return fmt.Errorf("registering with %s: %w", watcherName, call.Err)
	}
	return nil
}

// watch re-registers when the watcher comes back, and ends the tray when the
// bus connection is lost: an icon nobody can see is not worth a process.
func (b *sniBackend) watch() {
	for {
		select {
		case <-b.done:
			return
		case sig, ok := <-b.signals:
			if !ok {
				b.stop()
				return
			}
			if sig.Name != "org.freedesktop.DBus.NameOwnerChanged" || len(sig.Body) != 3 {
				continue
			}
			if newOwner, _ := sig.Body[2].(string); newOwner != "" {
				_ = b.register()
			}
		}
	}
}

func (b *sniBackend) stop() {
	b.closeMu.Do(func() { close(b.done) })
}

// Show swaps the model in and tells the host what changed.
func (b *sniBackend) Show(m Model) error {
	b.mu.Lock()
	old := b.model
	b.model = m
	layoutChanged := !sameItems(old.Items, m.Items)
	if layoutChanged {
		b.revision++
	}
	rev := b.revision
	b.mu.Unlock()

	var errs []error
	emit := func(path dbus.ObjectPath, name string, args ...any) {
		if err := b.conn.Emit(path, name, args...); err != nil {
			errs = append(errs, err)
		}
	}
	if old.State != m.State {
		emit(itemPath, itemIface+".NewIcon")
	}
	if old.Tooltip != m.Tooltip {
		emit(itemPath, itemIface+".NewToolTip")
	}
	if layoutChanged {
		emit(menuPath, menuIface+".LayoutUpdated", rev, int32(0))
	}
	if len(errs) > 0 {
		return fmt.Errorf("telling the tray host: %w", errs[0])
	}
	return nil
}

func (b *sniBackend) Clicks() <-chan Action { return b.clicks }
func (b *sniBackend) Done() <-chan struct{} { return b.done }

func (b *sniBackend) Close() error {
	b.stop()
	b.conn.RemoveSignal(b.signals)
	_, _ = b.conn.ReleaseName(b.busName)
	return b.conn.Close()
}

func sameItems(a, b []Item) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// sniItem is org.kde.StatusNotifierItem's methods.
type sniItem struct{ b *sniBackend }

// Activate is a primary click on the icon: open the dashboard, as clicking an
// application's icon opens its window.
func (s sniItem) Activate(x, y int32) *dbus.Error {
	s.b.clicks.send(ActionOpen)
	return nil
}

func (s sniItem) SecondaryActivate(x, y int32) *dbus.Error      { return nil }
func (s sniItem) ContextMenu(x, y int32) *dbus.Error            { return nil }
func (s sniItem) Scroll(delta int32, orient string) *dbus.Error { return nil }

// tooltipWire is the ToolTip property, signature (sa(iiay)ss). Pixmap is
// already the (iiay) wire shape.
type tooltipWire struct {
	IconName   string
	IconPixmap []Pixmap
	Title      string
	Text       string
}

// properties is one object's org.freedesktop.DBus.Properties, answered from
// a function so the values are always the current model's. Every property is
// read-only.
type properties struct {
	iface string
	all   func() map[string]dbus.Variant
}

func (p properties) Get(iface, name string) (dbus.Variant, *dbus.Error) {
	if iface != p.iface {
		return dbus.Variant{}, unknownInterface(iface)
	}
	v, ok := p.all()[name]
	if !ok {
		return dbus.Variant{}, unknownProperty(name)
	}
	return v, nil
}

func (p properties) GetAll(iface string) (map[string]dbus.Variant, *dbus.Error) {
	if iface != p.iface {
		return nil, unknownInterface(iface)
	}
	return p.all(), nil
}

func (p properties) Set(iface, name string, v dbus.Variant) *dbus.Error {
	return dbus.MakeFailedError(fmt.Errorf("%s is read-only", name))
}

// itemProperties is the item's property set. ItemIsMenu is false so that a
// primary click is Activate (open the dashboard) and the menu stays on the
// secondary click, as every host draws it.
func (b *sniBackend) itemProperties() map[string]dbus.Variant {
	b.mu.Lock()
	m := b.model
	b.mu.Unlock()
	return map[string]dbus.Variant{
		"Category":   dbus.MakeVariant("ApplicationStatus"),
		"Id":         dbus.MakeVariant(productName),
		"Title":      dbus.MakeVariant(productName),
		"Status":     dbus.MakeVariant("Active"),
		"WindowId":   dbus.MakeVariant(int32(0)),
		"IconName":   dbus.MakeVariant(""),
		"IconPixmap": dbus.MakeVariant(b.pixmaps[m.State]),
		"ToolTip":    dbus.MakeVariant(tooltipWire{Title: productName, Text: m.Tooltip}),
		"ItemIsMenu": dbus.MakeVariant(false),
		"Menu":       dbus.MakeVariant(menuPath),
	}
}

// menuProperties is the menu's property set. dbusmenu version 3 is what
// libdbusmenu and every host speak.
func menuProperties() map[string]dbus.Variant {
	return map[string]dbus.Variant{
		"Version":       dbus.MakeVariant(uint32(3)),
		"TextDirection": dbus.MakeVariant("ltr"),
		"Status":        dbus.MakeVariant("normal"),
		"IconThemePath": dbus.MakeVariant([]string{}),
	}
}

func unknownInterface(iface string) *dbus.Error {
	return dbus.NewError("org.freedesktop.DBus.Error.UnknownInterface", []any{"no interface " + iface})
}

func unknownProperty(name string) *dbus.Error {
	return dbus.NewError("org.freedesktop.DBus.Error.UnknownProperty", []any{"no property " + name})
}

// menuLayout is one dbusmenu node, signature (ia{sv}av).
type menuLayout struct {
	ID       int32
	Props    map[string]dbus.Variant
	Children []dbus.Variant
}

// rootID is the menu's root node.
const rootID int32 = 0

// actionIDBase puts every item that acts on an id of its own, fixed by the
// action rather than by its position. A host may send a click against the
// layout it last drew, after Show has replaced it: with positional ids a
// click on "Open compact" in a menu that has since lost a row would land on
// "Quit tray". Rows that do nothing keep positional ids below the base, and
// a stale click on one of those acts on nothing.
const actionIDBase int32 = 1000

// menuID is item i's dbusmenu id.
func menuID(i int, it Item) int32 {
	if it.Action != ActionNone {
		return actionIDBase + int32(it.Action)
	}
	return int32(i + 1)
}

// itemByID finds the item a host names in the current model.
func itemByID(items []Item, id int32) (Item, bool) {
	for i, it := range items {
		if menuID(i, it) == id {
			return it, true
		}
	}
	return Item{}, false
}

// menuItemProperties is a model item as dbusmenu properties.
func menuItemProperties(it Item) map[string]dbus.Variant {
	if it.Kind == ItemSeparator {
		return map[string]dbus.Variant{"type": dbus.MakeVariant("separator")}
	}
	p := map[string]dbus.Variant{
		"label":   dbus.MakeVariant(dbusMenuLabel(it.Label)),
		"enabled": dbus.MakeVariant(it.Enabled),
	}
	if it.Kind == ItemAccount {
		state := int32(0)
		if it.Checked {
			state = 1
		}
		p["toggle-type"] = dbus.MakeVariant("radio")
		p["toggle-state"] = dbus.MakeVariant(state)
	}
	return p
}

// layout is the whole menu. Every node is returned regardless of the depth
// asked for: the menu is one level and a handful of rows.
func layout(items []Item) menuLayout {
	root := menuLayout{
		ID:    rootID,
		Props: map[string]dbus.Variant{"children-display": dbus.MakeVariant("submenu")},
	}
	for i, it := range items {
		root.Children = append(root.Children, dbus.MakeVariant(menuLayout{
			ID:       menuID(i, it),
			Props:    menuItemProperties(it),
			Children: []dbus.Variant{},
		}))
	}
	return root
}

// sniMenu is com.canonical.dbusmenu's methods.
type sniMenu struct{ b *sniBackend }

func (m sniMenu) snapshot() (Model, uint32) {
	m.b.mu.Lock()
	defer m.b.mu.Unlock()
	return m.b.model, m.b.revision
}

func (m sniMenu) GetLayout(parentID, depth int32, names []string) (uint32, menuLayout, *dbus.Error) {
	model, rev := m.snapshot()
	full := layout(model.Items)
	if parentID == rootID {
		return rev, full, nil
	}
	for _, c := range full.Children {
		if n := c.Value().(menuLayout); n.ID == parentID {
			return rev, n, nil
		}
	}
	return rev, menuLayout{}, dbus.MakeFailedError(fmt.Errorf("no menu item %d", parentID))
}

// groupProps is one GetGroupProperties entry, signature (ia{sv}).
type groupProps struct {
	ID    int32
	Props map[string]dbus.Variant
}

func (m sniMenu) GetGroupProperties(ids []int32, names []string) ([]groupProps, *dbus.Error) {
	model, _ := m.snapshot()
	out := []groupProps{}
	for _, id := range ids {
		if it, ok := itemByID(model.Items, id); ok {
			out = append(out, groupProps{id, menuItemProperties(it)})
		}
	}
	return out, nil
}

func (m sniMenu) GetProperty(id int32, name string) (dbus.Variant, *dbus.Error) {
	model, _ := m.snapshot()
	it, found := itemByID(model.Items, id)
	if !found {
		return dbus.Variant{}, dbus.MakeFailedError(fmt.Errorf("no menu item %d", id))
	}
	v, ok := menuItemProperties(it)[name]
	if !ok {
		return dbus.Variant{}, unknownProperty(name)
	}
	return v, nil
}

// Event is a click (or hover, open, close) on an item. Only "clicked" acts.
func (m sniMenu) Event(id int32, eventID string, data dbus.Variant, timestamp uint32) *dbus.Error {
	if eventID != "clicked" {
		return nil
	}
	model, _ := m.snapshot()
	if it, ok := itemByID(model.Items, id); ok {
		m.b.clicks.send(it.Action)
	}
	return nil
}

// menuEvent is one EventGroup entry, signature (isvu).
type menuEvent struct {
	ID        int32
	EventID   string
	Data      dbus.Variant
	Timestamp uint32
}

func (m sniMenu) EventGroup(events []menuEvent) ([]int32, *dbus.Error) {
	model, _ := m.snapshot()
	bad := []int32{}
	for _, e := range events {
		if _, ok := itemByID(model.Items, e.ID); !ok {
			bad = append(bad, e.ID)
			continue
		}
		_ = m.Event(e.ID, e.EventID, e.Data, e.Timestamp)
	}
	return bad, nil
}

func (m sniMenu) AboutToShow(id int32) (bool, *dbus.Error) { return false, nil }

func (m sniMenu) AboutToShowGroup(ids []int32) ([]int32, []int32, *dbus.Error) {
	return []int32{}, []int32{}, nil
}

const itemIntrospection = `<node>
 <interface name="org.kde.StatusNotifierItem">
  <method name="Activate"><arg name="x" type="i" direction="in"/><arg name="y" type="i" direction="in"/></method>
  <method name="SecondaryActivate"><arg name="x" type="i" direction="in"/><arg name="y" type="i" direction="in"/></method>
  <method name="ContextMenu"><arg name="x" type="i" direction="in"/><arg name="y" type="i" direction="in"/></method>
  <method name="Scroll"><arg name="delta" type="i" direction="in"/><arg name="orientation" type="s" direction="in"/></method>
  <property name="Category" type="s" access="read"/>
  <property name="Id" type="s" access="read"/>
  <property name="Title" type="s" access="read"/>
  <property name="Status" type="s" access="read"/>
  <property name="WindowId" type="i" access="read"/>
  <property name="IconName" type="s" access="read"/>
  <property name="IconPixmap" type="a(iiay)" access="read"/>
  <property name="ToolTip" type="(sa(iiay)ss)" access="read"/>
  <property name="ItemIsMenu" type="b" access="read"/>
  <property name="Menu" type="o" access="read"/>
  <signal name="NewTitle"/>
  <signal name="NewIcon"/>
  <signal name="NewToolTip"/>
  <signal name="NewStatus"><arg name="status" type="s"/></signal>
 </interface>
 <interface name="org.freedesktop.DBus.Properties">
  <method name="Get"><arg name="interface" type="s" direction="in"/><arg name="name" type="s" direction="in"/><arg name="value" type="v" direction="out"/></method>
  <method name="GetAll"><arg name="interface" type="s" direction="in"/><arg name="props" type="a{sv}" direction="out"/></method>
  <method name="Set"><arg name="interface" type="s" direction="in"/><arg name="name" type="s" direction="in"/><arg name="value" type="v" direction="in"/></method>
 </interface>
</node>`

const menuIntrospection = `<node>
 <interface name="com.canonical.dbusmenu">
  <method name="GetLayout"><arg name="parentId" type="i" direction="in"/><arg name="recursionDepth" type="i" direction="in"/><arg name="propertyNames" type="as" direction="in"/><arg name="revision" type="u" direction="out"/><arg name="layout" type="(ia{sv}av)" direction="out"/></method>
  <method name="GetGroupProperties"><arg name="ids" type="ai" direction="in"/><arg name="propertyNames" type="as" direction="in"/><arg name="properties" type="a(ia{sv})" direction="out"/></method>
  <method name="GetProperty"><arg name="id" type="i" direction="in"/><arg name="name" type="s" direction="in"/><arg name="value" type="v" direction="out"/></method>
  <method name="Event"><arg name="id" type="i" direction="in"/><arg name="eventId" type="s" direction="in"/><arg name="data" type="v" direction="in"/><arg name="timestamp" type="u" direction="in"/></method>
  <method name="EventGroup"><arg name="events" type="a(isvu)" direction="in"/><arg name="idErrors" type="ai" direction="out"/></method>
  <method name="AboutToShow"><arg name="id" type="i" direction="in"/><arg name="needUpdate" type="b" direction="out"/></method>
  <method name="AboutToShowGroup"><arg name="ids" type="ai" direction="in"/><arg name="updatesNeeded" type="ai" direction="out"/><arg name="idErrors" type="ai" direction="out"/></method>
  <property name="Version" type="u" access="read"/>
  <property name="TextDirection" type="s" access="read"/>
  <property name="Status" type="s" access="read"/>
  <property name="IconThemePath" type="as" access="read"/>
  <signal name="ItemsPropertiesUpdated"><arg type="a(ia{sv})"/><arg type="a(ias)"/></signal>
  <signal name="LayoutUpdated"><arg name="revision" type="u"/><arg name="parent" type="i"/></signal>
  <signal name="ItemActivationRequested"><arg name="id" type="i"/><arg name="timestamp" type="u"/></signal>
 </interface>
</node>`
