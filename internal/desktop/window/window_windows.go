//go:build windows

package window

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"github.com/jchv/go-webview2/webviewloader"
	"golang.org/x/sys/windows"
)

var (
	user32   = windows.NewLazySystemDLL("user32.dll")
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")

	procRegisterClassExW              = user32.NewProc("RegisterClassExW")
	procCreateWindowExW               = user32.NewProc("CreateWindowExW")
	procDefWindowProcW                = user32.NewProc("DefWindowProcW")
	procDestroyWindow                 = user32.NewProc("DestroyWindow")
	procGetMessageW                   = user32.NewProc("GetMessageW")
	procTranslateMessage              = user32.NewProc("TranslateMessage")
	procDispatchMessageW              = user32.NewProc("DispatchMessageW")
	procPostQuitMessage               = user32.NewProc("PostQuitMessage")
	procPostMessageW                  = user32.NewProc("PostMessageW")
	procShowWindow                    = user32.NewProc("ShowWindow")
	procSetForegroundWindow           = user32.NewProc("SetForegroundWindow")
	procFindWindowW                   = user32.NewProc("FindWindowW")
	procIsIconic                      = user32.NewProc("IsIconic")
	procGetClientRect                 = user32.NewProc("GetClientRect")
	procGetWindowRect                 = user32.NewProc("GetWindowRect")
	procSetWindowPos                  = user32.NewProc("SetWindowPos")
	procAdjustWindowRectEx            = user32.NewProc("AdjustWindowRectEx")
	procMonitorFromRect               = user32.NewProc("MonitorFromRect")
	procSystemParametersInfoW         = user32.NewProc("SystemParametersInfoW")
	procReleaseCapture                = user32.NewProc("ReleaseCapture")
	procLoadCursorW                   = user32.NewProc("LoadCursorW")
	procGetSystemMetrics              = user32.NewProc("GetSystemMetrics")
	procCreateIconFromResourceEx      = user32.NewProc("CreateIconFromResourceEx")
	procSetProcessDpiAwarenessContext = user32.NewProc("SetProcessDpiAwarenessContext")
	procGetDpiForSystem               = user32.NewProc("GetDpiForSystem")
	procGetDpiForWindow               = user32.NewProc("GetDpiForWindow")
	procGetConsoleProcessList         = kernel32.NewProc("GetConsoleProcessList")
	procFreeConsole                   = kernel32.NewProc("FreeConsole")
)

const (
	wsOverlappedWindow = 0x00CF0000
	wsPopup            = 0x80000000
	wsSysMenu          = 0x00080000
	wsMinimizeBox      = 0x00020000
	wsExTopmost        = 0x00000008

	cwUseDefault = 0x80000000

	wmDestroy       = 0x0002
	wmMove          = 0x0003
	wmSize          = 0x0005
	wmActivate      = 0x0006
	wmNCLButtonDown = 0x00A1
	wmExitSizeMove  = 0x0232
	wmDPIChanged    = 0x02E0

	htCaption = 2

	swShow    = 5
	swRestore = 9

	swpNoZOrder   = 0x0004
	swpNoActivate = 0x0010

	smCxIcon   = 11
	smCxSmIcon = 49

	spiGetWorkArea = 0x0030

	monitorDefaultToNull = 0

	idcArrow = 32512

	mbIconError = 0x00000010

	coinitApartmentThreaded = 0x2

	// DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2
	dpiPerMonitorAwareV2 = ^uintptr(3)

	// COREWEBVIEW2_MOVE_FOCUS_REASON_PROGRAMMATIC
	moveFocusProgrammatic = 0
)

type rect struct{ Left, Top, Right, Bottom int32 }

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

type wndClassEx struct {
	Size       uint32
	Style      uint32
	WndProc    uintptr
	ClsExtra   int32
	WndExtra   int32
	Instance   windows.Handle
	Icon       uintptr
	Cursor     uintptr
	Background uintptr
	MenuName   *uint16
	ClassName  *uint16
	IconSm     uintptr
}

// app is the one window this process shows. A process runs one Run, and the
// window procedure finds its state here.
type app struct {
	opts   Options
	origin *url.URL
	hwnd   uintptr
	dpi    uint32

	pin         runtime.Pinner
	environment *comObject
	controller  *comObject
	webview     *comObject

	// bounds is the client rectangle handed to the controller. It lives in
	// the heap-allocated app, not on a stack, because its address reaches
	// the callee through rectArg rather than through a conversion at the
	// call itself.
	bounds rect

	err error
}

