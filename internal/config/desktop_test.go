package config

import (
	"errors"
	"strings"
	"testing"
)

// desktop.mode travels as a word and the loader reads it as one; half a
// document (no [desktop] at all) leaves it at auto.
func TestTheDesktopModeIsReadFromTheFileAndDefaultsToAuto(t *testing.T) {
	cfg, err := Parse([]byte("[desktop]\nmode = \"off\"\n"))
	if err != nil {
		t.Fatalf("Parse() = %v", err)
	}
	if cfg.DesktopMode != "off" {
		t.Errorf("DesktopMode = %q, want off", cfg.DesktopMode)
	}
	cfg, err = Parse(nil)
	if err != nil {
		t.Fatalf("Parse(nil) = %v", err)
	}
	if cfg.DesktopMode != "auto" {
		t.Errorf("DesktopMode = %q with no [desktop], want auto", cfg.DesktopMode)
	}
}

// An unknown mode is refused by the loader AND by `config set`, and both
// refusals list the three that work. A set that wrote a word the loader then
// refused would switch the whole file off, not just this key.
func TestAnUnknownDesktopModeIsRefusedByLoaderAndSet(t *testing.T) {
	cfg, err := Parse([]byte("[desktop]\nmode = \"sometimes\"\n"))
	if err == nil {
		t.Fatalf("Parse() = %+v, want a refusal", cfg)
	}
	if !cfg.Equal(Config{}) {
		t.Errorf("a rejected document yielded %+v, want the zero Config", cfg)
	}
	for _, name := range []string{"auto", "on", "off", FileName} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("the refusal %q does not name %q", err, name)
		}
	}

	d := newDocument()
	err = d.Set(keyDesktopMode, "sometimes")
	if err == nil {
		t.Fatal("Set(desktop.mode, sometimes) = nil, want a refusal")
	}
	if errors.Is(err, ErrUnknownKey) {
		t.Errorf("Set(desktop.mode, sometimes) = %v; the key is real and the value is not", err)
	}
}

// What `config set desktop.mode on` writes comes back through the effective
// config, which is what makes the key do anything at all.
func TestTheDesktopModeRoundTripsThroughTheFile(t *testing.T) {
	d := newDocument()
	if err := d.Set(keyDesktopMode, " on "); err != nil {
		t.Fatalf("Set() = %v", err)
	}
	raw, err := d.Encode()
	if err != nil {
		t.Fatalf("Encode() = %v", err)
	}
	if !strings.Contains(string(raw), "[desktop]") {
		t.Errorf("the written file has no [desktop] table:\n%s", raw)
	}
	cfg, err := Parse(raw)
	if err != nil {
		t.Fatalf("Parse(written) = %v\n%s", err, raw)
	}
	if cfg.DesktopMode != "on" {
		t.Errorf("DesktopMode = %q after set, want on", cfg.DesktopMode)
	}
}
