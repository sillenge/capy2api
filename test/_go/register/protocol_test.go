package register

import (
	"bufio"
	"context"
	"io"
	"strings"
	"testing"
	"time"
)

func TestRejectFrames(t *testing.T) {
	for _, line := range []string{"", "{", `{"version":2,"taskId":"t"}`, `{"version":1,"taskId":" "}`} {
		if _, err := readFrame(bufio.NewScanner(strings.NewReader(line))); err == nil {
			t.Errorf("accepted %q", line)
		}
	}
	for _, line := range []string{
		`{"version":1,"taskId":"t","type":"test_reply"}`,
		`{"version":1,"taskId":"t","type":"start","email":"demo@example.test","config":{"server":"/ant","root":"/root","chrome":"/chrome"}}`,
		`{"version":1,"taskId":"t","type":"start","config":{"preview":true,"server":"relative","root":"/root","chrome":"/chrome"}}`,
	} {
		if err := Worker(context.Background(), strings.NewReader(line), io.Discard); err == nil {
			t.Errorf("accepted %q", line)
		}
	}
}

// Exercise the full local drill in memory, without a server or a browser.
func TestLocalDrill(t *testing.T) {
	const stages = "page signin signup form submitted challenge verified profile skip continue result"
	names := strings.Fields(stages)
	page := &fixture{events: make(chan pageEvent, len(names))}
	var plan []step
	replies := make(chan message, 1)
	var events []pageEvent
	for i, name := range names {
		plan = append(plan, step{name: name})
		event := pageEvent{Name: name, reply: make(chan string, 1), sent: make(chan struct{})}
		close(event.sent)
		page.events <- event
		events = append(events, event)
		if name == "challenge" {
			reply := frame("job", i+1, "test_reply")
			reply.Reply = "000001"
			replies <- reply
		}
	}
	plan = append(plan, step{name: "cleanup"})
	var emitted []string
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	err := runPage(ctx, frame("job", 0, "start"), page, plan, 0, replies, nil, func(name string) error {
		emitted = append(emitted, name)
		return nil
	})
	if err != nil || strings.Join(emitted, " ") != stages {
		t.Fatalf("unexpected drill progress %v: %v", emitted, err)
	}
	for _, event := range events {
		var want string
		if event.Name == "challenge" {
			want = "000001"
		}
		if len(event.reply) != 1 || <-event.reply != want {
			t.Errorf("unexpected response to %s", event.Name)
		}
	}
}

func TestChallengeRejectsMismatchedReply(t *testing.T) {
	steps := (Config{Preview: true}).steps()
	idx := 0
	for idx < len(steps) && steps[idx].name != "challenge" {
		idx++
	}
	if idx == len(steps) {
		t.Fatal("missing challenge")
	}
	start := frame("job", 0, "start")
	for _, tc := range []struct {
		task, kind, code string
		seq              int
	}{
		{"other", "test_reply", "000001", idx + 1}, {"job", "test_reply", "000001", idx}, {"job", "wrong", "000001", idx + 1}, {"job", "test_reply", "x12345", idx + 1},
	} {
		f := &fixture{events: make(chan pageEvent, 1)}
		ev := pageEvent{Name: "challenge", reply: make(chan string, 1)}
		f.events <- ev
		replies := make(chan message, 1)
		m := frame(tc.task, tc.seq, tc.kind)
		m.Reply = tc.code
		replies <- m
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		err := runPage(ctx, start, f, steps, idx, replies, nil, func(string) error { return nil })
		cancel()
		if err == nil || err.Error() != "验证响应不匹配" || len(ev.reply) != 0 {
			t.Fatalf("unexpected reply handling for %+v: %v", tc, err)
		}
	}
}

func TestChildFailurePreserved(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	c, err := launch(command(ctx, "/bin/false"))
	if err != nil {
		t.Fatal(err)
	}
	if c.lines.Scan() {
		t.Error("unexpected stdout")
	}
	first := c.finish()
	if first == nil || c.finish() != first {
		t.Fatal("child exit status lost")
	}
}

