package pool

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestFirstOutputBeforeStreamEnd(t *testing.T) {
	const lead = 15 * time.Millisecond
	t.Run("reasoning before answer", func(t *testing.T) {
		gate, release := context.WithCancel(t.Context())
		defer release()
		f := newGateway(t, func(w http.ResponseWriter, r *http.Request) {
			s := newAccountSSE(w, "test", 0, "fixture")
			s.ping()
			time.Sleep(lead)
			s.chunk(map[string]any{"reasoning_content": "step"}, "")
			<-gate.Done()
			s.content("answer")
			s.done()
		})
		first := checkFirstOutput(t, f, `"reasoning_content":"step"`, release)
		if first < lead.Milliseconds() {
			t.Fatal("role or heartbeat counted as output")
		}
	})
	t.Run("polled answer before archive", func(t *testing.T) {
		gate, release := context.WithCancel(t.Context())
		defer release()
		a := testJamAccount(t, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/archive"):
				<-gate.Done()
				io.WriteString(w, `{}`)
			case strings.HasSuffix(r.URL.Path, "/events"):
				io.WriteString(w, `{"items":[{"kind":"assistant","payload":{"blocks":[{"type":"text","text":"answer"}]}}]}`)
			default:
				io.WriteString(w, `{"id":"jam_test","runStatus":"done"}`)
			}
		})
		a.archive = true
		checkFirstOutput(t, newGateway(t, a.chat), `"content":"answer"`, release)
	})
}

// Hold completion until the client has actually received the expected output.
func checkFirstOutput(t *testing.T, f *gatewayFixture, want string, release context.CancelFunc) int64 {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	body := `{"model":"fixture/model","messages":[{"role":"user","content":"hello"}],"stream":true}`
	req, err := http.NewRequestWithContext(ctx, "POST", f.server.URL+"/v1/chat/completions", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer first")
	res, err := f.server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	reader := bufio.NewReader(res.Body)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("waiting for %s: %v", want, err)
		}
		if strings.Contains(line, want) {
			break
		}
	}
	const gap = 50 * time.Millisecond
	time.Sleep(gap)
	release()
	rest, err := io.ReadAll(reader)
	if err != nil || !strings.Contains(string(rest), "[DONE]") {
		t.Fatalf("invalid stream ending: %q, %v", rest, err)
	}
	_, rows, _, err := f.engine.Store.db.usageReport(t.Context(), time.Time{}, 1, 0)
	if err != nil || len(rows) != 1 || rows[0].FirstTokenMS == nil {
		t.Fatalf("missing first output time: %+v, %v", rows, err)
	}
	first, total := *rows[0].FirstTokenMS, rows[0].DurationMS
	t.Logf("first output %d ms, total %d ms", first, total)
	if total-first < gap.Milliseconds() {
		t.Fatalf("first output missed the client-observed gap of %v", gap)
	}
	return first
}
