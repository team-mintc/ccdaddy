package shellpolicy

import (
	"strings"
	"testing"
)

func TestCheckAppURL(t *testing.T) {
	for _, c := range []struct {
		raw string
		ok  bool
	}{
		{"http://127.0.0.1:41234/app/#t=abc", true},
		{"  http://127.0.0.1:41234/app/?mode=mini#t=abc\n", true},
		{"http://127.0.0.1:41234/app/#t=abc\n", true},
		{"http://[::1]:41234/app/", true},
		{"http://[::1]:9/app/?mode=mini", true},
		{"https://127.0.0.1:41234/app/", false},
		{"http://localhost:41234/app/", false},
		{"http://example.com:41234/app/", false},
		{"https://example.com/app/", false},
		{"http://10.0.0.5:41234/app/", false},
		{"http://127.0.0.1/app/", false},
		{"http://127.0.0.1:1/app/\nhttp://127.0.0.1:2/app/", false},
		{"http://127.0.0.1:1/app/ trailing", false},
		{"file:///C:/app.html", false},
		{"file:///etc/passwd", false},
		{"/app/#t=abc", false},
		{"daemon not running", false},
		{"", false},
		{"::", false},
	} {
		_, err := CheckAppURL(c.raw)
		if (err == nil) != c.ok {
			t.Errorf("CheckAppURL(%q) error = %v, want ok=%v", c.raw, err, c.ok)
		}
	}
}

func TestCheckAppURLNeverQuotesWhatItRejected(t *testing.T) {
	for _, secret := range []string{
		"https://example.com/app/#t=s3cret-token",
		"http://127.0.0.1/app/#t=s3cret-token",
		"http://127.0.0.1:1/app/#t=s3cret-token\nmore",
	} {
		_, err := CheckAppURL(secret)
		if err == nil || strings.Contains(err.Error(), "s3cret") {
			t.Errorf("CheckAppURL(%q) error %v must exist and must not quote the input", secret, err)
		}
	}
}

func TestNavigationKeepsOnlyTheAppOrigin(t *testing.T) {
	app, err := CheckAppURL("http://127.0.0.1:41234/app/#t=abc")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		target    string
		newWindow bool
		user      bool
		want      Nav
	}{
		// The app's own origin stays, however it was asked for.
		{"http://127.0.0.1:41234/app/?mode=full", false, false, NavAllow},
		{"http://127.0.0.1:41234/app/?mode=mini", false, true, NavAllow},
		{"http://127.0.0.1:41234/v1/view", false, false, NavAllow},
		{"http://127.0.0.1:41234/app/", true, false, NavAllow},
		{"HTTP://127.0.0.1:41234/app/", false, false, NavAllow},
		// about:blank is what a web view loads first; as a new window it
		// would only replace the app.
		{"about:blank", false, false, NavAllow},
		{"about:blank", true, true, NavDrop},
		{"about:config", false, true, NavDrop},
		// The web goes to the browser only on the user's gesture.
		{"http://127.0.0.1:9999/app/", false, true, NavExternal},
		{"https://127.0.0.1:41234/app/", false, true, NavExternal},
		{"http://localhost:41234/app/", false, true, NavExternal},
		{"https://github.com/team-mintc/ccdaddy", false, true, NavExternal},
		{"https://github.com/team-mintc/ccdaddy", true, true, NavExternal},
		{"http://example.com/", false, true, NavExternal},
		{"https://github.com/team-mintc/ccdaddy", false, false, NavDrop},
		{"https://github.com/team-mintc/ccdaddy", true, false, NavDrop},
		{"http://127.0.0.1:9999/app/", false, false, NavDrop},
		// Anything that is not the web is dropped.
		{"file:///C:/Windows/win.ini", false, true, NavDrop},
		{"file:///etc/passwd", false, true, NavDrop},
		{"javascript:alert(1)", false, true, NavDrop},
		{"data:text/html,hi", false, true, NavDrop},
		{"ms-settings:", false, true, NavDrop},
		{"%zz", false, true, NavDrop},
	} {
		if got := Navigation(app, c.target, c.newWindow, c.user); got != c.want {
			t.Errorf("Navigation(%q, newWindow=%v, user=%v) = %v, want %v", c.target, c.newWindow, c.user, got, c.want)
		}
	}
}

func TestIsAppPage(t *testing.T) {
	app, err := CheckAppURL("http://127.0.0.1:41234/app/#t=abc")
	if err != nil {
		t.Fatal(err)
	}
	if !IsAppPage(app, "http://127.0.0.1:41234/app/?mode=mini") {
		t.Error("a page of the app origin is not an app page")
	}
	for _, target := range []string{"about:blank", "http://127.0.0.1:1/app/", "https://127.0.0.1:41234/app/", "", "%zz"} {
		if IsAppPage(app, target) {
			t.Errorf("IsAppPage(%q) = true", target)
		}
	}
	if IsAppPage(nil, "http://127.0.0.1:41234/app/") {
		t.Error("with no app URL, a page is an app page")
	}
}
