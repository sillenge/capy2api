package register

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	ModeCLI           = "cli"
	ModeWindow        = "window"
	signupPortFile    = "CAPY_ANT_SIGNUP_PORT_FILE"
	windowChrome      = "CAPY_ANT_WINDOW_CHROME"
	windowGeometryEnv = "CAPY_ANT_WINDOW_GEOMETRY"
	maxWindowThreads  = 16
)

var dimensionsPattern = regexp.MustCompile(`dimensions:\s+(\d+)x(\d+)`)
var xrandrPattern = regexp.MustCompile(`current (\d+) x (\d+)`)

var desktopSizeOnce sync.Once
var desktopWidth, desktopHeight int

// DesktopSize reports the primary desktop size so concurrent window-mode
// registrations can be tiled. Tests and unusual desktops can override it with
// CAPY_DESKTOP_SIZE=1920x1080.
func DesktopSize() (int, int) {
	desktopSizeOnce.Do(func() { desktopWidth, desktopHeight = detectDesktopSize() })
	return desktopWidth, desktopHeight
}

func detectDesktopSize() (int, int) {
	if spec := os.Getenv("CAPY_DESKTOP_SIZE"); spec != "" {
		parts := strings.SplitN(strings.ToLower(strings.TrimSpace(spec)), "x", 2)
		if len(parts) == 2 {
			w, errW := strconv.Atoi(strings.TrimSpace(parts[0]))
			h, errH := strconv.Atoi(strings.TrimSpace(parts[1]))
			if errW == nil && errH == nil && w >= 320 && h >= 240 {
				return w, h
			}
		}
	}
	probes := []struct {
		args    []string
		pattern *regexp.Regexp
	}{
		{[]string{"xdpyinfo"}, dimensionsPattern},
		{[]string{"xrandr", "--current"}, xrandrPattern},
	}
	for _, probe := range probes {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		out, err := exec.CommandContext(ctx, probe.args[0], probe.args[1:]...).Output()
		cancel()
		if err != nil {
			continue
		}
		if m := probe.pattern.FindSubmatch(out); len(m) == 3 {
			w, errW := strconv.Atoi(string(m[1]))
			h, errH := strconv.Atoi(string(m[2]))
			if errW == nil && errH == nil && w >= 320 && h >= 240 {
				return w, h
			}
		}
	}
	return 1920, 1080
}

// windowGeometryAt splits a w×h desktop into total cells and returns the slot
// rectangle with a small gap. The column count is chosen to keep cells close
// to the desktop aspect ratio.
func windowGeometryAt(width, height, slot, total int) (x, y, w, h int) {
	if total < 1 {
		total = 1
	}
	if total > maxWindowThreads {
		total = maxWindowThreads
	}
	if slot < 0 || slot >= total {
		slot = 0
	}
	cols, rows := windowGrid(total, width, height)
	cellWidth, cellHeight := width/cols, height/rows
	const gap = 4
	x = (slot%cols)*cellWidth + gap
	y = (slot/cols)*cellHeight + gap
	w = cellWidth - 2*gap
	h = cellHeight - 2*gap
	if w < 100 {
		w = 100
	}
	if h < 100 {
		h = 100
	}
	return x, y, w, h
}

func windowGrid(total, width, height int) (int, int) {
	desktopRatio := float64(width) / float64(height)
	bestCols, bestRows, bestDelta := 1, total, math.MaxFloat64
	for cols := 1; cols <= total; cols++ {
		rows := (total + cols - 1) / cols
		ratio := (float64(width) / float64(cols)) / (float64(height) / float64(rows))
		delta := math.Abs(math.Log(ratio / desktopRatio))
		if delta < bestDelta {
			bestCols, bestRows, bestDelta = cols, rows, delta
		}
	}
	return bestCols, bestRows
}

func HasDisplay() bool {
	return os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != ""
}

