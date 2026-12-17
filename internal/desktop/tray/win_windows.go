//go:build windows

package tray

import (
	"errors"
	"fmt"
	"io/fs"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The Windows backend is Shell_NotifyIconW on a hidden window of its own,
// driven by a message loop on one locked OS thread. Everything that touches
// the window, the icon or the menu runs on that thread; Show hands the model
// over by posting a message.
//
// The window is a hidden top-level one rather than a message-only one
// (HWND_MESSAGE): Explorer announces a restart by broadcasting
// "TaskbarCreated" to top-level windows, and an icon that does not hear it is
// gone until the tray restarts.

var (
	user32                          = windows.NewLazySystemDLL("user32.dll")
	shell32                         = windows.NewLazySystemDLL("shell32.dll")
	kernel32                        = windows.NewLazySystemDLL("kernel32.dll")
	procRegisterClassExW            = user32.NewProc("RegisterClassExW")
	procCreateWindowExW             = user32.NewProc("CreateWindowExW")
	procDefWindowProcW              = user32.NewProc("DefWindowProcW")
	procDestroyWindow               = user32.NewProc("DestroyWindow")
	procGetMessageW                 = user32.NewProc("GetMessageW")
	procTranslateMessage            = user32.NewProc("TranslateMessage")
	procDispatchMessageW            = user32.NewProc("DispatchMessageW")
	procPostMessageW                = user32.NewProc("PostMessageW")
	procPostQuitMessage             = user32.NewProc("PostQuitMessage")
	procRegisterWindowMessageW      = user32.NewProc("RegisterWindowMessageW")
	procCreatePopupMenu             = user32.NewProc("CreatePopupMenu")
	procAppendMenuW                 = user32.NewProc("AppendMenuW")
	procTrackPopupMenu              = user32.NewProc("TrackPopupMenu")
	procDestroyMenu                 = user32.NewProc("DestroyMenu")
	procSetForegroundWindow         = user32.NewProc("SetForegroundWindow")
	procGetCursorPos                = user32.NewProc("GetCursorPos")
	procCreateIconFromResourceEx    = user32.NewProc("CreateIconFromResourceEx")
	procDestroyIcon                 = user32.NewProc("DestroyIcon")
	procGetSystemMetrics            = user32.NewProc("GetSystemMetrics")
	procGetDoubleClickTime          = user32.NewProc("GetDoubleClickTime")
	procChangeWindowMessageFilterEx = user32.NewProc("ChangeWindowMessageFilterEx")
	procShellNotifyIconW            = shell32.NewProc("Shell_NotifyIconW")
	procGetModuleHandleW            = kernel32.NewProc("GetModuleHandleW")
)

const (
	wmNull        = 0x0000
	wmDestroy     = 0x0002
	wmClose       = 0x0010
	wmLButtonUp   = 0x0202
	wmRButtonUp   = 0x0205
	wmContextMenu = 0x007B
	wmApp         = 0x8000
	// wmTray is the icon's callback message; wmApply asks the loop to show
	// the model Show stored.
	wmTray  = wmApp + 1
	wmApply = wmApp + 2

	nimAdd    = 0
	nimModify = 1
	nimDelete = 2

	nifMessage = 0x1
	nifIcon    = 0x2
	nifTip     = 0x4

	mfString    = 0x0
	mfGrayed    = 0x1
	mfChecked   = 0x8
	mfSeparator = 0x800

	tpmRightButton = 0x0002
	tpmBottomAlign = 0x0020
	tpmNoNotify    = 0x0080
	tpmReturnCmd   = 0x0100

	smCxSmIcon = 49
	smCySmIcon = 50

	// iconVersion is the format CreateIconFromResourceEx is told the bytes
	// are in: 3.0, which covers both BMP and PNG images.
	iconVersion = 0x00030000

	errorClassAlreadyExists = 1410

	msgfltAllow = 1

	// trayID is the icon's id on the window; there is one.
	trayID = 1
)

type wndClassEx struct {
	Size       uint32
	Style      uint32
	WndProc    uintptr
	ClsExtra   int32
	WndExtra   int32
	Instance   windows.Handle
	Icon       windows.Handle
	Cursor     windows.Handle
	Background windows.Handle
	MenuName   *uint16
	ClassName  *uint16
	IconSm     windows.Handle
}

type point struct{ X, Y int32 }

type msg struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      point
	Private uint32
}

// notifyIconData is NOTIFYICONDATAW. Go's natural alignment lays it out as
// the C compiler does on both 64-bit targets.
type notifyIconData struct {
	Size             uint32
	Wnd              uintptr
	ID               uint32
	Flags            uint32
	CallbackMessage  uint32
	Icon             windows.Handle
	Tip              [128]uint16
	State            uint32
	StateMask        uint32
	Info             [256]uint16
	TimeoutOrVersion uint32
	InfoTitle        [64]uint16
	InfoFlags        uint32
	GUIDItem         windows.GUID
	BalloonIcon      windows.Handle
}

