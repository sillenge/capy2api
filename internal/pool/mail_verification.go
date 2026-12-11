package pool

import (
	"bytes"
	"encoding/base64"
	"html"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/http"
	"net/mail"
	"regexp"
	"strings"
	"time"

	"github.com/makiuchi-d/gozxing"
	qrreader "github.com/makiuchi-d/gozxing/multi/qrcode"
)

const maxVerificationMailSize = 256 << 10

var (
	verificationWords = regexp.MustCompile(`(?i)verif|confirm|sign.?up|register|sign.?in|log.?in|验证码|登录|注册|二维码|one.?time|security code`)
	contextualCode    = regexp.MustCompile(`(?i)(?:verification|sign.?in|log.?in|security|one.?time|验证码|登录)[^0-9\n]{0,60}([0-9]{6})(?:[^0-9]|$)`)
	sixDigits         = regexp.MustCompile(`^[0-9]{6}$`)
	mailDigits        = regexp.MustCompile(`\b[0-9]{6}\b`)
	mailHTML          = regexp.MustCompile(`(?is)<script\b[^>]*>.*?</script\s*>|<style\b[^>]*>.*?</style\s*>|<[^>]+>`)
)

type mailVerification struct {
	Code string
	QR   []byte // If present, an actual decoded PNG/JPEG QR image, never fetched remotely.
}

type verificationParts struct {
	text   []string
	images [][]byte
}

type verificationOutcome uint8

const (
	verificationMatched verificationOutcome = iota
	verificationUnreadable
	verificationRecipientMismatch
	verificationStale
	verificationUnrelated
	verificationNoCode
)

func inspectVerification(raw []byte, email string, since time.Time) (mailVerification, verificationOutcome) {
	if len(raw) == 0 || len(raw) > maxVerificationMailSize {
		return mailVerification{}, verificationUnreadable
	}
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return mailVerification{}, verificationUnreadable
	}
	if !verificationRecipient(msg.Header, email) {
		return mailVerification{}, verificationRecipientMismatch
	}
	if date, err := msg.Header.Date(); err == nil && (date.Before(since.Add(-30*time.Second)) || date.After(time.Now().Add(time.Minute))) {
		return mailVerification{}, verificationStale
	}
	body, err := io.ReadAll(io.LimitReader(msg.Body, maxVerificationMailSize))
	if err != nil {
		return mailVerification{}, verificationUnreadable
	}
	var parts verificationParts
	parts.collect(msg.Header.Get("Content-Type"), msg.Header.Get("Content-Transfer-Encoding"), body, 0)
	subject, _ := new(mime.WordDecoder).DecodeHeader(msg.Header.Get("Subject"))
	content := subject + "\n" + strings.Join(parts.text, "\n")
	if !strings.Contains(strings.ToLower(msg.Header.Get("From")+"\n"+content), "capy") || !verificationWords.MatchString(content) {
		return mailVerification{}, verificationUnrelated
	}
	var result mailVerification
	if match := contextualCode.FindStringSubmatch(content); len(match) > 1 {
		result.Code = match[1]
	} else {
		result.Code = uniqueMailCode(content)
	}
	var qrPayload string
	for _, data := range parts.images {
		code, ok := recognizeMailQR(data)
		if !ok {
			continue
		}
		// Multiple QR images are ambiguous. Don't guess which one to submit
		// or preview; a normal text code can still be used.
		if result.QR != nil {
			result.QR, qrPayload = nil, ""
			break
		}
		result.QR, qrPayload = data, code
	}
	if result.Code == "" && result.QR != nil && sixDigits.MatchString(qrPayload) {
		result.Code = qrPayload
	}
	if result.Code == "" && len(result.QR) == 0 {
		return result, verificationNoCode
	}
	return result, verificationMatched
}

func verificationRecipient(header mail.Header, email string) bool {
	for _, name := range []string{"To", "Cc", "X-Original-To", "X-Apple-Original-To", "Envelope-To", "X-Forwarded-To", "Delivered-To"} {
		for _, value := range header[name] {
			addrs, _ := mail.ParseAddressList(value)
			for _, addr := range addrs {
				if strings.EqualFold(addr.Address, email) {
					return true
				}
			}
		}
	}
	return false
}

func uniqueMailCode(text string) string {
	var code string
	for _, candidate := range mailDigits.FindAllString(text, -1) {
		if code != "" && code != candidate {
			return ""
		}
		code = candidate
	}
	return code
}

func (p *verificationParts) collect(contentType, encoding string, data []byte, depth int) {
	if depth > 8 {
		return
	}
	media, params, err := mime.ParseMediaType(contentType)
	if err != nil && contentType != "" {
		return
	}
	var body io.Reader = bytes.NewReader(data)
	switch strings.ToLower(strings.TrimSpace(encoding)) {
	case "base64":
		body = base64.NewDecoder(base64.StdEncoding, body)
	case "quoted-printable":
		body = quotedprintable.NewReader(body)
	}
	if strings.HasPrefix(media, "multipart/") {
		if params["boundary"] == "" {
			return
		}
		reader := multipart.NewReader(body, params["boundary"])
		for i := 0; i < 64; i++ {
			part, err := reader.NextRawPart()
			if err != nil {
				return
			}
			content, err := io.ReadAll(io.LimitReader(part, maxVerificationMailSize))
			if err == nil {
				p.collect(part.Header.Get("Content-Type"), part.Header.Get("Content-Transfer-Encoding"), content, depth+1)
			}
		}
		return
	}
	data, err = io.ReadAll(io.LimitReader(body, maxVerificationMailSize))
	if err != nil {
		return
	}
	switch media {
	case "text/plain", "":
		p.text = append(p.text, string(data))
	case "text/html":
		p.text = append(p.text, html.UnescapeString(mailHTML.ReplaceAllString(string(data), " ")))
	case "image/png", "image/jpeg", "application/octet-stream":
		if len(p.images) < 4 && mailQRType(data) != "" {
			p.images = append(p.images, data)
		}
	}
}

func mailQRType(data []byte) string {
	if len(data) == 0 || len(data) > maxVerificationMailSize {
		return ""
	}
	contentType := http.DetectContentType(data)
	if contentType == "image/png" || contentType == "image/jpeg" {
		return contentType
	}
	return ""
}

func recognizeMailQR(data []byte) (string, bool) {
	config, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || config.Width < 21 || config.Height < 21 || config.Width > 1024 || config.Height > 1024 {
		return "", false
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return "", false
	}
	binary, err := gozxing.NewBinaryBitmapFromImage(img)
	if err != nil {
		return "", false
	}
	codes, err := qrreader.NewQRCodeMultiReader().DecodeMultipleWithoutHint(binary)
	if err != nil || len(codes) == 0 {
		return "", false
	}
	if len(codes) != 1 {
		return "", true // Preview only; do not choose between codes in one image.
	}
	return strings.TrimSpace(codes[0].GetText()), true
}