var (
	current      *app
	wndProcOnce  sync.Once
	wndProcEntry uintptr
)

// Run shows the window and returns when it is closed. A second Run for the
// same mode, in any process of this logon session, focuses the first window
// and returns nil. Every failure is also shown in a message box: `ccdad app`
// is usually started from a shortcut, with no console anyone will read.
func Run(opts Options) error {
	err := run(opts)
	if err != nil {
		messageBox(err.Error())
	}
	return err
}

func run(opts Options) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	// The loader is looked up by name before its embedded copy is used. Take
	// the current directory out of that search, so a WebView2Loader.dll left
	// in whatever folder the shortcut starts in is never the one loaded. The
	// executable's folder and PATH are still searched: whoever can write
	// there can already replace what ccdad runs. The search is not narrowed
	// process-wide (SetDefaultDllDirectories) because that also changes how
	// the WebView2 runtime's own DLLs find their dependencies.
	_ = windows.SetDllDirectory("")

	version, err := webviewloader.GetInstalledVersion()
	if err != nil {
		return fmt.Errorf("the WebView2 loader failed: %w", err)
	}
	if version == "" {
		return ErrNoRuntime
	}

	name, err := windows.UTF16PtrFromString(MutexName(opts.Mini))
	if err != nil {
		return err
	}
	mutex, err := windows.CreateMutex(nil, false, name)
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		focusExisting(opts.Mini)
		_ = windows.CloseHandle(mutex)
		return nil
	}
	if err != nil {
		return fmt.Errorf("the single-instance lock failed: %w", err)
	}
	defer windows.CloseHandle(mutex)

	raw, err := opts.URL()
	if err != nil {
		return err
	}
	origin, err := CheckURL(raw)
	if err != nil {
		return err
	}

	// S_FALSE, which the binding returns as an Errno, means COM was already
	// initialised on this thread; it still wants the matching uninitialise.
	if err := windows.CoInitializeEx(0, coinitApartmentThreaded); err != nil && err != syscall.Errno(windows.S_FALSE) {
		return fmt.Errorf("COM initialisation failed: %w", err)
	}
	defer windows.CoUninitialize()

	if procSetProcessDpiAwarenessContext.Find() == nil {
		procSetProcessDpiAwarenessContext.Call(dpiPerMonitorAwareV2)
	}

	a := &app{opts: opts, origin: origin, dpi: systemDPI()}
	defer a.pin.Unpin()
	current = a
	defer func() { current = nil }()

	if err := a.createWindow(); err != nil {
		return err
	}
	if err := a.startWebView(); err != nil {
		procDestroyWindow.Call(a.hwnd)
		return err
	}
	messageLoop()
	return a.err
}

// focusExisting brings the running window of this mode forward. The new
// launch is the foreground process, which is what lets it hand the
// foreground to another one.
func focusExisting(mini bool) {
	class, _ := windows.UTF16PtrFromString(ClassName)
	title, _ := windows.UTF16PtrFromString(Title(mini))
	hwnd, _, _ := procFindWindowW.Call(uintptr(unsafe.Pointer(class)), uintptr(unsafe.Pointer(title)))
	if hwnd == 0 {
		// The other instance holds the lock but has not shown its window
		// yet; it is about to.
		return
	}
	if iconic, _, _ := procIsIconic.Call(hwnd); iconic != 0 {
		procShowWindow.Call(hwnd, swRestore)
	}
	procSetForegroundWindow.Call(hwnd)
}

func systemDPI() uint32 {
	if procGetDpiForSystem.Find() != nil {
		return 96
	}
	dpi, _, _ := procGetDpiForSystem.Call()
	if dpi == 0 {
		return 96
	}
	return uint32(dpi)
}

func (a *app) style() (style, exStyle uintptr) {
	if a.opts.Mini {
		return wsPopup | wsSysMenu | wsMinimizeBox, wsExTopmost
	}
	return wsOverlappedWindow, 0
}

