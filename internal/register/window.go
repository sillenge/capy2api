package register

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

const (
	ModeCLI        = "cli"
	ModeWindow     = "window"
	signupPortFile = "CAPY_ANT_SIGNUP_PORT_FILE"
	windowChrome   = "CAPY_ANT_WINDOW_CHROME"
)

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
	}
	if shim {
		cmd.Env = append(cmd.Env, windowChrome+"="+cfg.Chrome)
	}
	return cmd, nil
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

// ExecWindowChrome keeps Ant's monitored PID, profile and cleanup semantics.
// A normal gateway/worker invocation is never a browser entrypoint.
func ExecWindowChrome() error {
	chrome := os.Getenv(windowChrome)
	if filepath.Base(os.Args[0]) != "chrome" || !filepath.IsAbs(chrome) {
		return nil
	}
	os.Unsetenv(windowChrome)
	args := windowArgs(chrome, os.Args[1:])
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
	return syscall.Exec(chrome, args, os.Environ())
}
