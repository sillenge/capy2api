package pool

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

func (m *mailboxReader) Prime() error {
	m.since = time.Now()
	for _, folder := range m.cfg.Folders {
		m.step("folder", folder)
		out, e := m.command("EXAMINE " + imapQuote(folder))
		if e != nil {
			return errors.New("邮箱收件目录无法打开")
		}
		a := uidNextRE.FindSubmatch(out)
		b := uidValidityRE.FindSubmatch(out)
		if len(a) < 2 || len(b) < 2 {
			return errors.New("邮箱未返回有效的邮件序号，请检查服务器配置")
		}
		next, _ := strconv.ParseUint(string(a[1]), 10, 32)
		m.baselines[folder] = uint32(next)
		m.validity[folder] = string(b[1])
	}
	return nil
}

const mailboxWaitTimeout = 120 * time.Second

var errMailboxWaitTimeout = errors.New("等待邮箱验证码超时，请检查收信文件夹，或手动填写验证码")

type mailboxScan struct {
	Seen            int `json:"seen"`
	WrongRecipient  int `json:"wrongRecipient"`
	Stale           int `json:"stale"`
	TooLarge        int `json:"tooLarge"`
	NotVerification int `json:"notVerification"`
	NoCode          int `json:"noCode"`
	ReadErrors      int `json:"readErrors"`
}

func (m *mailboxReader) WaitVerification(email string) (mailVerification, error) {
	return m.waitVerification(email, false)
}

// verificationPollDelays is the re-check schedule for a job waiting on a
// mailbox code: 1s, 5s, 10s, 20s, 40s, then every 60s until the job ends.
var verificationPollDelays = [...]time.Duration{
	time.Second, 5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second, 60 * time.Second,
}

func verificationPollDelay(attempt int) time.Duration {
	if attempt < 0 {
		attempt = 0
	}
	if attempt >= len(verificationPollDelays) {
		return verificationPollDelays[len(verificationPollDelays)-1]
	}
	return verificationPollDelays[attempt]
}

// scanVerification opens the configured folders once and returns the newest
// matching code. Statistics are accumulated by the caller across attempts.
func (m *mailboxReader) scanVerification(email string, latest bool, stats *mailboxScan) (mailVerification, string, error) {
	var newest mailVerification
	var newestAt time.Time
	var newestFolder string
	for _, folder := range m.cfg.Folders {
		out, e := m.command("EXAMINE " + imapQuote(folder))
		if e != nil {
			return mailVerification{}, "", errors.New("轮询时无法打开收信文件夹，请检查 IMAP 连接")
		}
		m.step("folder_opened", folder)
		v := uidValidityRE.FindSubmatch(out)
		if len(v) < 2 {
			return mailVerification{}, "", errors.New("收信文件夹的邮件序号发生变化，请重新开始测试或登录")
		}
		if m.validity[folder] == "" {
			// Latest-code lookup starts without a prior inbox snapshot. Scan
			// the recent window and rely on the task submission time filter.
			m.validity[folder] = string(v[1])
			m.baselines[folder] = 1
		}
		if string(v[1]) != m.validity[folder] {
			return mailVerification{}, "", errors.New("收信文件夹的邮件序号发生变化，请重新开始测试或登录")
		}
		start := m.baselines[folder]
		if start == 0 {
			start = 1
		}
		found, e := m.command(fmt.Sprintf("UID SEARCH UID %d:*", start))
		if e != nil {
			stats.ReadErrors++
			continue
		}
		mt := uidRE.FindSubmatch(found)
		if len(mt) < 2 {
			stats.ReadErrors++
			continue
		}
		parts := strings.Fields(string(mt[1]))
		if len(parts) > 100 {
			parts = parts[len(parts)-100:]
		}
		for _, p := range parts {
			uid64, _ := strconv.ParseUint(p, 10, 32)
			uid := uint32(uid64)
			if uid < start {
				continue
			}
			if uid >= m.baselines[folder] {
				m.baselines[folder] = uid + 1
			}
			stats.Seen++
			meta, e := m.command(fmt.Sprintf("UID FETCH %d (RFC822.SIZE INTERNALDATE)", uid))
			if e != nil {
				stats.ReadErrors++
				continue
			}
			sz := sizeRE.FindSubmatch(meta)
			dt := internalDateRE.FindSubmatch(meta)
			if len(sz) < 2 {
				stats.ReadErrors++
				continue
			}
			size, _ := strconv.Atoi(string(sz[1]))
			if size > maxVerificationMailSize {
				stats.TooLarge++
				continue
			}
			var received time.Time
			if len(dt) > 1 {
				received, _ = time.Parse("2-Jan-2006 15:04:05 -0700", strings.TrimSpace(string(dt[1])))
			}
			if latest {
				if received.IsZero() || received.Before(m.since) {
					stats.Stale++
					continue
				}
			} else if !received.IsZero() && received.Before(m.since.Add(-30*time.Second)) {
				stats.Stale++
				continue
			}
			raw, e := m.command(fmt.Sprintf("UID FETCH %d (BODY.PEEK[])", uid))
			if e != nil {
				stats.ReadErrors++
				continue
			}
			source := imapFetchLiteral(raw)
			if len(source) > 0 {
				m.step("message_read", folder)
			}
			result, outcome := inspectVerification(source, email, m.since)
			switch outcome {
			case verificationUnreadable:
				stats.ReadErrors++
			case verificationRecipientMismatch:
				stats.WrongRecipient++
			case verificationStale:
				stats.Stale++
			case verificationUnrelated:
				stats.NotVerification++
			case verificationNoCode:
				stats.NoCode++
			case verificationMatched:
				if latest && result.Code == "" {
					stats.NoCode++
				}
			}
			if latest {
				if result.Code != "" && !received.Before(newestAt) {
					newest, newestAt, newestFolder = result, received, folder
				}
				continue
			}
			if m.used[result.Code] {
				result.Code = ""
			}
			if result.Code != "" || len(result.QR) > 0 {
				if result.Code != "" {
					m.used[result.Code] = true
				}
				return result, folder, nil
			}
		}
	}
	if newest.Code != "" {
		return newest, newestFolder, nil
	}
	return mailVerification{}, "", nil
}

