//go:build linux && cgo

package main

/*
#cgo pkg-config: gtk+-3.0 webkit2gtk-4.1
#include <stdlib.h>
#include <string.h>
#include <stdio.h>
#include <gtk/gtk.h>
#include <webkit2/webkit2.h>
#ifdef GDK_WINDOWING_WAYLAND
#include <gdk/gdkwayland.h>
#endif

extern void goLoadDone(int ok, char *title, char *err);
extern void goMoved(int x, int y);
extern int goDecide(char *uri, int new_window, int user_initiated);
extern int goSmokeLoaded(char *uri, char *title);
extern void goMonitor(int x, int y, int w, int h);
extern void goTitle(char *title);
extern void goReopenStart(void);
extern void goReopenDone(void);
extern void goLoadStarted(void);
extern int goLoadCompleted(int ok, char *title);

static GtkWidget *ccdad_win;
static WebKitWebView *ccdad_view;
static gboolean ccdad_done;

static void ccdad_finish(int ok, const char *title, const char *err) {
	if (ccdad_done) return;
	ccdad_done = TRUE;
	goLoadDone(ok, (char *)title, (char *)err);
	gtk_main_quit();
}

// A --smoke run ends on the page's own load event, reported from inside the
// page with its address and the title the DOM holds at that moment. WebKit's
// load-finished signal is not used for this: measured, it can arrive before
// the view's title property has caught up. The address matters as much as
// the title: the view's initial about:blank document fires a load event of
// its own, and measured, that one can arrive first.
static const char *ccdad_smoke_js =
	"window.addEventListener('load', function () {"
	"  window.webkit.messageHandlers.ccdadSmoke.postMessage([location.href, document.title]);"
	"});";

static void on_smoke_message(WebKitUserContentManager *m, WebKitJavascriptResult *r, gpointer unused) {
	JSCValue *v = webkit_javascript_result_get_js_value(r);
	if (!jsc_value_is_array(v)) return;
	JSCValue *hv = jsc_value_object_get_property_at_index(v, 0);
	JSCValue *tv = jsc_value_object_get_property_at_index(v, 1);
	char *href = jsc_value_to_string(hv);
	char *title = jsc_value_to_string(tv);
	if (goSmokeLoaded(href, title)) ccdad_finish(1, title, NULL);
	g_free(href);
	g_free(title);
	g_object_unref(hv);
	g_object_unref(tv);
}

// Whether the load under way failed: load-failed is followed by load-changed
// FINISHED for the same load, which must not then read as a success.
static gboolean ccdad_load_failed;

static gboolean on_load_failed(WebKitWebView *v, WebKitLoadEvent ev, gchar *uri, GError *err, gpointer smoke) {
	ccdad_load_failed = TRUE;
	// A load the page itself replaced (location.replace before its load
	// event) fails as cancelled; the replacement is the load that counts.
	if (err && (g_error_matches(err, WEBKIT_NETWORK_ERROR, WEBKIT_NETWORK_ERROR_CANCELLED) ||
		g_error_matches(err, WEBKIT_POLICY_ERROR, WEBKIT_POLICY_ERROR_FRAME_LOAD_INTERRUPTED_BY_POLICY_CHANGE))) {
		return FALSE;
	}
	// A load that fails while a reopen is under way does not end a --smoke
	// run: a fresh URL that failed is fetched again, and a load that ends
	// before the fresh one starts is the page being replaced. The run waits
	// for the reopen's own outcome rather than failing on the first try.
	if (!goLoadCompleted(0, "") && GPOINTER_TO_INT(smoke)) {
		ccdad_finish(0, NULL, err ? err->message : "load failed");
	}
	return FALSE;
}

// Every top-level load's start and end go to Go for the reopen policy, which
// counts a reopen as done only once the fresh page has loaded. The start is
// what tells the fresh load from the page it replaces: measured, that page's
// FINISHED can arrive after webkit_web_view_load_uri, before the fresh
// load's STARTED.
static void on_load_changed(WebKitWebView *v, WebKitLoadEvent ev, gpointer unused) {
	if (ev == WEBKIT_LOAD_STARTED) {
		ccdad_load_failed = FALSE;
		goLoadStarted();
	} else if (ev == WEBKIT_LOAD_FINISHED) {
		if (!ccdad_load_failed) {
			const gchar *t = webkit_web_view_get_title(v);
			goLoadCompleted(1, (char *)(t ? t : ""));
		}
		ccdad_load_failed = FALSE;
	}
}

static gboolean on_smoke_timeout(gpointer unused) {
	ccdad_finish(0, NULL, "timed out waiting for the page's load event");
	return G_SOURCE_REMOVE;
}

// The page asks to be reopened through its title (see internal/webui). Every
// title goes to Go, which says when to fetch a fresh URL: ccdad_schedule_reopen
// arms a timer, its expiry starts the fetch on a goroutine, and the goroutine
// hands the answer back to this thread through ccdad_reopen_ready.
static void on_title(GObject *o, GParamSpec *p, gpointer unused) {
	const gchar *t = webkit_web_view_get_title(ccdad_view);
	goTitle((char *)(t ? t : ""));
}

static gboolean on_reopen_timer(gpointer unused) {
	goReopenStart();
	return G_SOURCE_REMOVE;
}

static void ccdad_schedule_reopen(int ms) {
	g_timeout_add(ms, on_reopen_timer, NULL);
}

static gboolean on_reopen_ready(gpointer unused) {
	goReopenDone();
	return G_SOURCE_REMOVE;
}

// Called from the fetching goroutine's thread; g_idle_add is the one GLib call
// here that is safe from another thread, and it runs on_reopen_ready on this one.
static void ccdad_reopen_ready(void) {
	g_idle_add(on_reopen_ready, NULL);
}

static void ccdad_load(const char *url) {
	webkit_web_view_load_uri(ccdad_view, url);
}

// 0 allow, 1 open in the desktop's browser, 2 drop. Go decides.
static gboolean on_decide_policy(WebKitWebView *v, WebKitPolicyDecision *d, WebKitPolicyDecisionType t, gpointer unused) {
	if (t != WEBKIT_POLICY_DECISION_TYPE_NAVIGATION_ACTION && t != WEBKIT_POLICY_DECISION_TYPE_NEW_WINDOW_ACTION) {
		return FALSE;
	}
	int new_window = t == WEBKIT_POLICY_DECISION_TYPE_NEW_WINDOW_ACTION;
	WebKitNavigationAction *a = webkit_navigation_policy_decision_get_navigation_action(WEBKIT_NAVIGATION_POLICY_DECISION(d));
	const gchar *uri = webkit_uri_request_get_uri(webkit_navigation_action_get_request(a));
	// Only a user gesture counts, as on Windows: a link a script clicks is
	// LINK_CLICKED too, and must not open the browser by itself.
	int user = webkit_navigation_action_is_user_gesture(a);
	int verdict = goDecide((char *)uri, new_window, user);
	if (verdict == 0 && !new_window) {
		webkit_policy_decision_use(d);
		return TRUE;
	}
	// Copied: ignoring the decision may release the request that owns uri.
	gchar *target = g_strdup(uri);
	webkit_policy_decision_ignore(d);
	if (verdict == 0) {
		webkit_web_view_load_uri(v, target);
	} else if (verdict == 1) {
		GError *err = NULL;
		if (!gtk_show_uri_on_window(GTK_WINDOW(ccdad_win), target, GDK_CURRENT_TIME, &err)) {
			// Another origin than the app's, so no session token is in it.
			fprintf(stderr, "ccdad-desktop: could not open %s in the browser: %s\n", target, err ? err->message : "unknown error");
			g_clear_error(&err);
		}
	}
	g_free(target);
	return TRUE;
}

// The position is saved once the window has stopped moving, not at exit: a
// session that ends by closing the X connection, or a SIGTERM, ends this
// process without running anything after gtk_main.
static guint ccdad_save_source;

static gboolean on_settled(gpointer w) {
	int x, y;
	ccdad_save_source = 0;
	gtk_window_get_position(GTK_WINDOW(w), &x, &y);
	goMoved(x, y);
	return G_SOURCE_REMOVE;
}

static gboolean on_configure(GtkWidget *w, GdkEventConfigure *ev, gpointer unused) {
	if (ccdad_save_source) g_source_remove(ccdad_save_source);
	ccdad_save_source = g_timeout_add(400, on_settled, w);
	return FALSE;
}

// The mini window has no title bar and no taskbar entry, so its page drives
// it through window.webkit.messageHandlers.ccdad.postMessage(...):
//   "drag"   from a mousedown: the window follows the pointer until release
//   "close"  closes the window
static void on_script_message(WebKitUserContentManager *m, WebKitJavascriptResult *r, gpointer unused) {
	JSCValue *v = webkit_javascript_result_get_js_value(r);
	if (!jsc_value_is_string(v)) return;
	char *s = jsc_value_to_string(v);
	if (s && strcmp(s, "close") == 0) {
		gtk_widget_destroy(ccdad_win);
	} else if (s && strcmp(s, "drag") == 0) {
		GdkWindow *gw = gtk_widget_get_window(ccdad_win);
		GdkSeat *seat = gdk_display_get_default_seat(gdk_display_get_default());
		GdkDevice *ptr = seat ? gdk_seat_get_pointer(seat) : NULL;
		GdkModifierType mask = 0;
		if (ptr && gw) gdk_device_get_state(ptr, gw, NULL, &mask);
		// The message crosses from the web process asynchronously. If the
		// button is already up, a move started now would follow the pointer
		// until the next click.
		if (mask & GDK_BUTTON1_MASK) {
			int x, y;
			gdk_device_get_position(ptr, NULL, &x, &y);
			gtk_window_begin_move_drag(GTK_WINDOW(ccdad_win), 1, x, y, GDK_CURRENT_TIME);
		}
	}
	g_free(s);
}

static void ccdad_monitors(void) {
	GdkDisplay *d = gdk_display_get_default();
	int n = d ? gdk_display_get_n_monitors(d) : 0;
	for (int i = 0; i < n; i++) {
		GdkRectangle r;
		gdk_monitor_get_workarea(gdk_display_get_monitor(d, i), &r);
		goMonitor(r.x, r.y, r.width, r.height);
	}
}

// The program name is the X11 WM_CLASS and the Wayland app_id, which is what
// a desktop matches against ccdad.desktop.
static int ccdad_init(const char *backend) {
	g_set_prgname("ccdad");
	if (backend) gdk_set_allowed_backends(backend);
	return gtk_init_check(NULL, NULL) ? 1 : 0;
}

// Wayland never tells a client where its window is; reading the position
// there yields 0,0, which would overwrite one saved under X11.
static int ccdad_can_place(void) {
#ifdef GDK_WINDOWING_WAYLAND
	if (GDK_IS_WAYLAND_DISPLAY(gdk_display_get_default())) return 0;
#endif
	return 1;
}

static void ccdad_show(const char *url, int mini, int smoke, int smoke_secs, int w, int h, int restore, int x, int y) {
	ccdad_win = gtk_window_new(GTK_WINDOW_TOPLEVEL);
	gtk_window_set_title(GTK_WINDOW(ccdad_win), "ccdad");
	gtk_window_set_default_icon_name("ccdad");
	gtk_window_set_icon_name(GTK_WINDOW(ccdad_win), "ccdad");
	gtk_window_set_default_size(GTK_WINDOW(ccdad_win), w, h);
	if (mini) {
		gtk_window_set_decorated(GTK_WINDOW(ccdad_win), FALSE);
		gtk_window_set_keep_above(GTK_WINDOW(ccdad_win), TRUE);
		gtk_window_set_skip_taskbar_hint(GTK_WINDOW(ccdad_win), TRUE);
	}
	if (ccdad_can_place()) {
		if (restore) gtk_window_move(GTK_WINDOW(ccdad_win), x, y);
		g_signal_connect(ccdad_win, "configure-event", G_CALLBACK(on_configure), NULL);
	}
	g_signal_connect(ccdad_win, "destroy", G_CALLBACK(gtk_main_quit), NULL);

	WebKitUserContentManager *ucm = webkit_user_content_manager_new();
	g_signal_connect(ucm, "script-message-received::ccdad", G_CALLBACK(on_script_message), NULL);
	webkit_user_content_manager_register_script_message_handler(ucm, "ccdad");
	if (smoke) {
		g_signal_connect(ucm, "script-message-received::ccdadSmoke", G_CALLBACK(on_smoke_message), NULL);
		webkit_user_content_manager_register_script_message_handler(ucm, "ccdadSmoke");
		WebKitUserScript *js = webkit_user_script_new(ccdad_smoke_js,
			WEBKIT_USER_CONTENT_INJECT_TOP_FRAME, WEBKIT_USER_SCRIPT_INJECT_AT_DOCUMENT_START, NULL, NULL);
		webkit_user_content_manager_add_script(ucm, js);
		webkit_user_script_unref(js);
	}
	// Ephemeral: nothing the page stores, and no response it fetches, is
	// written to disk. Each launch authenticates afresh from app-url anyway.
	WebKitWebContext *ctx = webkit_web_context_new_ephemeral();
	ccdad_view = WEBKIT_WEB_VIEW(g_object_new(WEBKIT_TYPE_WEB_VIEW,
		"web-context", ctx, "user-content-manager", ucm, NULL));
	g_object_unref(ctx);
	g_object_unref(ucm);

	g_signal_connect(ccdad_view, "decide-policy", G_CALLBACK(on_decide_policy), NULL);
	g_signal_connect(ccdad_view, "notify::title", G_CALLBACK(on_title), NULL);
	g_signal_connect(ccdad_view, "load-failed", G_CALLBACK(on_load_failed), GINT_TO_POINTER(smoke));
	g_signal_connect(ccdad_view, "load-changed", G_CALLBACK(on_load_changed), NULL);
	if (smoke) g_timeout_add_seconds(smoke_secs, on_smoke_timeout, NULL);

	gtk_container_add(GTK_CONTAINER(ccdad_win), GTK_WIDGET(ccdad_view));
	webkit_web_view_load_uri(ccdad_view, url);
	gtk_widget_show_all(ccdad_win);
	gtk_widget_grab_focus(GTK_WIDGET(ccdad_view));
	gtk_main();
}
*/
import "C"

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"runtime"
	"time"
	"unsafe"

	"github.com/team-mintc/ccdaddy/internal/desktop/shellpolicy"
	"github.com/team-mintc/ccdaddy/internal/webui"
)

