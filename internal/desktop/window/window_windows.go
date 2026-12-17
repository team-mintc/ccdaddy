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
	"time"
	"unsafe"

	"github.com/jchv/go-webview2/webviewloader"
	"golang.org/x/sys/windows"

	"github.com/team-mintc/ccdaddy/internal/desktop/dpi"
	"github.com/team-mintc/ccdaddy/internal/desktop/ico"
	"github.com/team-mintc/ccdaddy/internal/desktop/shellpolicy"
)

var (
	user32   = windows.NewLazySystemDLL("user32.dll")
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")

	procRegisterClassExW         = user32.NewProc("RegisterClassExW")
	procCreateWindowExW          = user32.NewProc("CreateWindowExW")
	procDefWindowProcW           = user32.NewProc("DefWindowProcW")
	procDestroyWindow            = user32.NewProc("DestroyWindow")
	procGetMessageW              = user32.NewProc("GetMessageW")
	procTranslateMessage         = user32.NewProc("TranslateMessage")
	procDispatchMessageW         = user32.NewProc("DispatchMessageW")
	procPostQuitMessage          = user32.NewProc("PostQuitMessage")
	procPostMessageW             = user32.NewProc("PostMessageW")
	procSendMessageW             = user32.NewProc("SendMessageW")
	procShowWindow               = user32.NewProc("ShowWindow")
	procSetForegroundWindow      = user32.NewProc("SetForegroundWindow")
	procFindWindowW              = user32.NewProc("FindWindowW")
	procIsIconic                 = user32.NewProc("IsIconic")
	procGetClientRect            = user32.NewProc("GetClientRect")
	procGetWindowRect            = user32.NewProc("GetWindowRect")
	procIsZoomed                 = user32.NewProc("IsZoomed")
	procSetWindowPos             = user32.NewProc("SetWindowPos")
	procAdjustWindowRectEx       = user32.NewProc("AdjustWindowRectEx")
	procAdjustWindowRectExForDpi = user32.NewProc("AdjustWindowRectExForDpi")
	procEnumDisplayMonitors      = user32.NewProc("EnumDisplayMonitors")
	procGetMonitorInfoW          = user32.NewProc("GetMonitorInfoW")
	procSetTimer                 = user32.NewProc("SetTimer")
	procKillTimer                = user32.NewProc("KillTimer")
	procSystemParametersInfoW    = user32.NewProc("SystemParametersInfoW")
	procReleaseCapture           = user32.NewProc("ReleaseCapture")
	procLoadCursorW              = user32.NewProc("LoadCursorW")
	procGetConsoleProcessList    = kernel32.NewProc("GetConsoleProcessList")
	procFreeConsole              = kernel32.NewProc("FreeConsole")
	procRtlMoveMemory            = kernel32.NewProc("RtlMoveMemory")
)

