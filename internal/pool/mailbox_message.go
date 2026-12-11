package pool

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"html"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"net/textproto"
	"strings"

	"golang.org/x/text/encoding/htmlindex"
	"golang.org/x/text/transform"
)

const messageLimit = 1 << 20

type messageRef struct {
	Folder   string `json:"folder"`
	Validity string `json:"validity"`
	UID      uint32 `json:"uid"`
}

type messageView struct {
	Subject string `json:"subject"`
	Text    string `json:"text"`
}

func (m *mailboxReader) message(ref messageRef) (*messageView, error) {
	// Folder membership and nonzero UID are validated before connecting.
	out, err := m.command("EXAMINE " + imapQuote(ref.Folder))
	if err != nil {
		return nil, errors.New("无法打开邮件文件夹")
	}
	validity := uidValidityRE.FindSubmatch(out)
	if validity == nil || string(validity[1]) != ref.Validity {
		return nil, errors.New("文件夹已变更，请刷新邮件列表")
	}
	raw, err := m.command(fmt.Sprintf("UID FETCH %d (UID BODY.PEEK[]<0.%d>)", ref.UID, messageLimit))
	if err != nil {
		return nil, errors.New("无法读取邮件，请刷新列表后重试")
	}
	data := imapFetchLiteralLimit(raw, messageLimit)
	if len(data) == 0 {
		return nil, errors.New("邮件已移动或无法读取，请刷新列表")
	}
	return decodeMessage(data)
}

func mailCharset(name string, src io.Reader) (io.Reader, error) {
	enc, err := htmlindex.Get(name)
	if err != nil || enc == nil {
		return src, err
	}
	return transform.NewReader(src, enc.NewDecoder()), nil
}

func decodeMessage(raw []byte) (*messageView, error) {
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return nil, errors.New("邮件格式无法解析")
	}
	decoder := mime.WordDecoder{CharsetReader: mailCharset}
	subject, err := decoder.DecodeHeader(msg.Header.Get("Subject"))
	if err != nil {
		subject = msg.Header.Get("Subject")
	}
	budget := 100
	text, _ := inlineMailText(textproto.MIMEHeader(msg.Header), msg.Body, 0, &budget)
	return &messageView{Subject: subject, Text: text}, nil
}

// Only display inline text. Prefer plain text to an HTML alternative and
// never return active markup, embedded images or links as rendered HTML.
func inlineMailText(h textproto.MIMEHeader, body io.Reader, depth int, budget *int) (string, bool) {
	if depth > 8 || *budget <= 0 {
		return "", false
	}
	*budget--
	media, params, _ := mime.ParseMediaType(h.Get("Content-Type"))
	disp, opts, _ := mime.ParseMediaType(h.Get("Content-Disposition"))
	if disp == "attachment" || opts["filename"] != "" || params["name"] != "" {
		return "", false
	}
	if strings.HasPrefix(media, "multipart/") {
		parts := multipart.NewReader(body, params["boundary"])
		var fallback string
		for *budget > 0 {
			part, err := parts.NextRawPart()
			if err != nil {
				break
			}
			text, plain := inlineMailText(part.Header, part, depth+1, budget)
			if text != "" && plain {
				return text, true
			}
			if fallback == "" {
				fallback = text
			}
		}
		return fallback, false
	}
	if media != "" && media != "text/plain" && media != "text/html" {
		return "", false
	}
	switch strings.ToLower(strings.TrimSpace(h.Get("Content-Transfer-Encoding"))) {
	case "base64":
		body = base64.NewDecoder(base64.StdEncoding, body)
	case "quoted-printable":
		body = quotedprintable.NewReader(body)
	}
	if charset := params["charset"]; charset != "" {
		if converted, err := mailCharset(charset, body); err == nil {
			body = converted
		}
	}
	data, err := io.ReadAll(io.LimitReader(body, messageLimit))
	if err != nil {
		return "", false
	}
	text := string(data)
	if media == "text/html" {
		text = html.UnescapeString(mailHTML.ReplaceAllString(text, " "))
	}
	return strings.TrimSpace(text), media != "text/html"
}