func (a *app) createWindow() error {
	wndProcOnce.Do(func() { wndProcEntry = windows.NewCallback(wndProc) })

	var instance windows.Handle
	if err := windows.GetModuleHandleEx(0, nil, &instance); err != nil {
		return err
	}
	class, err := windows.UTF16PtrFromString(ClassName)
	if err != nil {
		return err
	}
	cursor, _, _ := procLoadCursorW.Call(0, idcArrow)
	wc := wndClassEx{
		WndProc:   wndProcEntry,
		Instance:  instance,
		Icon:      a.icon(smCxIcon),
		IconSm:    a.icon(smCxSmIcon),
		Cursor:    cursor,
		ClassName: class,
	}
	wc.Size = uint32(unsafe.Sizeof(wc))
	if atom, _, callErr := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); atom == 0 {
		return fmt.Errorf("registering the window class failed: %v", callErr)
	}

	style, exStyle := a.style()
	cw, ch := Size(a.opts.Mini)
	r := rect{Right: int32(Scale(cw, a.dpi)), Bottom: int32(Scale(ch, a.dpi))}
	procAdjustWindowRectEx.Call(uintptr(unsafe.Pointer(&r)), style, 0, exStyle)
	w, h := uintptr(r.Right-r.Left), uintptr(r.Bottom-r.Top)

	x, y := uintptr(cwUseDefault), uintptr(cwUseDefault)
	if p, ok := a.startPosition(int32(w), int32(h)); ok {
		x, y = uintptr(int(p.X)), uintptr(int(p.Y))
	}
	title, err := windows.UTF16PtrFromString(Title(a.opts.Mini))
	if err != nil {
		return err
	}
	hwnd, _, callErr := procCreateWindowExW.Call(exStyle, uintptr(unsafe.Pointer(class)), uintptr(unsafe.Pointer(title)),
		style, x, y, w, h, 0, 0, uintptr(instance), 0)
	if hwnd == 0 {
		return fmt.Errorf("creating the window failed: %v", callErr)
	}
	a.hwnd = hwnd
	// The size above is in the system DPI. A window placed on a monitor with
	// another scale gets no WM_DPICHANGED for where it was born, so adopt
	// that monitor's DPI here.
	if procGetDpiForWindow.Find() == nil {
		if dpi, _, _ := procGetDpiForWindow.Call(hwnd); dpi != 0 {
			a.rescale(uint32(dpi))
		}
	}
	return nil
}

// startPosition is the remembered position when it is still on a screen,
// and otherwise, for the mini window, the work area's bottom-right corner. A
// popup has no system default position; the full window takes the system's.
func (a *app) startPosition(w, h int32) (Position, bool) {
	if p, ok := LoadPosition(a.opts.StateDir, a.opts.Mini); ok {
		r := rect{Left: int32(p.X), Top: int32(p.Y), Right: int32(p.X) + w, Bottom: int32(p.Y) + h}
		if m, _, _ := procMonitorFromRect.Call(uintptr(unsafe.Pointer(&r)), monitorDefaultToNull); m != 0 {
			return p, true
		}
	}
	if !a.opts.Mini {
		return Position{}, false
	}
	var work rect
	if ok, _, _ := procSystemParametersInfoW.Call(spiGetWorkArea, 0, uintptr(unsafe.Pointer(&work)), 0); ok == 0 {
		return Position{}, false
	}
	return Corner(Rect{Left: int(work.Left), Top: int(work.Top), Right: int(work.Right), Bottom: int(work.Bottom)},
		int(w), int(h), Scale(miniMargin, a.dpi)), true
}

// icon makes the class icon at one system size from the .ico in Options. No
// icon, or one that does not decode, is the system default: the window still
// opens.
func (a *app) icon(metric uintptr) uintptr {
	size, _, _ := procGetSystemMetrics.Call(metric)
	img, err := PickIcon(a.opts.Icon, int(size))
	if err != nil || len(img.Data) == 0 {
		return 0
	}
	const iconVersion = 0x00030000
	h, _, _ := procCreateIconFromResourceEx.Call(uintptr(unsafe.Pointer(&img.Data[0])), uintptr(len(img.Data)),
		1, iconVersion, size, size, 0)
	return h
}

// startWebView creates the WebView2 environment. The rest of the start-up
// happens in its completion handlers, on this thread, inside the message
// loop.
func (a *app) startWebView() error {
	dataDir, err := windows.UTF16PtrFromString(filepath.Join(a.opts.StateDir, "webview2"))
	if err != nil {
		return err
	}
	envDone := newHandler(&a.pin, func(hr uintptr, env *comObject) {
		if err := hresult(hr); err != nil || env == nil {
			a.fail(fmt.Errorf("creating the WebView2 environment failed: %v", err))
			return
		}
		// The completion handler lends env; keep a reference for the
		// window's lifetime.
		env.addRef()
		a.environment = env
		ctlDone := newHandler(&a.pin, a.controllerCreated)
		if err := env.call(slotEnvCreateController, a.hwnd, ctlDone.ptr()); err != nil {
			a.fail(fmt.Errorf("creating the WebView2 controller failed: %w", err))
		}
	})
	hr, err := webviewloader.CreateCoreWebView2EnvironmentWithOptions(nil, dataDir, 0, envDone.ptr())
	if err != nil {
		return fmt.Errorf("the WebView2 loader failed: %w", err)
	}
	if err := hresult(hr); err != nil {
		return fmt.Errorf("creating the WebView2 environment failed: %w", err)
	}
	return nil
}

