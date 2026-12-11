package register

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

// Neither child receives the gateway's configuration or environment secrets.
func command(ctx context.Context, path string, args ...string) *exec.Cmd {
	c := exec.CommandContext(ctx, path, args...)
	c.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "LANG=C.UTF-8", "HOME=" + os.Getenv("HOME")}
	c.Cancel = func() error { return c.Process.Signal(syscall.SIGTERM) }
	c.WaitDelay = 12 * time.Second
	return c
}

type child struct {
	finish func() error
	stdin  io.WriteCloser
	lines  *bufio.Scanner
}

func launch(c *exec.Cmd) (*child, error) {
	in, err := c.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := c.StdoutPipe()
	if err != nil {
		in.Close()
		return nil, err
	}
	if err = c.Start(); err != nil {
		in.Close()
		out.Close()
		return nil, err
	}
	lines := bufio.NewScanner(out)
	lines.Buffer(make([]byte, 1024), 16384)
	return &child{stdin: in, lines: lines, finish: sync.OnceValue(func() error {
		_ = in.Close()
		return c.Wait()
	})}, nil
}

func (cfg Config) Valid() bool {
	return (cfg.Mode == "" || cfg.Mode == ModeCLI || cfg.Mode == ModeWindow) && filepath.IsAbs(cfg.Server) && filepath.IsAbs(cfg.Chrome) && filepath.IsAbs(cfg.Root)
}

func (cfg Config) Recover(ctx context.Context) error {
	if !cfg.Valid() {
		return errors.New("浏览器插件配置无效")
	}
	// Ant owns the directory lock and waits for an interrupted job to release it.
	return command(ctx, cfg.Server, "--root", cfg.Root, "--reap").Run()
}
