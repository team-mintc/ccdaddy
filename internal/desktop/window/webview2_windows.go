//go:build windows

package window

import (
	"fmt"
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// This file is the part of the WebView2 COM API the window uses, and nothing
// more. It is written here rather than taken from a binding package because
// the bindings available without cgo initialise COM and lock the main thread
// in a package init, which would run in every ccdad process -- the headless
// daemon included -- the moment the package was linked. Only the loader
// (webviewloader, which has no init) comes from outside.
//
// Slot numbers are positions in the interface's vtable as WebView2.idl
// declares it, counting IUnknown's three methods first.
const (
	slotAddRef  = 1
	slotRelease = 2

	// ICoreWebView2Environment
	slotEnvCreateController = 3

	// ICoreWebView2Controller
	slotCtlPutIsVisible                      = 4
	slotCtlPutBounds                         = 6
	slotCtlMoveFocus                         = 12
	slotCtlNotifyParentWindowPositionChanged = 23
	slotCtlClose                             = 24
	slotCtlGetCoreWebView2                   = 25

	// ICoreWebView2
	slotWVGetSettings                         = 3
	slotWVNavigate                            = 5
	slotWVAddNavigationStarting               = 7
	slotWVAddNavigationCompleted              = 15
	slotWVAddProcessFailed                    = 25
	slotWVAddScriptToExecuteOnDocumentCreated = 27
	slotWVReload                              = 31
	slotWVAddWebMessageReceived               = 34
	slotWVAddNewWindowRequested               = 44
	slotWVAddDocumentTitleChanged             = 46
	slotWVGetDocumentTitle                    = 48

	// ICoreWebView2Settings
	slotSetPutIsStatusBarEnabled            = 10
	slotSetPutAreDevToolsEnabled            = 12
	slotSetPutAreDefaultContextMenusEnabled = 14
	slotSetPutIsZoomControlEnabled          = 18

	// ICoreWebView2NavigationStartingEventArgs
	slotNavArgsGetURI             = 3
	slotNavArgsGetIsUserInitiated = 4
	slotNavArgsPutCancel          = 8

	// ICoreWebView2NewWindowRequestedEventArgs
	slotNewWinArgsGetURI             = 3
	slotNewWinArgsPutHandled         = 6
	slotNewWinArgsGetIsUserInitiated = 8

	// ICoreWebView2NavigationCompletedEventArgs
	slotNavDoneArgsGetIsSuccess      = 3
	slotNavDoneArgsGetWebErrorStatus = 4

	// COREWEBVIEW2_WEB_ERROR_STATUS_OPERATION_CANCELED: the navigation was
	// replaced by another one before it finished.
	webErrorOperationCanceled = 14

	// ICoreWebView2ProcessFailedEventArgs
	slotProcFailedArgsGetKind = 3

	// ICoreWebView2WebMessageReceivedEventArgs
	slotMsgArgsTryGetWebMessageAsString = 5
)

// comObject is any COM interface pointer: its first word is its vtable. The
// array bound is only a ceiling for indexing; no slot above is near it.
type comObject struct {
	vtbl *[64]uintptr
}

// call invokes a vtable slot with the object as its first argument and turns
// a failing HRESULT into an error.
//
// uintptrescapes is what makes the out-parameters safe: callers pass the
// address of a local (`uintptr(unsafe.Pointer(&p))`), and the directive moves
// such a local to the heap and keeps it alive for the call. Without it the
// local could stay on the goroutine stack, which may move while the callee
// still holds its old address.
//
//go:uintptrescapes
func (o *comObject) call(slot int, args ...uintptr) error {
	all := make([]uintptr, 0, len(args)+1)
	all = append(all, uintptr(unsafe.Pointer(o)))
	all = append(all, args...)
	hr, _, _ := syscall.SyscallN(o.vtbl[slot], all...)
	return hresult(hr)
}

// addRef takes a reference of our own to an object a callback only lent us.
func (o *comObject) addRef() { _ = o.call(slotAddRef) }

func (o *comObject) release() {
	if o != nil {
		_ = o.call(slotRelease)
	}
}

// hresult is nil for a success code and an error for a failure. Only the low
// 32 bits mean anything: an HRESULT is a LONG in a pointer-sized register.
func hresult(hr uintptr) error {
	if int32(uint32(hr)) < 0 {
		return fmt.Errorf("HRESULT 0x%08X", uint32(hr))
	}
	return nil
}

// getString calls a slot whose one argument is an LPWSTR* the callee
// allocates, and frees it.
func (o *comObject) getString(slot int) (string, error) {
	var p *uint16
	if err := o.call(slot, uintptr(unsafe.Pointer(&p))); err != nil {
		return "", err
	}
	defer windows.CoTaskMemFree(unsafe.Pointer(p))
	return windows.UTF16PtrToString(p), nil
}

// getInt32 calls a slot whose one argument is a pointer to a 32-bit value:
// a BOOL, or one of WebView2's enums.
func (o *comObject) getInt32(slot int) (int32, error) {
	var v int32
	err := o.call(slot, uintptr(unsafe.Pointer(&v)))
	return v, err
}

// getBool calls a slot whose one argument is a BOOL*. A call that fails
// reads as false.
func (o *comObject) getBool(slot int) bool {
	v, err := o.getInt32(slot)
	return err == nil && v != 0
}

// putBool calls a slot whose one argument is a BOOL.
func (o *comObject) putBool(slot int, v bool) error {
	b := uintptr(0)
	if v {
		b = 1
	}
	return o.call(slot, b)
}

// handler is a COM object this process implements: one of WebView2's
// completion or event handler interfaces, all of which are IUnknown plus a
// single Invoke(a, b). For a completion handler a is an HRESULT and b the
// created object; for an event handler a is the sender and b the event's
// arguments.
type handler struct {
	vtbl   *[4]uintptr
	invoke func(a uintptr, b *comObject)
}

var (
	handlerVtblOnce sync.Once
	handlerVtbl     [4]uintptr
)

// newHandler builds a handler and pins it: WebView2 keeps its address, and
// the pin is what makes that legal under the Go memory model. The pins are
// released with the pinner when the window has gone.
func newHandler(pin *runtime.Pinner, invoke func(a uintptr, b *comObject)) *handler {
	handlerVtblOnce.Do(func() {
		handlerVtbl = [4]uintptr{
			windows.NewCallback(handlerQueryInterface),
			windows.NewCallback(handlerAddRef),
			windows.NewCallback(handlerRelease),
			windows.NewCallback(handlerInvoke),
		}
	})
	h := &handler{vtbl: &handlerVtbl, invoke: invoke}
	pin.Pin(h)
	return h
}

// The handlers live exactly as long as the window, whose lifetime the Go side
// owns, so reference counting is not needed: AddRef and Release answer a
// constant, and QueryInterface hands back the one interface there is.
// WebView2 invokes every handler on the thread that registered it, so nothing
// asks for a marshalling interface; the established bindings answer S_OK to
// every query on the same grounds.
func handlerQueryInterface(this *handler, _ uintptr, out **handler) uintptr {
	*out = this
	return 0
}

func handlerAddRef(*handler) uintptr  { return 1 }
func handlerRelease(*handler) uintptr { return 1 }

func handlerInvoke(this *handler, a uintptr, b *comObject) uintptr {
	this.invoke(a, b)
	return 0
}

// eventToken receives the registration token an add_ method writes. The
// window never removes a handler, so the token is not kept.
type eventToken struct{ value int64 }

// addHandler registers h with one of ICoreWebView2's add_ methods.
func (o *comObject) addHandler(slot int, h *handler) error {
	var tok eventToken
	return o.call(slot, uintptr(unsafe.Pointer(h)), uintptr(unsafe.Pointer(&tok)))
}

func (h *handler) ptr() uintptr { return uintptr(unsafe.Pointer(h)) }