func (a *app) controllerCreated(hr uintptr, ctl *comObject) {
	if err := hresult(hr); err != nil || ctl == nil {
		a.fail(fmt.Errorf("creating the WebView2 controller failed: %v", err))
		return
	}
	// Lent by the completion handler, like env; get_CoreWebView2 below hands
	// over a reference of its own.
	ctl.addRef()
	a.controller = ctl
	var wv *comObject
	if err := ctl.call(slotCtlGetCoreWebView2, uintptr(unsafe.Pointer(&wv))); err != nil || wv == nil {
		a.fail(fmt.Errorf("reading the WebView2 control failed: %v", err))
		return
	}
	a.webview = wv
	if err := a.configure(); err != nil {
		a.fail(err)
		return
	}
	a.resize()
	_ = ctl.putBool(slotCtlPutIsVisible, true)
	procShowWindow.Call(a.hwnd, swShow)
	procSetForegroundWindow.Call(a.hwnd)
	detachOwnConsole()
}

// configure turns off what a browser has and a dashboard shell must not
// (context menu, developer tools, status bar, zoom), installs the
// navigation policy, and loads the page.
func (a *app) configure() error {
	var settings *comObject
	if err := a.webview.call(slotWVGetSettings, uintptr(unsafe.Pointer(&settings))); err != nil {
		return fmt.Errorf("reading the WebView2 settings failed: %w", err)
	}
	for _, slot := range []int{slotSetPutAreDefaultContextMenusEnabled, slotSetPutAreDevToolsEnabled,
		slotSetPutIsStatusBarEnabled, slotSetPutIsZoomControlEnabled} {
		if err := settings.putBool(slot, false); err != nil {
			settings.release()
			return fmt.Errorf("configuring WebView2 failed: %w", err)
		}
	}
	settings.release()

	if err := a.webview.addHandler(slotWVAddNavigationStarting, newHandler(&a.pin, a.navigationStarting)); err != nil {
		return err
	}
	if err := a.webview.addHandler(slotWVAddNewWindowRequested, newHandler(&a.pin, a.newWindowRequested)); err != nil {
		return err
	}
	if a.opts.Mini {
		if err := a.webview.addHandler(slotWVAddWebMessageReceived, newHandler(&a.pin, a.messageReceived)); err != nil {
			return err
		}
		script, err := windows.UTF16PtrFromString(DragScript)
		if err != nil {
			return err
		}
		if err := a.webview.call(slotWVAddScriptToExecuteOnDocumentCreated, uintptr(unsafe.Pointer(script)), 0); err != nil {
			return err
		}
	}
	target, err := windows.UTF16PtrFromString(a.origin.String())
	if err != nil {
		return err
	}
	return a.webview.call(slotWVNavigate, uintptr(unsafe.Pointer(target)))
}

// navigationStarting applies Navigation to every top-level navigation.
func (a *app) navigationStarting(_ uintptr, args *comObject) {
	uri, err := args.getString(slotNavArgsGetURI)
	if err != nil {
		_ = args.putBool(slotNavArgsPutCancel, true)
		return
	}
	if nav := Navigation(a.origin, uri); nav != NavAllow {
		_ = args.putBool(slotNavArgsPutCancel, true)
		a.external(nav, uri)
	}
}

// newWindowRequested never lets the page open a second WebView2 window; the
// target is treated as a navigation would be, and its own origin stays here.
func (a *app) newWindowRequested(_ uintptr, args *comObject) {
	_ = args.putBool(slotNewWinArgsPutHandled, true)
	uri, err := args.getString(slotNewWinArgsGetURI)
	if err != nil {
		return
	}
	nav := Navigation(a.origin, uri)
	if nav == NavAllow {
		target, err := windows.UTF16PtrFromString(uri)
		if err == nil {
			_ = a.webview.call(slotWVNavigate, uintptr(unsafe.Pointer(target)))
		}
		return
	}
	a.external(nav, uri)
}