const (
	wsOverlappedWindow = 0x00CF0000
	wsPopup            = 0x80000000
	wsSysMenu          = 0x00080000
	wsMinimizeBox      = 0x00020000
	wsExTopmost        = 0x00000008

	cwUseDefault = 0x80000000

	wmDestroy       = 0x0002
	wmClose         = 0x0010
	wmSetIcon       = 0x0080
	wmMove          = 0x0003
	wmSize          = 0x0005
	wmActivate      = 0x0006
	wmNCLButtonDown = 0x00A1
	wmTimer         = 0x0113
	wmExitSizeMove  = 0x0232
	wmDPIChanged    = 0x02E0
	wmApp           = 0x8000
	// wmRecover asks the loop to carry out a Recovery (wParam) from a
	// ProcessFailure (lParam), outside WebView2's own callback.
	wmRecover = wmApp + 1
	// wmReopened hands the loop the fresh URL a reopen fetched.
	wmReopened = wmApp + 2

	// reopenTimer is the SetTimer id of a reopen waiting out its backoff.
	reopenTimer = 1
	// smokeTimer is the SetTimer id that ends a smoke run whose page never
	// loaded.
	smokeTimer = 2

	htCaption = 2

	iconSmall = 0
	iconBig   = 1

	swShow    = 5
	swRestore = 9

	swpNoMove     = 0x0002
	swpNoZOrder   = 0x0004
	swpNoActivate = 0x0010

	spiGetWorkArea = 0x0030

	idcArrow = 32512

	mbIconError = 0x00000010

	coinitApartmentThreaded = 0x2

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

type monitorInfo struct {
	Size    uint32
	Monitor rect
	Work    rect
	Flags   uint32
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
	icons  []ico.Image
	// winIcons are the ICON_SMALL and ICON_BIG handles set on the window
	// for its current DPI.
	winIcons [2]windows.Handle

	phase    phase
	failures FailurePolicy
	reopen   shellpolicy.Reopen
	// reopened carries a reopen's fetched URL, or its error, from the
	// goroutine that fetched it to the loop; wmReopened says it is there.
	reopened chan reopenResult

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

	// smokeLoaded and smokeTitle are a smoke run's verdict: the page's
	// load event arrived, with this title.
	smokeLoaded bool
	smokeTitle  string
}

// phase is where the window is in its life. A WebView2 completion handler
// can run in any of them: a control created again after a process failure
// may finish after the user closed the window.
type phase int

const (
	// phaseStarting is before the page is first shown; the window is hidden.
	phaseStarting phase = iota
	// phaseShown is the window on the screen.
	phaseShown
	// phaseClosed is after WM_DESTROY: nothing WebView2 hands over is kept.
	phaseClosed
)

type reopenResult struct {
	url string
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
	if err != nil && opts.Smoke == nil {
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
		_ = windows.CloseHandle(mutex)
		if opts.Smoke != nil {
			// Focusing the running window would report a page this run
			// never loaded.
			return fmt.Errorf("a %q window is already open; close it before a smoke run", Title(opts.Mini))
		}
		focusExisting(opts.Mini)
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
	origin, err := shellpolicy.CheckAppURL(raw)
	if err != nil {
		return err
	}

	// Before COM: an apartment-threaded CoInitializeEx creates a hidden
	// window, and the awareness must be set before the process's first one.
	dpi.DeclareAware()

	// S_FALSE, which the binding returns as an Errno, means COM was already
	// initialised on this thread; it still wants the matching uninitialise.
	if err := windows.CoInitializeEx(0, coinitApartmentThreaded); err != nil && err != syscall.Errno(windows.S_FALSE) {
		return fmt.Errorf("COM initialisation failed: %w", err)
	}
	defer windows.CoUninitialize()

	a := &app{opts: opts, origin: origin, dpi: dpi.System(), reopened: make(chan reopenResult, 1)}
	// No icon, or one that does not parse, is the system default: the
	// window still opens.
	a.icons, _ = ico.Parse(opts.Icon)
	defer a.pin.Unpin()
	defer a.destroyIcons()
	current = a
	defer func() { current = nil }()

	if err := a.createWindow(); err != nil {
		return err
	}
	if err := a.startWebView(); err != nil {
		procDestroyWindow.Call(a.hwnd)
		return err
	}
	if opts.Smoke != nil {
		// Without the timer a page that never loads hangs the run instead of
		// failing it.
		if t, _, callErr := procSetTimer.Call(a.hwnd, smokeTimer, uintptr(shellpolicy.SmokeTimeout.Milliseconds()), 0); t == 0 {
			procDestroyWindow.Call(a.hwnd)
			return fmt.Errorf("starting the smoke timer failed: %v", callErr)
		}
	}
	messageLoop()
	if a.err != nil {
		return a.err
	}
	if opts.Smoke != nil {
		if !a.smokeLoaded {
			return errors.New("the window closed before the page finished loading")
		}
		opts.Smoke(a.smokeTitle)
	}
	return nil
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
		Cursor:    cursor,
		ClassName: class,
	}
	wc.Size = uint32(unsafe.Sizeof(wc))
	if atom, _, callErr := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); atom == 0 {
		return fmt.Errorf("registering the window class failed: %v", callErr)
	}

	style, exStyle := a.style()
	w, h := a.outerSize()

	x, y := uintptr(cwUseDefault), uintptr(cwUseDefault)
	if p, ok := a.startPosition(w, h); ok {
		x, y = uintptr(int(p.X)), uintptr(int(p.Y))
	}
	title, err := windows.UTF16PtrFromString(Title(a.opts.Mini))
	if err != nil {
		return err
	}
	hwnd, _, callErr := procCreateWindowExW.Call(exStyle, uintptr(unsafe.Pointer(class)), uintptr(unsafe.Pointer(title)),
		style, x, y, uintptr(w), uintptr(h), 0, 0, uintptr(instance), 0)
	if hwnd == 0 {
		return fmt.Errorf("creating the window failed: %v", callErr)
	}
	a.hwnd = hwnd
	// The size above is in the system DPI. A window placed on a monitor with
	// another scale gets no WM_DPICHANGED for where it was born, so size it
	// for that monitor here, where it stands.
	// The start position is placed again for that size: a mini window
	// grown where it stands would spill past the work area's corner.
	if d := dpi.ForWindow(hwnd); d != a.dpi {
		a.dpi = d
		w, h := a.outerSize()
		flags := uintptr(swpNoZOrder | swpNoActivate)
		var p shellpolicy.Position
		if q, ok := a.startPosition(w, h); ok {
			p = q
		} else {
			flags |= swpNoMove
		}
		procSetWindowPos.Call(hwnd, 0, uintptr(p.X), uintptr(p.Y), uintptr(w), uintptr(h), flags)
	}
	a.applyIcons()
	return nil
}