// winBackend is the Windows Backend.
type winBackend struct {
	mu    sync.Mutex
	model Model

	// Owned by the loop's thread.
	hwnd           uintptr
	icons          map[State]windows.Handle
	taskbarCreated uint32
	lastOpen       time.Time

	clicks clickQueue
	done   chan struct{}
}

// current is the window procedure's receiver. A process has one tray.
var (
	current      atomic.Pointer[winBackend]
	callbackOnce sync.Once
	wndProcPtr   uintptr
)

// NewBackend starts the loop and puts the icon up.
func NewBackend(icons fs.FS) (Backend, error) {
	imgs, err := loadICOs(icons)
	if err != nil {
		return nil, err
	}
	for _, p := range []*windows.LazyProc{procShellNotifyIconW, procCreateWindowExW, procCreateIconFromResourceEx, procGetModuleHandleW} {
		if err := p.Find(); err != nil {
			return nil, fmt.Errorf("no tray on this Windows: %w", err)
		}
	}
	callbackOnce.Do(func() { wndProcPtr = windows.NewCallback(wndProc) })
	b := &winBackend{
		model:  Model{State: StateError, Tooltip: productName},
		icons:  map[State]windows.Handle{},
		clicks: newClickQueue(),
		done:   make(chan struct{}),
	}
	if !current.CompareAndSwap(nil, b) {
		return nil, errors.New("a tray is already running in this process")
	}
	ready := make(chan error, 1)
	go b.loop(imgs, ready)
	if err := <-ready; err != nil {
		return nil, err
	}
	return b, nil
}

func (b *winBackend) loop(imgs map[State][]icoImage, ready chan<- error) {
	runtime.LockOSThread()
	defer close(b.done)
	defer current.Store(nil)
	if err := b.create(imgs); err != nil {
		b.destroyIcons()
		ready <- err
		return
	}
	ready <- nil
	var m msg
	for {
		r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		// 0 is WM_QUIT; -1 is an error, after which there is no loop to run.
		if int32(r) <= 0 {
			break
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
	b.destroyIcons()
}

func (b *winBackend) create(imgs map[State][]icoImage) error {
	instance, _, _ := procGetModuleHandleW.Call(0)
	class, _ := windows.UTF16PtrFromString("ccdadTrayWindow")
	wc := wndClassEx{
		WndProc:   wndProcPtr,
		Instance:  windows.Handle(instance),
		ClassName: class,
	}
	wc.Size = uint32(unsafe.Sizeof(wc))
	if r, _, err := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
		if !errors.Is(err, windows.Errno(errorClassAlreadyExists)) {
			return fmt.Errorf("RegisterClassExW: %w", err)
		}
	}
	title, _ := windows.UTF16PtrFromString(productName)
	hwnd, _, err := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(class)), uintptr(unsafe.Pointer(title)),
		0, 0, 0, 0, 0, 0, 0, instance, 0)
	if hwnd == 0 {
		return fmt.Errorf("CreateWindowExW: %w", err)
	}
	b.hwnd = hwnd

	cx, _, _ := procGetSystemMetrics.Call(smCxSmIcon)
	cy, _, _ := procGetSystemMetrics.Call(smCySmIcon)
	for s, list := range imgs {
		im := pickICO(list, int(cx))
		h, _, err := procCreateIconFromResourceEx.Call(uintptr(unsafe.Pointer(&im.data[0])), uintptr(len(im.data)),
			1, iconVersion, cx, cy, 0)
		if h == 0 {
			procDestroyWindow.Call(hwnd)
			return fmt.Errorf("CreateIconFromResourceEx (%s): %w", s.Name(), err)
		}
		b.icons[s] = windows.Handle(h)
	}

	name, _ := windows.UTF16PtrFromString("TaskbarCreated")
	tc, _, _ := procRegisterWindowMessageW.Call(uintptr(unsafe.Pointer(name)))
	b.taskbarCreated = uint32(tc)
	// An elevated tray does not hear Explorer's broadcast from a lower
	// integrity level unless it lets that one message through.
	if procChangeWindowMessageFilterEx.Find() == nil && tc != 0 {
		procChangeWindowMessageFilterEx.Call(hwnd, tc, msgfltAllow, 0)
	}
	// A failed add is not fatal: Explorer may not be up yet at logon, and
	// TaskbarCreated adds the icon when it is.
	b.notify(nimAdd)
	return nil
}

// doubleClickTime is the user's double-click interval.
func doubleClickTime() time.Duration {
	ms, _, _ := procGetDoubleClickTime.Call()
	return time.Duration(ms) * time.Millisecond
}

