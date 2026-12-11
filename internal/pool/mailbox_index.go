package pool

import (
	"bytes"
	"errors"
	"fmt"
	"mime"
	"net/mail"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

type mailboxIndex struct {
	Host     string        `json:"host"`
	Port     int           `json:"port"`
	User     string        `json:"user"`
	Messages []mailSummary `json:"messages"`
}

type mailSummary struct {
	Folder   string `json:"folder"`
	Validity string `json:"validity"`
	UID      string `json:"uid"`
	Subject  string `json:"subject"`
	From     string `json:"from"`
	Received int64  `json:"received"`
	Size     int64  `json:"size"`
	Seen     bool   `json:"seen"`
}

var existsRE = regexp.MustCompile(`(?im)^\* (\d+) EXISTS\b`)
var fetchStartRE = regexp.MustCompile(`(?i)^\* \d+ FETCH \(`)
var fetchUIDRE = regexp.MustCompile(`(?i)\bUID (\d+)`)
var seenRE = regexp.MustCompile(`(?i)FLAGS \([^)]*\\Seen\b`)

// Only request metadata and bounded From and Subject headers. Never fetch a
// message body or attachment when browsing the index.
func (m *mailboxReader) index() (*mailboxIndex, error) {
	idx := &mailboxIndex{m.cfg.Host, m.cfg.Port, m.cfg.User, []mailSummary{}}
	for _, folder := range m.cfg.Folders {
		m.step("folder", folder)
		out, err := m.command("EXAMINE " + imapQuote(folder))
		if err != nil {
			return nil, errors.New("邮箱收件目录无法打开")
		}
		exists, valid := existsRE.FindSubmatch(out), uidValidityRE.FindSubmatch(out)
		if exists == nil || valid == nil {
			return nil, errors.New("邮箱未返回邮件数量或目录标识")
		}
		if match := uidNextRE.FindSubmatch(out); match != nil {
			if n, err := strconv.ParseUint(string(match[1]), 10, 32); err == nil {
				m.baselines[folder], m.validity[folder] = uint32(n), string(valid[1])
			}
		}
		count, err := strconv.ParseUint(string(exists[1]), 10, 32)
		if err != nil {
			return nil, errors.New("邮件数量无效")
		}
		if count == 0 {
			continue
		}
		first := max(1, int64(count)-49)
		raw, err := m.command(fmt.Sprintf("FETCH %d:%d (UID FLAGS INTERNALDATE RFC822.SIZE BODY.PEEK[HEADER.FIELDS (FROM SUBJECT)]<0.4096>)", first, count))
		if err != nil {
			return nil, errors.New("无法读取邮件列表")
		}
		rows, err := parseMailIndex(raw, folder, string(valid[1]))
		if err != nil {
			return nil, err
		}
		idx.Messages = append(idx.Messages, rows...)
	}
	sort.SliceStable(idx.Messages, func(i, j int) bool { return idx.Messages[i].Received > idx.Messages[j].Received })
	return idx, nil
}

func parseMailIndex(raw []byte, folder, validity string) ([]mailSummary, error) {
	var rows []mailSummary
	malformed := errors.New("邮件列表响应不完整，请刷新重试")
	for len(raw) > 0 {
		end := bytes.IndexByte(raw, '\n')
		if end < 0 {
			return nil, malformed
		}
		line := raw[:end+1]
		raw = raw[end+1:]
		var from, subject string
		// Consume literals by byte length, including when UID follows the literal.
		if match := imapLineLiteralRE.FindSubmatch(line); match != nil {
			n, err := strconv.Atoi(string(match[1]))
			if err != nil || n > len(raw) {
				return nil, malformed
			}
			header := raw[:n]
			tail, next, ok := bytes.Cut(raw[n:], []byte("\n"))
			if !ok {
				return nil, malformed
			}
			raw = next
			line = bytes.Join([][]byte{line, tail}, []byte(" "))
			if msg, err := mail.ReadMessage(bytes.NewReader(header)); err == nil {
				decoder := mime.WordDecoder{CharsetReader: mailCharset}
				subject, _ = decoder.DecodeHeader(msg.Header.Get("Subject"))
				if addr, err := mail.ParseAddress(msg.Header.Get("From")); err == nil {
					from = addr.Address
				}
			}
		}
		if !fetchStartRE.Match(line) {
			continue
		}
		uid, size, date := fetchUIDRE.FindSubmatch(line), sizeRE.FindSubmatch(line), internalDateRE.FindSubmatch(line)
		if uid == nil || size == nil || date == nil {
			continue // unsolicited flag update
		}
		received, err := time.Parse("2-Jan-2006 15:04:05 -0700", strings.TrimSpace(string(date[1])))
		if err != nil {
			return nil, malformed
		}
		length, err := strconv.ParseInt(string(size[1]), 10, 64)
		if err != nil {
			return nil, malformed
		}
		rows = append(rows, mailSummary{Folder: folder, Validity: validity, UID: string(uid[1]), Subject: subject, From: from, Received: received.UnixMilli(), Size: length, Seen: seenRE.Match(line)})
	}
	if len(rows) == 0 {
		return nil, malformed
	}
	return rows, nil
}