// outerSize is the window size, frame included, that gives the mode's client
// Size at the window's DPI. The frame is measured at that DPI too where
// Windows can (10 version 1607 and later).
func (a *app) outerSize() (w, h int32) {
	style, exStyle := a.style()
	cw, ch := shellpolicy.Size(a.opts.Mini)
	r := rect{Right: int32(Scale(cw, a.dpi)), Bottom: int32(Scale(ch, a.dpi))}
	if procAdjustWindowRectExForDpi.Find() == nil {
		procAdjustWindowRectExForDpi.Call(uintptr(unsafe.Pointer(&r)), style, 0, exStyle, uintptr(a.dpi))
	} else {
		procAdjustWindowRectEx.Call(uintptr(unsafe.Pointer(&r)), style, 0, exStyle)
	}
	return r.Right - r.Left, r.Bottom - r.Top
}

// startPosition is the remembered position when it is still on a screen,
// and otherwise, for the mini window, the work area's bottom-right corner. A
// popup has no system default position; the full window takes the system's.
func (a *app) startPosition(w, h int32) (shellpolicy.Position, bool) {
	if p, ok := shellpolicy.LoadPosition(a.opts.StateDir, a.opts.Mini); ok &&
		shellpolicy.Restorable(p, int(w), int(h), workAreas()) {
		return p, true
	}
	if !a.opts.Mini {
		return shellpolicy.Position{}, false
	}
	var work rect
	if ok, _, _ := procSystemParametersInfoW.Call(spiGetWorkArea, 0, uintptr(unsafe.Pointer(&work)), 0); ok == 0 {
		return shellpolicy.Position{}, false
	}
	return shellpolicy.Corner(work.policy(), int(w), int(h), Scale(miniMargin, a.dpi)), true
}

func (r rect) policy() shellpolicy.Rect {
	return shellpolicy.Rect{Left: int(r.Left), Top: int(r.Top), Right: int(r.Right), Bottom: int(r.Bottom)}
}

var (
	monitorEnumOnce  sync.Once
	monitorEnumEntry uintptr
	// enumerated collects workAreas' answer. Only the window's thread
	// enumerates, and EnumDisplayMonitors calls back on it before returning.
	enumerated []shellpolicy.Rect
)

// workAreas is every monitor's work area, the screen the taskbar leaves.
func workAreas() []shellpolicy.Rect {
	monitorEnumOnce.Do(func() { monitorEnumEntry = windows.NewCallback(monitorEnumProc) })
	enumerated = nil
	procEnumDisplayMonitors.Call(0, 0, monitorEnumEntry, 0)
	return enumerated
}

func monitorEnumProc(monitor, _, _, _ uintptr) uintptr {
	mi := monitorInfo{}
	mi.Size = uint32(unsafe.Sizeof(mi))
	if ok, _, _ := procGetMonitorInfoW.Call(monitor, uintptr(unsafe.Pointer(&mi))); ok != 0 {
		enumerated = append(enumerated, mi.Work.policy())
	}
	return 1
}

// applyIcons sets the window's small (title bar) and big (Alt+Tab, taskbar)
// icons at the sizes for its DPI, from the .ico in Options. With no icon, or
// one that does not decode, the window keeps the system default. A size that
// fails keeps the icon there was.
func (a *app) applyIcons() {
	if len(a.icons) == 0 {
		return
	}
	for which, size := range [2]int{iconSmall: ico.SmallSize(a.dpi), iconBig: ico.LargeSize(a.dpi)} {
		h, err := ico.Pick(a.icons, size).Handle(size)
		if err != nil {
			continue
		}
		procSendMessageW.Call(a.hwnd, wmSetIcon, uintptr(which), uintptr(h))
		ico.Destroy(a.winIcons[which])
		a.winIcons[which] = h
	}
}

