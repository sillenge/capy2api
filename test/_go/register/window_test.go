package register

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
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

func TestPasswordManagerSuppressionArgsAndProfile(t *testing.T) {
	args := suppressPasswordManagerArgs([]string{"--user-data-dir=/tmp/test", "--disable-features=SomeFeature"})
	if !slices.Contains(args, "--disable-features=SomeFeature,PasswordManager,PasswordManagerEnabled,PasswordLeakDetectionEnabled,PasswordAutofill,PasswordGeneration,AutofillServer") ||
		!slices.Contains(args, "--disable-save-password-bubble") {
		t.Fatalf("missing password manager suppression args: %v", args)
	}
	dir := t.TempDir()
	profileDir := filepath.Join(dir, "Default")
	if err := os.MkdirAll(profileDir, 0700); err != nil {
		t.Fatal(err)
	}
	prefsPath := filepath.Join(profileDir, "Preferences")
	if err := os.WriteFile(prefsPath, []byte(`{"profile":{"keep":true}}`), 0600); err != nil {
		t.Fatal(err)
	}
	disablePasswordManagerProfile([]string{"--user-data-dir=" + dir})
	data, err := os.ReadFile(prefsPath)
	if err != nil {
		t.Fatal(err)
	}
	var prefs struct {
		CredentialsEnableService bool `json:"credentials_enable_service"`
		Profile                  struct {
			Keep                     bool  `json:"keep"`
			PasswordManagerEnabled   *bool `json:"password_manager_enabled"`
			PasswordManagerLeakCheck *bool `json:"password_manager_leak_detection"`
		} `json:"profile"`
	}
	if err := json.Unmarshal(data, &prefs); err != nil {
		t.Fatal(err)
	}
	if prefs.CredentialsEnableService || !prefs.Profile.Keep || prefs.Profile.PasswordManagerEnabled == nil || *prefs.Profile.PasswordManagerEnabled ||
		prefs.Profile.PasswordManagerLeakCheck == nil || *prefs.Profile.PasswordManagerLeakCheck {
		t.Fatalf("password manager profile preference not applied: %s", data)
	}
}

func TestWindowGeometryTilesDesktop(t *testing.T) {
	for _, total := range []int{1, 2, 3, 4, 8, 16} {
		rects := make([][4]int, total)
		for slot := 0; slot < total; slot++ {
			x, y, w, h := windowGeometryAt(1920, 1080, slot, total)
			if x < 0 || y < 0 || w < 100 || h < 100 || x+w > 1920 || y+h > 1080 {
				t.Fatalf("total %d slot %d: out of desktop: %d,%d %dx%d", total, slot, x, y, w, h)
			}
			rects[slot] = [4]int{x, y, w, h}
		}
		for i := 0; i < total; i++ {
			for j := i + 1; j < total; j++ {
				a, b := rects[i], rects[j]
				if a[0] < b[0]+b[2] && b[0] < a[0]+a[2] && a[1] < b[1]+b[3] && b[1] < a[1]+a[3] {
					t.Fatalf("total %d: slots %d and %d overlap", total, i, j)
				}
			}
		}
	}
	if x, y, w, h := windowGeometryAt(1920, 1080, 3, 1); x != 4 || y != 4 || w != 1912 || h != 1072 {
		t.Fatalf("single window geometry = %d,%d %dx%d", x, y, w, h)
	}
}

func TestApplyWindowGeometryReplacesPlacement(t *testing.T) {
	args := applyWindowGeometry([]string{"/chrome", "--window-size=1,1", "--window-position=2,2", "--headless=new"}, "10,20,800,600")
	if slices.Contains(args, "--window-size=1,1") || slices.Contains(args, "--window-position=2,2") {
		t.Fatalf("old placement retained: %v", args)
	}
	if !slices.Contains(args, "--window-position=10,20") || !slices.Contains(args, "--window-size=800,600") ||
		!slices.Contains(args, "--headless=new") {
		t.Fatalf("geometry not applied: %v", args)
	}
}

func TestWindowModeAssignsDesktopRegion(t *testing.T) {
	t.Setenv("DISPLAY", ":12")
	t.Setenv("CAPY_DESKTOP_SIZE", "1600x900")
	cfg := Config{Server: "/ant", Root: "/data", Chrome: "/chrome", Mode: ModeWindow, WindowSlot: 3, WindowTotal: 4}
	cmd, err := antCommand(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	var geometry string
	for _, env := range cmd.Env {
		if value, ok := strings.CutPrefix(env, windowGeometryEnv+"="); ok {
			geometry = value
		}
	}
	if strings.Count(geometry, ",") != 3 {
		t.Fatalf("missing window geometry environment: %q", geometry)
	}
	for _, total := range []int{0, 1} {
		cfg.WindowTotal = total
		cmd, err = antCommand(context.Background(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		for _, env := range cmd.Env {
			if strings.HasPrefix(env, windowGeometryEnv+"=") {
				t.Fatalf("geometry must be omitted for windowTotal=%d", total)
			}
		}
	}
	cfg.WindowTotal = 0
	cmd, err = antCommand(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, env := range cmd.Env {
		if strings.HasPrefix(env, windowGeometryEnv+"=") {
			t.Fatal("geometry must be omitted for non-tiled window jobs")
		}
	}
}