func TestPreviewStopsAtFilled(t *testing.T) {
	cfg := Config{Preview: true, Mode: ModeCLI}
	if !cfg.validInput() || (Config{}).validInput() {
		t.Fatal("preview must be explicitly selected")
	}
	for _, mode := range []string{ModeCLI, ModeWindow} {
		cfg.Mode = mode
		plan := cfg.steps()
		var names []string
		for _, s := range plan {
			names = append(names, s.name)
		}
		want := "accepted ant created ready home signin signup email password next challenge inbox filled"
		if mode == ModeWindow {
			want += " review"
		}
		if strings.Join(names, " ") != want+" cleanup" {
			t.Fatal(names)
		}
		for _, name := range []string{"verified", "continue", "result", "code_request"} {
			if (access{"POST", 200, name}).line(plan) != "" {
				t.Fatal("unexpected preview log", name)
			}
		}
	}
	page := &fixture{events: make(chan pageEvent, 1)}
	ev := pageEvent{Name: "filled", Value: "123456", reply: make(chan string, 1), sent: make(chan struct{})}
	close(ev.sent)
	page.events <- ev
	plan := (Config{Preview: true}).steps()
	if runPage(t.Context(), frame("job", 0, "start"), page, plan, len(plan)-2, nil, nil, func(string) error { return nil }) == nil {
		t.Fatal("preview must not send the filled code back")
	}
}

func TestSignupIsolation(t *testing.T) {
	signup := &Signup{Email: "single@example.test", Password: "  valid  "}
	cfg := Config{Signup: signup}
	if !cfg.validInput() || (Config{Preview: true, Signup: signup}).validInput() {
		t.Fatal("mixed registration and diagnostic tasks")
	}
	for _, invalid := range []Signup{
		{"first@example.test,second@example.test", "pw"}, {"first@example.test", "  "},
		{"first@example.test", "a\nb"}, {"first@example.test", strings.Repeat("a", 257)},
	} {
		if invalid.Valid() {
			t.Fatal("invalid signup accepted")
		}
	}
	for _, mode := range []string{ModeCLI, ModeWindow} {
		cfg.Mode = mode
		var names []string
		for _, step := range cfg.steps() {
			names = append(names, step.name)
		}
		want := "accepted ant created ready signup form next code_request code_received code_filled workspace_for workspace_name subscription github features"
		if mode == ModeWindow {
			want += " review"
		}
		if strings.Join(names, " ") != want+" cleanup" {
			t.Fatal(names)
		}
	}
}

func TestSignupReplyBoundToRequest(t *testing.T) {
	for _, tc := range []struct {
		task, kind, code string
		seq              int
		ok               bool
	}{
		{"job", "code_reply", "012345", 10, true}, {"other", "code_reply", "012345", 10, false},
		{"job", "code_reply", "012345", 9, false}, {"job", "test_reply", "012345", 10, false},
		{"job", "code_reply", "12345x", 10, false},
	} {
		ch := make(chan message, 1)
		m := frame(tc.task, tc.seq, tc.kind)
		m.Reply = tc.code
		ch <- m
		code, err := waitReply(t.Context(), nil, ch, "job", 10, "code_reply")
		if (err == nil) != tc.ok || (code == tc.code) != tc.ok {
			t.Fatal("incorrect signup reply handling")
		}
	}
}

func TestReviewWaitMatchesTaskMode(t *testing.T) {
	if signupReviewWait != 8*time.Second || previewReviewWait != 45*time.Second {
		t.Fatalf("unexpected review waits: signup=%s preview=%s", signupReviewWait, previewReviewWait)
	}
	signup := &Signup{Email: "review@example.test", Password: "valid-password"}
	for _, tc := range []struct {
		cfg  Config
		want string
	}{
		{Config{Signup: signup, Mode: ModeWindow}, "最多保留 8 秒"},
		{Config{Preview: true, Mode: ModeWindow}, "最多保留 45 秒"},
	} {
		label := ""
		for _, s := range tc.cfg.steps() {
			if s.name == "review" {
				label = s.label
			}
		}
		if !strings.Contains(label, tc.want) {
			t.Fatalf("review label = %q, want %q", label, tc.want)
		}
	}
	for _, tc := range []Config{{Signup: signup}, {Preview: true}} {
		for _, s := range tc.steps() {
			if s.name == "review" {
				t.Fatal("CLI mode must not wait for review")
			}
		}
	}
}