// Forward only the desktop connection settings, and only to window jobs.
// Ant replaces HOME with the temporary profile before starting Chrome.
func withDisplay(cmd *exec.Cmd) {
	for _, key := range []string{"DISPLAY", "WAYLAND_DISPLAY", "XDG_RUNTIME_DIR", "XAUTHORITY"} {
		value := os.Getenv(key)
		if key == "XAUTHORITY" && value == "" && os.Getenv("DISPLAY") != "" && os.Getenv("HOME") != "" {
			value = filepath.Join(os.Getenv("HOME"), ".Xauthority")
		}
		if value != "" {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
	}
}

func antCommand(ctx context.Context, cfg Config) (*exec.Cmd, error) {
	chrome := cfg.Chrome
	shim := cfg.Mode == ModeWindow || cfg.Signup != nil
	if shim {
		// Use the entrypoint shim only for a window or a one-off signup tab.
		exe, err := os.Executable()
		if err != nil {
			return nil, err
		}
		chrome = exe
	}
	cmd := command(ctx, cfg.Server, "--temporary", "--parent-managed-timeout", "--root", cfg.Root, "--chrome", chrome)
	if cfg.Mode == ModeWindow {
		withDisplay(cmd)
		if cfg.WindowTotal > 1 && cfg.WindowSlot >= 0 {
			x, y, w, h := windowGeometryAt(desktopWidthOrDetect(), desktopHeightOrDetect(), cfg.WindowSlot, cfg.WindowTotal)
			cmd.Env = append(cmd.Env, fmt.Sprintf("%s=%d,%d,%d,%d", windowGeometryEnv, x, y, w, h))
		}
	}
	if shim {
		cmd.Env = append(cmd.Env, windowChrome+"="+cfg.Chrome)
	}
	return cmd, nil
}

func desktopWidthOrDetect() int {
	w, _ := DesktopSize()
	return w
}

func desktopHeightOrDetect() int {
	_, h := DesktopSize()
	return h
}

// applyWindowGeometry replaces any inherited placement with the slot region so
// concurrent Ant windows tile the desktop instead of stacking.
func applyWindowGeometry(args []string, spec string) []string {
	parts := strings.Split(spec, ",")
	if len(parts) != 4 {
		return args
	}
	kept := args[:0]
	for _, arg := range args {
		flag, _, _ := strings.Cut(arg, "=")
		if strings.EqualFold(flag, "--window-position") || strings.EqualFold(flag, "--window-size") {
			continue
		}
		kept = append(kept, arg)
	}
	x, y, w, h := parts[0], parts[1], parts[2], parts[3]
	return append(kept, "--window-position="+x+","+y, "--window-size="+w+","+h)
}

func windowArgs(chrome string, args []string) []string {
	out := []string{chrome}
	if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") != "" {
		out = append(out, "--ozone-platform=wayland")
	}
	for _, arg := range args {
		flag, _, _ := strings.Cut(arg, "=")
		if !strings.EqualFold(flag, "--headless") {
			out = append(out, arg)
		}
	}
	return out
}

// Keep Chrome's password-save bubble out of the automation window. The
// profile preference is the primary guard; the feature flags also disable the
// password manager UI before any login form is submitted.
var passwordManagerFeatures = []string{
	"PasswordManager", "PasswordManagerEnabled", "PasswordLeakDetectionEnabled",
	"PasswordAutofill", "PasswordGeneration", "AutofillServer",
}

func suppressPasswordManagerArgs(args []string) []string {
	features := strings.Join(passwordManagerFeatures, ",")
	merged := false
	for i, arg := range args {
		if value, ok := strings.CutPrefix(arg, "--disable-features="); ok {
			if value == "" {
				args[i] = "--disable-features=" + features
			} else {
				args[i] = arg + "," + features
			}
			merged = true
			break
		}
	}
	if !merged {
		args = append(args, "--disable-features="+features)
	}
	return append(args, "--disable-save-password-bubble")
}

func disablePasswordManagerProfile(args []string) {
	dir := ""
	for _, arg := range args {
		if value, ok := strings.CutPrefix(arg, "--user-data-dir="); ok {
			dir = value
			break
		}
	}
	if dir == "" {
		return
	}
	prefsDir := filepath.Join(dir, "Default")
	if err := os.MkdirAll(prefsDir, 0700); err != nil {
		return
	}
	path := filepath.Join(prefsDir, "Preferences")
	prefs := map[string]any{}
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &prefs)
		if prefs == nil {
			prefs = map[string]any{}
		}
	}
	prefs["credentials_enable_service"] = false
	profile, _ := prefs["profile"].(map[string]any)
	if profile == nil {
		profile = map[string]any{}
	}
	profile["password_manager_enabled"] = false
	profile["password_manager_leak_detection"] = false
	prefs["profile"] = profile
	data, err := json.Marshal(prefs)
	if err != nil {
		return
	}
	_ = os.WriteFile(path, data, 0600)
}

// ExecWindowChrome keeps Ant's monitored PID, profile and cleanup semantics.
// A normal gateway/worker invocation is never a browser entrypoint.
func ExecWindowChrome() error {
	chrome := os.Getenv(windowChrome)
	if filepath.Base(os.Args[0]) != "chrome" || !filepath.IsAbs(chrome) {
		return nil
	}
	os.Unsetenv(windowChrome)
	args := windowArgs(chrome, os.Args[1:])
	if spec := os.Getenv(windowGeometryEnv); spec != "" {
		os.Unsetenv(windowGeometryEnv)
		args = applyWindowGeometry(args, spec)
	}
	if path := os.Getenv(signupPortFile); path != "" {
		os.Unsetenv(signupPortFile)
		// Ant already chose a loopback debugging port. Do not start a second listener.
		for _, arg := range os.Args[1:] {
			if port, ok := strings.CutPrefix(arg, "--remote-debugging-port="); ok {
				if err := os.WriteFile(path, []byte(port), 0600); err != nil {
					return err
				}
				break
			}
		}
		if !HasDisplay() {
			args = append([]string{chrome}, os.Args[1:]...)
		}
	}
	args = suppressPasswordManagerArgs(args)
	disablePasswordManagerProfile(args)
	return syscall.Exec(chrome, args, os.Environ())
}