func (b *winBackend) destroyIcons() {
	for s, h := range b.icons {
		procDestroyIcon.Call(uintptr(h))
		delete(b.icons, s)
	}
}

// notify sends the current model to Explorer. It runs on the loop's thread.
func (b *winBackend) notify(op uintptr) bool {
	b.mu.Lock()
	m := b.model
	b.mu.Unlock()
	nid := notifyIconData{
		Wnd:             b.hwnd,
		ID:              trayID,
		Flags:           nifMessage | nifIcon | nifTip,
		CallbackMessage: wmTray,
		Icon:            b.icons[m.State],
	}
	nid.Size = uint32(unsafe.Sizeof(nid))
	copy(nid.Tip[:], utf16Fixed(m.Tooltip, len(nid.Tip)))
	r, _, _ := procShellNotifyIconW.Call(op, uintptr(unsafe.Pointer(&nid)))
	return r != 0
}

func (b *winBackend) remove() {
	nid := notifyIconData{Wnd: b.hwnd, ID: trayID}
	nid.Size = uint32(unsafe.Sizeof(nid))
	procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&nid)))
}

// showMenu pops the menu up at the cursor and reports the chosen action. It
// runs on the loop's thread.
func (b *winBackend) showMenu() {
	b.mu.Lock()
	items := append([]Item(nil), b.model.Items...)
	b.mu.Unlock()

	menu, _, _ := procCreatePopupMenu.Call()
	if menu == 0 {
		return
	}
	defer procDestroyMenu.Call(menu)
	for i, it := range items {
		if it.Kind == ItemSeparator {
			procAppendMenuW.Call(menu, mfSeparator, 0, 0)
			continue
		}
		flags := uintptr(mfString)
		if !it.Enabled {
			flags |= mfGrayed
		}
		if it.Checked {
			flags |= mfChecked
		}
		label, err := windows.UTF16PtrFromString(win32MenuLabel(it.Label))
		if err != nil {
			continue
		}
		procAppendMenuW.Call(menu, flags, uintptr(i+1), uintptr(unsafe.Pointer(label)))
	}
	var pt point
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	// Without the foreground the menu does not close when the user clicks
	// elsewhere; the WM_NULL after it is the documented companion.
	procSetForegroundWindow.Call(b.hwnd)
	cmd, _, _ := procTrackPopupMenu.Call(menu, tpmRightButton|tpmBottomAlign|tpmReturnCmd|tpmNoNotify,
		uintptr(pt.X), uintptr(pt.Y), 0, b.hwnd, 0)
	procPostMessageW.Call(b.hwnd, wmNull, 0, 0)
	if id := int(cmd); id >= 1 && id <= len(items) {
		b.clicks.send(items[id-1].Action)
	}
}

func wndProc(hwnd uintptr, message uint32, wParam, lParam uintptr) uintptr {
	b := current.Load()
	if b != nil && hwnd == b.hwnd {
		switch message {
		case wmTray:
			switch lParam & 0xFFFF {
			case wmLButtonUp:
				// A double click is two button-ups; it opens one window.
				if now := time.Now(); now.Sub(b.lastOpen) >= doubleClickTime() {
					b.lastOpen = now
					b.clicks.send(ActionOpen)
				}
			case wmRButtonUp, wmContextMenu:
				b.showMenu()
			}
			return 0
		case wmApply:
			// A modify fails when the icon was never added (Explorer was
			// not up at logon and its broadcast was missed); add it then.
			if !b.notify(nimModify) {
				b.notify(nimAdd)
			}
			return 0
		case wmClose:
			procDestroyWindow.Call(hwnd)
			return 0
		case wmDestroy:
			b.remove()
			procPostQuitMessage.Call(0)
			return 0
		}
		if b.taskbarCreated != 0 && message == b.taskbarCreated {
			b.notify(nimAdd)
			return 0
		}
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, uintptr(message), wParam, lParam)
	return r
}

// Show stores the model and asks the loop to draw it.
func (b *winBackend) Show(m Model) error {
	b.mu.Lock()
	b.model = m
	b.mu.Unlock()
	if r, _, err := procPostMessageW.Call(b.hwnd, wmApply, 0, 0); r == 0 {
		return fmt.Errorf("PostMessageW: %w", err)
	}
	return nil
}

func (b *winBackend) Clicks() <-chan Action { return b.clicks }
func (b *winBackend) Done() <-chan struct{} { return b.done }

// closeWait bounds Close: the loop answers WM_CLOSE in microseconds, unless a
// menu is open, which ends when the window is destroyed.
const closeWait = 5 * time.Second

func (b *winBackend) Close() error {
	select {
	case <-b.done:
		return nil
	default:
	}
	procPostMessageW.Call(b.hwnd, wmClose, 0, 0)
	select {
	case <-b.done:
		return nil
	case <-time.After(closeWait):
		return errors.New("the tray window did not close")
	}
}
