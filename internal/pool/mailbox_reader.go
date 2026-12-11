package pool

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Mailbox access is read-only: use EXAMINE and BODY.PEEK, never mark mail as read.
type mailboxReader struct {
	ctx       context.Context
	cfg       *mailboxConfig
	onRefresh func(*mailboxConfig)
	onStep    func(stage, folder string)
	onScan    func(mailboxScan)
	proxies   *ProxyStore
	conn      net.Conn
	stopClose func() bool
	rd        *bufio.Reader
	mu        sync.Mutex
	baselines map[string]uint32
	validity  map[string]string
	since     time.Time
	used      map[string]bool
	closed    bool
}

func newMailboxReader(ctx context.Context, cfg *mailboxConfig, onRefresh func(*mailboxConfig)) *mailboxReader {
	return &mailboxReader{ctx: ctx, cfg: cfg, onRefresh: onRefresh, baselines: map[string]uint32{}, validity: map[string]string{}, used: map[string]bool{}}
}

func (m *mailboxReader) step(stage, folder string) {
	if m.onStep != nil {
		m.onStep(stage, folder)
	}
}

var errIMAPCommandRejected = errors.New("邮箱 IMAP 命令失败")

func (m *mailboxReader) Connect() error {
	m.step("tcp", "")
	d := net.Dialer{Timeout: 15 * time.Second}
	raw, e := d.DialContext(m.ctx, "tcp", net.JoinHostPort(m.cfg.Host, strconv.Itoa(m.cfg.Port)))
	if e != nil {
		return errors.New("无法连接 IMAP 服务器，请检查主机、端口及网络")
	}
	m.stopClose = context.AfterFunc(m.ctx, func() { _ = raw.Close() })
	m.step("tls", "")
	tc := tls.Client(raw, &tls.Config{ServerName: m.cfg.Host, MinVersion: tls.VersionTLS12})
	_ = raw.SetDeadline(time.Now().Add(15 * time.Second))
	if e = tc.HandshakeContext(m.ctx); e != nil {
		m.stopClose()
		raw.Close()
		return errors.New("邮箱 TLS 握手失败，请检查证书、服务器名称及端口")
	}
	m.conn = tc
	m.rd = bufio.NewReaderSize(tc, 64*1024)
	m.step("greeting", "")
	_ = tc.SetDeadline(time.Now().Add(20 * time.Second))
	g, e := m.rd.ReadString('\n')
	if e != nil || !strings.HasPrefix(strings.ToUpper(g), "* OK") {
		m.Close()
		return errors.New("邮箱未返回有效的 IMAP 问候，请确认端口提供 IMAP 服务")
	}
	if m.cfg.Auth == "oauth2" {
		client := &http.Client{Timeout: 20 * time.Second, Transport: newProxyPoolTransport(m.proxies)}
		if e = m.authenticateMicrosoft(client); e != nil {
			m.Close()
			return e
		}
	} else {
		m.step("auth", "")
		for _, user := range m.cfg.passwordUsers() {
			_, e = m.command("LOGIN " + imapQuote(user) + " " + imapQuote(m.cfg.Password))
			if !errors.Is(e, errIMAPCommandRejected) {
				break
			}
		}
		if e != nil {
			m.Close()
			return errors.New("IMAP 认证失败，请检查收信邮箱、授权码或 App 专用密码，以及 IMAP 是否开启")
		}
	}
	_ = tc.SetDeadline(time.Time{})
	return nil
}

func (m *mailboxReader) Close() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	c := m.conn
	m.mu.Unlock()
	if m.stopClose != nil {
		m.stopClose()
	}
	if c != nil {
		_ = c.SetDeadline(time.Now().Add(time.Second))
		_, _ = fmt.Fprint(c, "A9999 LOGOUT\r\n")
		_ = c.Close()
	}
}

func (m *mailboxReader) authenticateMicrosoft(client *http.Client) error {
	m.step("oauth", "")
	token, err := m.refreshMicrosoft(client)
	if err != nil {
		return err
	}
	m.step("auth", "")
	auth := base64.StdEncoding.EncodeToString([]byte("user=" + m.cfg.User + "\x01auth=Bearer " + token + "\x01\x01"))
	if _, err := m.command("AUTHENTICATE XOAUTH2 " + auth); err != nil {
		return errors.New("邮箱连接或认证失败，请检查 Microsoft IMAP 权限")
	}
	return nil
}

func (m *mailboxReader) refreshMicrosoft(client *http.Client) (string, error) {
	form := url.Values{"client_id": {m.cfg.ClientID}, "refresh_token": {m.cfg.RefreshToken}, "grant_type": {"refresh_token"}, "scope": {"https://outlook.office.com/IMAP.AccessAsUser.All offline_access"}}
	if m.cfg.ClientSecret != "" {
		form.Set("client_secret", m.cfg.ClientSecret)
	}
	endpoint := "https://login.microsoftonline.com/" + url.PathEscape(valueOr(m.cfg.Tenant, "common")) + "/oauth2/v2.0/token"
	req, e := http.NewRequestWithContext(m.ctx, "POST", endpoint, strings.NewReader(form.Encode()))
	if e != nil {
		return "", e
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, e := client.Do(req)
	if e != nil {
		return "", errors.New("Microsoft 邮箱授权刷新失败，请检查应用权限和 Refresh Token")
	}
	defer res.Body.Close()
	var result struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	if json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&result) != nil || res.StatusCode < 200 || res.StatusCode >= 300 || result.AccessToken == "" {
		return "", errors.New("Microsoft 邮箱授权刷新失败，请检查应用权限和 Refresh Token")
	}
	if result.RefreshToken != "" && result.RefreshToken != m.cfg.RefreshToken {
		m.cfg.RefreshToken = result.RefreshToken
		if m.onRefresh != nil {
			m.onRefresh(m.cfg)
		}
	}
	return result.AccessToken, nil
}