// latest is used by registration diagnostics: require a fresh server arrival
// timestamp and only return numeric codes, choosing the newest across folders.
func (m *mailboxReader) waitVerification(email string, latest bool) (mailVerification, error) {
	deadline := time.Now().Add(mailboxWaitTimeout)
	var stats mailboxScan
	report := func() {
		if m.onScan != nil {
			m.onScan(stats)
		}
	}
	for time.Now().Before(deadline) {
		if m.ctx.Err() != nil {
			return mailVerification{}, m.ctx.Err()
		}
		result, folder, err := m.scanVerification(email, latest, &stats)
		if err != nil {
			return mailVerification{}, err
		}
		report()
		if result.Code != "" || len(result.QR) > 0 {
			m.step("matched", folder)
			return result, nil
		}
		select {
		case <-m.ctx.Done():
			return mailVerification{}, m.ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
	return mailVerification{}, errMailboxWaitTimeout
}

// WaitVerificationPolling re-checks the mailbox on a 1s → 5s → 10s → 20s →
// 40s → 60s schedule. It keeps the connection open but re-reads the folders on
// every attempt, and only stops when a code arrives or the job context ends.
func (m *mailboxReader) WaitVerificationPolling(email string, onAttempt func(attempt int, delay time.Duration, stats mailboxScan)) (mailVerification, error) {
	var stats mailboxScan
	for attempt := 0; ; attempt++ {
		if err := m.ctx.Err(); err != nil {
			return mailVerification{}, err
		}
		result, folder, err := m.scanVerification(email, true, &stats)
		if err != nil {
			return mailVerification{}, err
		}
		if m.onScan != nil {
			m.onScan(stats)
		}
		if result.Code != "" {
			m.step("matched", folder)
			return result, nil
		}
		delay := verificationPollDelay(attempt)
		if onAttempt != nil {
			onAttempt(attempt+1, delay, stats)
		}
		select {
		case <-m.ctx.Done():
			return mailVerification{}, m.ctx.Err()
		case <-time.After(delay):
		}
	}
}