func (a *app) external(nav Nav, uri string) {
	if nav == NavExternal && a.opts.OpenExternal != nil {
		_ = a.opts.OpenExternal(uri)
	}
}

// messageReceived handles what DragScript posts. The move loop is started by
// a posted message rather than a sent one, so it runs from the message loop
// and not inside WebView2's own callback.
func (a *app) messageReceived(_ uintptr, args *comObject) {
	m, err := args.getString(slotMsgArgsTryGetWebMessageAsString)
	if err != nil || m != MessageDrag {
		return
	}
	procReleaseCapture.Call()
	procPostMessageW.Call(a.hwnd, wmNCLButtonDown, htCaption, 0)
}

func (a *app) resize() {
	if a.controller == nil {
		return
	}
	procGetClientRect.Call(a.hwnd, uintptr(unsafe.Pointer(&a.bounds)))
	_ = a.controller.call(slotCtlPutBounds, rectArg(&a.bounds)...)
}

func (a *app) savePosition() {
	var r rect
	if ok, _, _ := procGetWindowRect.Call(a.hwnd, uintptr(unsafe.Pointer(&r))); ok == 0 {
		return
	}
	if err := SavePosition(a.opts.StateDir, a.opts.Mini, Position{X: int(r.Left), Y: int(r.Top)}); err != nil {
		fmt.Fprintf(os.Stderr, "ccdad: remembering the window position failed: %v\n", err)
	}
}

// rescale keeps the window the same size in 96-DPI units when it moves to a
// monitor with another scale. The suggested rectangle in lParam is not read:
// lParam is a pointer for this message only, and the window procedure takes
// it as an integer for all of them.
func (a *app) rescale(dpi uint32) {
	if dpi == 0 || dpi == a.dpi {
		return
	}
	var r rect
	procGetWindowRect.Call(a.hwnd, uintptr(unsafe.Pointer(&r)))
	w := int(r.Right-r.Left) * int(dpi) / int(a.dpi)
	h := int(r.Bottom-r.Top) * int(dpi) / int(a.dpi)
	a.dpi = dpi
	procSetWindowPos.Call(a.hwnd, 0, uintptr(int(r.Left)), uintptr(int(r.Top)), uintptr(w), uintptr(h), swpNoZOrder|swpNoActivate)
}

// fail records the first start-up error and closes the window, which ends
// the message loop and returns the error from Run.
func (a *app) fail(err error) {
	if a.err == nil {
		a.err = err
	}
	procDestroyWindow.Call(a.hwnd)
}

func wndProc(hwnd, message, wParam, lParam uintptr) uintptr {
	a := current
	if a != nil && a.hwnd == hwnd {
		switch message {
		case wmSize:
			a.resize()
		case wmMove:
			if a.controller != nil {
				_ = a.controller.call(slotCtlNotifyParentWindowPositionChanged)
			}
		case wmActivate:
			if wParam&0xFFFF != 0 && a.controller != nil {
				_ = a.controller.call(slotCtlMoveFocus, moveFocusProgrammatic)
			}
		case wmExitSizeMove:
			a.savePosition()
		case wmDPIChanged:
			a.rescale(uint32(wParam >> 16 & 0xFFFF))
			return 0
		case wmDestroy:
			if a.controller != nil {
				_ = a.controller.call(slotCtlClose)
			}
			a.webview.release()
			a.controller.release()
			a.environment.release()
			a.controller, a.webview, a.environment = nil, nil, nil
			procPostQuitMessage.Call(0)
			return 0
		}
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, message, wParam, lParam)
	return r
}

func messageLoop() {
	var m msg
	for {
		r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			return
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
}

// detachOwnConsole lets go of a console nobody else is attached to. A
// shortcut or the Run box starts ccdad.exe, a console program, with a fresh
// console of its own; once the window is up that black box is only clutter,
// and releasing it closes it. A console shared with a shell is left alone.
func detachOwnConsole() {
	if procGetConsoleProcessList.Find() != nil || procFreeConsole.Find() != nil {
		return
	}
	var pids [2]uint32
	if n, _, _ := procGetConsoleProcessList.Call(uintptr(unsafe.Pointer(&pids[0])), uintptr(len(pids))); n == 1 {
		procFreeConsole.Call()
	}
}

func messageBox(text string) {
	t, err := windows.UTF16PtrFromString(text)
	if err != nil {
		return
	}
	caption, _ := windows.UTF16PtrFromString("ccdad")
	_, _ = windows.MessageBox(0, t, caption, mbIconError)
}
