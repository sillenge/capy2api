package pool

import (
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"
)

func imapQuote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

func (m *mailboxReader) command(command string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || m.conn == nil {
		return nil, errors.New("邮箱连接已关闭")
	}
	tag := fmt.Sprintf("A%04d", time.Now().UnixNano()%10000)
	_ = m.conn.SetDeadline(time.Now().Add(25 * time.Second))
	if _, e := fmt.Fprintf(m.conn, "%s %s\r\n", tag, command); e != nil {
		return nil, e
	}
	var out strings.Builder
	for lines := 0; lines < 10000; lines++ {
		line, e := m.rd.ReadString('\n')
		if e != nil {
			return nil, e
		}
		if strings.HasPrefix(command, "AUTHENTICATE XOAUTH2 ") && strings.HasPrefix(line, "+") {
			// An OAuth failure can be returned as a SASL continuation. Reply
			// with the empty response required to finish the failed exchange.
			if _, e := fmt.Fprint(m.conn, "\r\n"); e != nil {
				return nil, e
			}
			continue
		}
		out.WriteString(line)
		if mt := imapLineLiteralRE.FindStringSubmatch(line); mt != nil {
			n, err := strconv.Atoi(mt[1])
			if err != nil || n > 1<<20 {
				return nil, errors.New("邮件响应超限")
			}
			b := make([]byte, n)
			if _, e = io.ReadFull(m.rd, b); e != nil {
				return nil, e
			}
			out.Write(b)
			tail, e := m.rd.ReadString('\n')
			if e != nil {
				return nil, e
			}
			out.WriteString(tail)
			continue
		}
		if strings.HasPrefix(line, tag+" ") {
			status, _, _ := strings.Cut(strings.TrimSpace(line[len(tag)+1:]), " ")
			if !strings.EqualFold(status, "OK") {
				return []byte(out.String()), errIMAPCommandRejected
			}
			return []byte(out.String()), nil
		}
	}
	return nil, errors.New("邮箱 IMAP 响应过多")
}

var imapLineLiteralRE = regexp.MustCompile(`\{(\d+)\}\r?\n$`)
var imapLiteralRE = regexp.MustCompile(`\{([0-9]+)\}\r?\n`)
var uidNextRE = regexp.MustCompile(`(?i)UIDNEXT\s+(\d+)`)
var uidValidityRE = regexp.MustCompile(`(?i)UIDVALIDITY\s+(\d+)`)
var uidRE = regexp.MustCompile(`(?i)\* SEARCH\s*([0-9 ]*)`)
var sizeRE = regexp.MustCompile(`(?i)RFC822.SIZE\s+(\d+)`)
var internalDateRE = regexp.MustCompile(`(?i)INTERNALDATE\s+"([^"]+)"`)

func imapFetchLiteral(raw []byte) []byte {
	return imapFetchLiteralLimit(raw, maxVerificationMailSize)
}

func imapFetchLiteralLimit(raw []byte, limit int) []byte {
	loc := imapLiteralRE.FindSubmatchIndex(raw)
	if loc == nil {
		return nil
	}
	n, err := strconv.Atoi(string(raw[loc[2]:loc[3]]))
	if err != nil || n > limit || loc[1]+n > len(raw) {
		return nil
	}
	return raw[loc[1] : loc[1]+n]
}