// GTK must be driven from the thread that initialised it, and that is the
// process's main thread; pinning main's goroutine to it here is what makes
// gtk_main below run there.
func init() { runtime.LockOSThread() }

// The callbacks below run on the GTK thread, inside gtk_main, while runWindow
// is blocked on that same thread — so this state needs no lock.
var (
	current  windowSpec
	result   windowResult
	monitors []shellpolicy.Rect
	moved    func(shellpolicy.Position)
	reopen   shellpolicy.Reopen
	// reopened carries a fetch's answer from its goroutine to the GTK
	// thread. The policy starts one fetch at a time.
	reopened = make(chan fetched, 1)
)

type fetched struct {
	url *url.URL
	err error
}

//export goLoadDone
func goLoadDone(ok C.int, title, err *C.char) {
	result.Loaded = ok != 0
	if title != nil {
		result.Title = C.GoString(title)
	}
	if err != nil {
		result.LoadErr = C.GoString(err)
	}
}

//export goMoved
func goMoved(x, y C.int) {
	if moved != nil {
		moved(shellpolicy.Position{X: int(x), Y: int(y)})
	}
}

// goDecide answers on_decide_policy with a shellpolicy.Nav, whose values the
// C side spells as numbers; TestNavVerdictsAreTheOnesTheWindowSpells pins them.
//
//export goDecide
func goDecide(uri *C.char, newWindow, userInitiated C.int) C.int {
	return C.int(shellpolicy.Navigation(current.URL, C.GoString(uri), newWindow != 0, userInitiated != 0))
}