func (a *app) destroyIcons() {
	for i, h := range a.winIcons {
		ico.Destroy(h)
		a.winIcons[i] = 0
	}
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
		if a.phase == phaseClosed {
			return
		}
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
	if a.phase == phaseClosed {
		return
	}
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
	// A control created again after its browser process failed goes into
	// the window already on the screen, which must not jump to the front.
	if a.phase == phaseStarting {
		a.phase = phaseShown
		procShowWindow.Call(a.hwnd, swShow)
		procSetForegroundWindow.Call(a.hwnd)
		if a.opts.Smoke == nil {
			detachOwnConsole()
		}
	}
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
	if err := a.webview.addHandler(slotWVAddProcessFailed, newHandler(&a.pin, a.processFailed)); err != nil {
		return err
	}
	if err := a.webview.addHandler(slotWVAddDocumentTitleChanged, newHandler(&a.pin, a.titleChanged)); err != nil {
		return err
	}
	if err := a.webview.addHandler(slotWVAddNavigationCompleted, newHandler(&a.pin, a.navigationCompleted)); err != nil {
		return err
	}
	var scripts []string
	if a.opts.Mini {
		scripts = append(scripts, DragScript)
	}
	if a.opts.Smoke != nil {
		scripts = append(scripts, SmokeScript)
	}
	if len(scripts) > 0 {
		if err := a.webview.addHandler(slotWVAddWebMessageReceived, newHandler(&a.pin, a.messageReceived)); err != nil {
			return err
		}
	}
	for _, js := range scripts {
		script, err := windows.UTF16PtrFromString(js)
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

// navigationStarting applies shellpolicy.Navigation to every top-level
// navigation, and tells the reopen policy about each one it lets start: the
// first after a reopen's Navigate is the fresh load, and a completion that
// arrives before it belongs to the page being replaced.
func (a *app) navigationStarting(_ uintptr, args *comObject) {
	uri, err := args.getString(slotNavArgsGetURI)
	if err != nil {
		_ = args.putBool(slotNavArgsPutCancel, true)
		return
	}
	if nav := shellpolicy.Navigation(a.origin, uri, false, args.getBool(slotNavArgsGetIsUserInitiated)); nav != shellpolicy.NavAllow {
		_ = args.putBool(slotNavArgsPutCancel, true)
		a.external(nav, uri)
		return
	}
	a.reopen.Started()
}

// newWindowRequested never lets the page open a second WebView2 window; the
// target is treated as a navigation would be, and its own origin stays here.
func (a *app) newWindowRequested(_ uintptr, args *comObject) {
	_ = args.putBool(slotNewWinArgsPutHandled, true)
	uri, err := args.getString(slotNewWinArgsGetURI)
	if err != nil {
		return
	}
	nav := shellpolicy.Navigation(a.origin, uri, true, args.getBool(slotNewWinArgsGetIsUserInitiated))
	if nav == shellpolicy.NavAllow {
		target, err := windows.UTF16PtrFromString(uri)
		if err == nil {
			_ = a.webview.call(slotWVNavigate, uintptr(unsafe.Pointer(target)))
		}
		return
	}
	a.external(nav, uri)
}

func (a *app) external(nav shellpolicy.Nav, uri string) {
	if nav == shellpolicy.NavExternal && a.opts.OpenExternal != nil {
		_ = a.opts.OpenExternal(uri)
	}
}

// titleChanged hands every document title to the reopen policy, which says
// when the page has asked for a fresh URL.
func (a *app) titleChanged(uintptr, *comObject) {
	if a.webview == nil {
		return
	}
	title, err := a.webview.getString(slotWVGetDocumentTitle)
	if err != nil {
		return
	}
	if d, ok := a.reopen.Title(title, time.Now()); ok {
		a.scheduleReopen(d)
	}
}

// scheduleReopen fetches a fresh URL once d has passed: at once, or from the
// loop's timer.
func (a *app) scheduleReopen(d time.Duration) {
	if d <= 0 {
		a.fetchURL()
		return
	}
	procSetTimer.Call(a.hwnd, reopenTimer, uintptr(d.Milliseconds()), 0)
}

// fetchURL asks Options.URL for a fresh address off the window's thread --
// it talks to the daemon, which may be slow or gone -- and posts the answer
// back to the loop.
func (a *app) fetchURL() {
	hwnd := a.hwnd
	go func() {
		u, err := a.opts.URL()
		a.reopened <- reopenResult{url: u, err: err}
		procPostMessageW.Call(hwnd, wmReopened, 0, 0)
	}()
}

// navigationCompleted tells the reopen policy how a top-level load ended: a
// fresh URL that loaded ends a reopen, and one that did not (the daemon went
// away again) is fetched again, since the error page in its place will never
// ask to be reopened. A load replaced by another one is not an outcome.
func (a *app) navigationCompleted(_ uintptr, args *comObject) {
	if a.webview == nil {
		return
	}
	ok := args.getBool(slotNavDoneArgsGetIsSuccess)
	if !ok {
		if status, err := args.getInt32(slotNavDoneArgsGetWebErrorStatus); err == nil && status == webErrorOperationCanceled {
			return
		}
	}
	title, _ := a.webview.getString(slotWVGetDocumentTitle)
	if d, again := a.reopen.Completed(ok, title, time.Now()); again {
		if !ok {
			reopenFailed(d, errors.New("the fresh page did not load"))
		}
		a.scheduleReopen(d)
	}
}

// reopenWith loads a fetched URL, or schedules the next attempt when there is
// none: a window whose daemon is gone keeps waiting for it to return, at the
// policy's pace, with the page's own message on the screen meanwhile.
func (a *app) reopenWith(r reopenResult) {
	if a.phase == phaseClosed {
		return
	}
	err := r.err
	var origin *url.URL
	if err == nil {
		origin, err = shellpolicy.CheckAppURL(r.url)
	}
	if err == nil {
		err = a.navigateFresh(origin)
	}
	if err != nil {
		d := a.reopen.Failed()
		reopenFailed(d, err)
		a.scheduleReopen(d)
	}
}

// navigateFresh hands the control a fetched URL. The policy reads a.origin
// for every navigation, so the new origin is in place before the load asks
// about it. A control that is being created again after a process failure
// loads a.origin once it is ready, and its load completes the reopen.
func (a *app) navigateFresh(origin *url.URL) error {
	a.origin = origin
	a.reopen.Navigated()
	if a.webview == nil {
		return nil
	}
	target, err := windows.UTF16PtrFromString(origin.String())
	if err != nil {
		return err
	}
	return a.webview.call(slotWVNavigate, uintptr(unsafe.Pointer(target)))
}

// reopenFailed says on stderr why a reopen will be tried again. No error
// here carries the URL: it holds the session token.
func reopenFailed(d time.Duration, err error) {
	fmt.Fprintf(os.Stderr, "ccdad: reopening the page failed, trying again in %v: %v\n", d, err)
}

// messageReceived handles what DragScript and SmokeScript post. The move
// loop, and a smoke run's close, are started by a posted message rather than
// a sent one, so they run from the message loop and not inside WebView2's own
// callback.
func (a *app) messageReceived(_ uintptr, args *comObject) {
	m, err := args.getString(slotMsgArgsTryGetWebMessageAsString)
	if err != nil {
		return
	}
	if m == MessageDrag && a.opts.Mini {
		procReleaseCapture.Call()
		procPostMessageW.Call(a.hwnd, wmNCLButtonDown, htCaption, 0)
		return
	}
	if a.opts.Smoke == nil || a.smokeLoaded {
		return
	}
	if title, ok := SmokeLoaded(a.origin, m); ok {
		a.smokeLoaded, a.smokeTitle = true, title
		procPostMessageW.Call(a.hwnd, wmClose, 0, 0)
	}
}

// processFailed applies the FailurePolicy to WebView2's ProcessFailed. The
// recovery itself is posted to the message loop: a restart releases the very
// control whose callback this is.
func (a *app) processFailed(_ uintptr, args *comObject) {
	kind, err := args.getInt32(slotProcFailedArgsGetKind)
	if err != nil {
		return
	}
	f := FailureKind(kind)
	if r := a.failures.Decide(f, time.Now()); r != RecoverNone {
		procPostMessageW.Call(a.hwnd, wmRecover, uintptr(r), uintptr(f))
	}
}

// recover carries out a Recovery. A reload or restart that cannot even be
// started is given up on at once: there is nothing else to try.
func (a *app) recover(r Recovery, f ProcessFailure) {
	switch r {
	case RecoverReload:
		if a.webview == nil {
			a.fail(fmt.Errorf("the ccdad window stopped: its WebView2 %s process failed and the page is gone", f))
		} else if err := a.webview.call(slotWVReload); err != nil {
			a.fail(fmt.Errorf("the ccdad window stopped: its WebView2 %s process failed and reloading the page failed: %w", f, err))
		}
	case RecoverRestart:
		a.closeWebView()
		if err := a.startWebView(); err != nil {
			a.fail(err)
		}
	case RecoverGiveUp:
		a.fail(GaveUpError(f))
	}
}

// closeWebView closes the control and lets go of everything WebView2 lent.
func (a *app) closeWebView() {
	if a.controller != nil {
		_ = a.controller.call(slotCtlClose)
	}
	a.webview.release()
	a.controller.release()
	a.environment.release()
	a.controller, a.webview, a.environment = nil, nil, nil
}

func (a *app) resize() {
	if a.controller == nil {
		return
	}
	procGetClientRect.Call(a.hwnd, uintptr(unsafe.Pointer(&a.bounds)))
	_ = a.controller.call(slotCtlPutBounds, rectArg(&a.bounds)...)
}

// savePosition remembers where the window was left. A maximized window is
// not remembered: its rectangle hangs its invisible borders off the screen,
// which Restorable would refuse next time, and the place worth keeping is
// the one it is restored to.
func (a *app) savePosition() {
	if zoomed, _, _ := procIsZoomed.Call(a.hwnd); zoomed != 0 {
		return
	}
	var r rect
	if ok, _, _ := procGetWindowRect.Call(a.hwnd, uintptr(unsafe.Pointer(&r))); ok == 0 {
		return
	}
	if err := shellpolicy.SavePosition(a.opts.StateDir, a.opts.Mini, shellpolicy.Position{X: int(r.Left), Y: int(r.Top)}); err != nil {
		fmt.Fprintf(os.Stderr, "ccdad: remembering the window position failed: %v\n", err)
	}
}

// dpiChanged moves the window to the rectangle WM_DPICHANGED suggests for the
// new scale, as Microsoft documents a per-monitor aware window must. Windows
// computes it so the window keeps its size in 96-DPI units and stays under
// the cursor while it is dragged across a monitor boundary; recomputing it
// here would fight the drag.
//
// lParam points at that RECT for this message only, and the window procedure
// receives it as an integer for all of them. It is copied out by the system
// rather than through a uintptr-to-pointer conversion, which the Go rules
// for unsafe.Pointer do not allow outside a call's argument list.
func (a *app) dpiChanged(newDPI uint32, lParam uintptr) {
	var s rect
	procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&s)), lParam, unsafe.Sizeof(s))
	if newDPI != 0 {
		a.dpi = newDPI
	}
	r := s.policy()
	w, h := r.Size()
	if w <= 0 || h <= 0 {
		return
	}
	procSetWindowPos.Call(a.hwnd, 0, uintptr(r.Left), uintptr(r.Top), uintptr(w), uintptr(h), swpNoZOrder|swpNoActivate)
	a.applyIcons()
}

// fail records the first error and closes the window, which ends the message
// loop and returns the error from Run. Once the window is closed there is
// nothing left to fail: the user closing it is not an error.
func (a *app) fail(err error) {
	if a.phase == phaseClosed {
		return
	}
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
			a.dpiChanged(dpi.FromWParam(wParam), lParam)
			return 0
		case wmRecover:
			a.recover(Recovery(wParam), ProcessFailure(lParam))
			return 0
		case wmTimer:
			if wParam == reopenTimer {
				procKillTimer.Call(hwnd, reopenTimer)
				a.fetchURL()
				return 0
			}
			if wParam == smokeTimer && !a.smokeLoaded {
				a.fail(fmt.Errorf("the page did not fire its load event within %s", shellpolicy.SmokeTimeout))
				return 0
			}
		case wmReopened:
			a.reopenWith(<-a.reopened)
			return 0
		case wmDestroy:
			a.phase = phaseClosed
			procKillTimer.Call(hwnd, reopenTimer)
			a.closeWebView()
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
