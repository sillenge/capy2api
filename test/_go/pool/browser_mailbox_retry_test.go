package pool

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestBrowserMailboxLoginRetrySettings(t *testing.T) {
	if browserMailboxLoginRetries != 3 {
		t.Fatalf("retries = %d, want 3", browserMailboxLoginRetries)
	}
	if browserMailboxLoginRetryDelay != 5*time.Second {
		t.Fatalf("retry delay = %s, want 5s", browserMailboxLoginRetryDelay)
	}
}

func TestBrowserMailboxLoginRetriesUntilSuccess(t *testing.T) {
	logs := []string{}
	attempts := 0
	err := retryBrowserMailboxLogin(context.Background(), func(line string) {
		logs = append(logs, line)
	}, 3, time.Millisecond, func() (string, error) {
		attempts++
		if attempts <= 3 {
			return "连接 IMAP 服务器失败", errors.New("connection refused")
		}
		return "", nil
	})
	if err != nil {
		t.Fatalf("retry did not succeed: %v", err)
	}
	if attempts != 4 {
		t.Fatalf("attempts = %d, want 4", attempts)
	}
	if len(logs) != 3 || !strings.Contains(logs[0], "第 1 次重试") || !strings.Contains(logs[2], "第 3 次重试") {
		t.Fatalf("unexpected retry logs: %v", logs)
	}
}

func TestBrowserMailboxLoginStopsAfterThreeRetries(t *testing.T) {
	logs := []string{}
	attempts := 0
	err := retryBrowserMailboxLogin(context.Background(), func(line string) {
		logs = append(logs, line)
	}, 3, time.Millisecond, func() (string, error) {
		attempts++
		return "邮箱登录失败", errors.New("authentication failed")
	})
	if !errors.Is(err, errMailboxLoginExhausted) {
		t.Fatalf("error = %v, want exhausted login failure", err)
	}
	if attempts != 4 {
		t.Fatalf("attempts = %d, want 4", attempts)
	}
	if len(logs) != 4 || !strings.Contains(logs[3], "已重试 3 次仍失败") {
		t.Fatalf("unexpected retry logs: %v", logs)
	}
}

func TestBrowserMailboxLoginStopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	attempts := 0
	err := retryBrowserMailboxLogin(ctx, func(string) {}, 3, time.Hour, func() (string, error) {
		attempts++
		cancel()
		return "连接失败", errors.New("canceled")
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context canceled", err)
	}
	if attempts != 1 {
		t.Fatalf("attempts = %d, want 1", attempts)
	}
}
