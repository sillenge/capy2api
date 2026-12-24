package pool

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

type event struct {
	state     *State
	role      string
	RequestID string         `json:"requestId"`
	Attempt   string         `json:"attempt"`
	Metrics   attemptMetrics `json:"metrics"`
	Type      string         `json:"type"`
	Ready     bool           `json:"ready"`
	exited    bool
}

type child struct {
	cmd  *exec.Cmd
	done chan struct{}
}

func overrides(base []string, values map[string]string) []string {
	result := make([]string, 0, len(base)+len(values))
	for _, entry := range base {
		name, _, _ := strings.Cut(entry, "=")
		if _, ok := values[name]; !ok && name != "CAPY_EVENT_FD" {
			result = append(result, entry)
		}
	}
	for k, v := range values {
		result = append(result, k+"="+v)
	}
	return result
}

func (r *runtime) send(ev event) {
	select {
	case r.events <- ev:
	case <-r.done:
	}
}

func (r *runtime) launch(state *State, role string, env []string, stdout, stderr io.Writer) (*child, error) {
	reader, writer, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	executable, err := os.Executable()
	if err != nil {
		reader.Close()
		writer.Close()
		return nil, err
	}
	command := exec.Command(executable, "--role="+role)
	command.Dir = r.options.Root
	command.Env = append(env, "CAPY_EVENT_FD=3")
	command.Stdout = stdout
	command.Stderr = stderr
	command.ExtraFiles = []*os.File{writer}
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGTERM}
	if err = command.Start(); err != nil {
		reader.Close()
		writer.Close()
		return nil, err
	}
	writer.Close()
	c := &child{cmd: command, done: make(chan struct{})}
	go func() {
		defer reader.Close()
		scanner := bufio.NewScanner(reader)
		scanner.Buffer(make([]byte, 4096), 65536)
		for scanner.Scan() {
			var ev event
			if json.Unmarshal(scanner.Bytes(), &ev) == nil {
				if ev.Type == "chat_interrupted" && role == "account" {
					logEvent("chat_interrupted", "requestId", ev.RequestID, "account", state.ID, "attempt", ev.Attempt, "metrics", ev.Metrics)
					continue
				}
				ev.state = state
				ev.role = role
				r.send(ev)
			}
		}
	}()
	go func() { command.Wait(); close(c.done); r.send(event{state: state, role: role, exited: true}) }()
	return c, nil
}

func (r *runtime) launchAccount(s *State, role string) error {
	directory := filepath.Join(r.options.Data, "accounts", s.ID)
	file := filepath.Join(directory, "logs", role+".log")
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		return err
	}
	log, err := os.OpenFile(file, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	defer log.Close()
	if err = log.Chmod(0600); err != nil {
		return err
	}
	env := overrides(os.Environ(), map[string]string{"CAPY_RELAY_DATA": directory, "CAPY_CONFIG_FILE": s.Socket + ".json", "CAPY_LISTEN_SOCKET": s.Socket, "CAPY_RELAY_SOCKET": s.Socket, "CAPY_WORKTREE_ROOT": filepath.Join(directory, "worktrees"), stateDBEnv: r.engine.Store.db.path, accountEnv: s.ID})
	c, err := r.launch(s, role, env, log, log)
	if err == nil {
		r.engine.mu.Lock()
		s.children = append(s.children, c)
		r.engine.mu.Unlock()
	}
	return err
}

func groupAlive(c *child) bool {
	err := syscall.Kill(-c.cmd.Process.Pid, 0)
	return err == nil || err == syscall.EPERM
}

func stopChildren(children []*child) {
	for _, c := range children {
		syscall.Kill(-c.cmd.Process.Pid, syscall.SIGTERM)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		live := false
		for _, c := range children {
			if groupAlive(c) {
				live = true
			}
		}
		if !live {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	for _, c := range children {
		if groupAlive(c) {
			syscall.Kill(-c.cmd.Process.Pid, syscall.SIGKILL)
		}
	}
	for _, c := range children {
		select {
		case <-c.done:
		case <-time.After(time.Second):
		}
	}
}