// goSmokeLoaded is whether a --smoke run is over: the app's own page fired its
// load event, and it is not a page asking to be reopened, whose replacement
// is the load that counts.
//
//export goSmokeLoaded
func goSmokeLoaded(uri, title *C.char) C.int {
	return b2i(shellpolicy.IsAppPage(current.URL, C.GoString(uri)) && C.GoString(title) != webui.ReopenTitle)
}

//export goMonitor
func goMonitor(x, y, w, h C.int) {
	monitors = append(monitors, shellpolicy.Rect{Left: int(x), Top: int(y), Right: int(x + w), Bottom: int(y + h)})
}

//export goTitle
func goTitle(title *C.char) {
	if d, ok := reopen.Title(C.GoString(title), time.Now()); ok {
		scheduleReopen(d)
	}
}

func scheduleReopen(d time.Duration) {
	C.ccdad_schedule_reopen(C.int(d.Milliseconds()))
}

//export goReopenStart
func goReopenStart() {
	fetch := current.Fetch
	go func() {
		var f fetched
		if fetch == nil {
			f.err = errors.New("this window cannot ask for a fresh URL")
		} else {
			f.url, f.err = fetch()
		}
		reopened <- f
		C.ccdad_reopen_ready()
	}()
}

//export goReopenDone
func goReopenDone() {
	f := <-reopened
	if f.err != nil {
		reopenRetry(reopen.Failed(), f.err)
		return
	}
	// The policy reads current.URL for every navigation, so the new origin
	// is in place before the load asks about it.
	current.URL = f.url
	reopen.Navigated()
	curl := C.CString(f.url.String())
	defer C.free(unsafe.Pointer(curl))
	C.ccdad_load(curl)
}

