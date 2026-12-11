package register

import (
	"context"
	"slices"
	"testing"
)

func TestWindowLaunch(t *testing.T) {
	t.Setenv("DISPLAY", ":12")
	t.Setenv("WAYLAND_DISPLAY", "")
	t.Setenv("XAUTHORITY", "/test/xauthority")
	t.Setenv("CAPY_CONFIG_FILE", "/test/config")
	cfg := Config{Server: "/ant", Root: "/data", Chrome: "/chrome", Mode: ModeCLI}
	cli, err := antCommand(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Mode = ModeWindow
	window, err := antCommand(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, setting := range []string{"DISPLAY=:12", "XAUTHORITY=/test/xauthority", windowChrome + "=/chrome"} {
		if slices.Contains(cli.Env, setting) || !slices.Contains(window.Env, setting) {
			t.Errorf("wrong display env for %s", setting)
		}
	}
	if !slices.Contains(cli.Args, cfg.Chrome) || slices.Contains(window.Args, cfg.Chrome) || slices.Contains(window.Env, "CAPY_CONFIG_FILE=/test/config") {
		t.Fatal("unexpected browser command or environment")
	}
	args := windowArgs(cfg.Chrome, []string{"--headless", "--user-data-dir=/tmp/test", "--headless=new", "http://127.0.0.1/test"})
	if !slices.Equal(args, []string{"/chrome", "--user-data-dir=/tmp/test", "http://127.0.0.1/test"}) {
		t.Fatal(args)
	}
	t.Setenv("DISPLAY", "")
	t.Setenv("WAYLAND_DISPLAY", "wayland-0")
	if !HasDisplay() || !slices.Contains(windowArgs(cfg.Chrome, nil), "--ozone-platform=wayland") {
		t.Fatal("Wayland-only desktop not selected")
	}
}

func TestAccessLogAllowlist(t *testing.T) {
	for _, a := range []access{
		{"GET", 200, "arbitrary"}, {"POST", 200, "unknown"}, {"POST", 200, "cleanup"},
		{"POST", 422, "invalid"}, {"POST", 500, "form"}, {"unknown", 200, "form"},
	} {
		if line := a.line((Config{Preview: true}).steps()); line != "" {
			t.Errorf("unexpected access line %q", line)
		}
	}
}