//export goLoadStarted
func goLoadStarted() {
	reopen.Started()
}

// goLoadCompleted hears how a top-level load ended: a fresh URL that loaded
// ends a reopen, and one that failed (the daemon went away again) is fetched
// again, since the error page in its place will never ask to be reopened. It
// answers whether a reopen is under way once the load has been heard.
//
//export goLoadCompleted
func goLoadCompleted(ok C.int, title *C.char) C.int {
	if d, again := reopen.Completed(ok != 0, C.GoString(title), time.Now()); again {
		if ok == 0 {
			reopenRetry(d, errors.New("the fresh page did not load"))
		} else {
			scheduleReopen(d)
		}
	}
	return b2i(reopen.Pending())
}

// reopenRetry says why a reopen will be tried again and schedules it. No
// error here carries the URL: it holds the session token.
func reopenRetry(d time.Duration, err error) {
	fmt.Fprintf(os.Stderr, "ccdad-desktop: reopening the page failed, trying again in %v: %v\n", d, err)
	scheduleReopen(d)
}

func runWindow(spec windowSpec, restore func([]shellpolicy.Rect) *shellpolicy.Position, onMoved func(shellpolicy.Position)) (windowResult, error) {
	var backend *C.char
	if spec.Backend != "" {
		backend = C.CString(spec.Backend)
		defer C.free(unsafe.Pointer(backend))
	}
	if C.ccdad_init(backend) == 0 {
		return windowResult{}, errors.New("cannot open a display: is this a desktop session?")
	}
	current, result, monitors, moved, reopen = spec, windowResult{}, nil, onMoved, shellpolicy.Reopen{}
	C.ccdad_monitors()
	var r, x, y C.int
	if p := restore(monitors); p != nil {
		r, x, y = 1, C.int(p.X), C.int(p.Y)
	}
	curl := C.CString(spec.URL.String())
	defer C.free(unsafe.Pointer(curl))
	C.ccdad_show(curl, b2i(spec.Mini), b2i(spec.Smoke), C.int(shellpolicy.SmokeTimeout/time.Second), C.int(spec.Width), C.int(spec.Height), r, x, y)
	return result, nil
}

func b2i(b bool) C.int {
	if b {
		return 1
	}
	return 0
}
