package pool

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"

	"capy-proxy/internal/server"
)

// Only a successful, explicitly remembered inbox read can create a grant.
// The browser cannot change the server, login or folders of a saved grant.
type inboxGrant struct {
	ctx    context.Context
	revoke context.CancelFunc
	cfg    mailboxConfig
	cursor map[string]folderCursor
}

type folderCursor struct {
	validity string
	next     uint32
}

type inboxProfile struct {
	ID       string   `json:"inboxId"`
	User     string   `json:"user"`
	Host     string   `json:"host"`
	Port     int      `json:"port"`
	Provider string   `json:"provider"`
	Auth     string   `json:"auth"`
	Folders  []string `json:"folders"`
	ClientID string   `json:"clientId,omitempty"`
	Tenant   string   `json:"tenant,omitempty"`
}

func (s session) revokeInboxes() {
	for _, g := range s.inboxes {
		g.revoke()
	}
}

func (a *admin) listInboxes(w http.ResponseWriter, r *http.Request) error {
	id := adminSessionID(r)
	a.mu.Lock()
	profiles := []inboxProfile{}
	for key, g := range a.sessions[id].inboxes {
		c := g.cfg
		profiles = append(profiles, inboxProfile{key, c.User, c.Host, c.Port, c.Provider, c.Auth, c.Folders, c.ClientID, c.Tenant})
	}
	a.mu.Unlock()
	sort.Slice(profiles, func(i, j int) bool { return profiles[i].User < profiles[j].User })
	server.JSON(w, http.StatusOK, profiles)
	return nil
}

func (a *admin) forgetInbox(w http.ResponseWriter, r *http.Request) error {
	a.revokeInboxes(adminSessionID(r), []string{r.PathValue("id")})
	writeOK(w)
	return nil
}

func (a *admin) revokeInboxes(id string, keys []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	grants := a.sessions[id].inboxes
	for _, key := range keys {
		if g := grants[key]; g != nil {
			delete(grants, key)
			g.revoke()
		}
	}
}

func (a *admin) rememberInbox(id string, cfg mailboxConfig, cursor map[string]folderCursor) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	s, ok := a.sessions[id]
	if !ok || !time.Now().Before(s.Expires) {
		return "", errors.New("管理会话已失效")
	}
	if s.inboxes == nil {
		s.inboxes = make(map[string]*inboxGrant)
		a.sessions[id] = s
	}
	for key, g := range s.inboxes {
		if strings.EqualFold(cfg.User, g.cfg.User) && strings.EqualFold(cfg.Host, g.cfg.Host) && cfg.Port == g.cfg.Port {
			g.revoke()
			delete(s.inboxes, key)
		}
	}
	if len(s.inboxes) >= 50 {
		return "", errors.New("当前会话最多记住 50 个邮箱，请先移出不再使用的邮箱")
	}
	key := randomHex(16)
	ctx, revoke := context.WithDeadline(context.Background(), s.Expires)
	s.inboxes[key] = &inboxGrant{ctx: ctx, revoke: revoke, cfg: cfg, cursor: cursor}
	return key, nil
}

// Each request works on a private copy. Revocation also interrupts active reads.
func (a *admin) inboxSnapshot(id, key string) (*inboxGrant, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	g := a.sessions[id].inboxes[key]
	if g == nil || g.ctx.Err() != nil {
		return nil, reject(409, "邮箱授权已失效，请重新授权")
	}
	copy := *g
	return &copy, nil
}

// Compare only IMAP folder markers, never search for messages or read headers,
// bodies, verification codes or attachments in a notification request.
func (m *mailboxReader) waitForArrival(cursor map[string]folderCursor) error {
	for {
		if err := m.Prime(); err != nil {
			return err
		}
		for _, folder := range m.cfg.Folders {
			old := cursor[folder]
			if old.next == 0 || old.validity != m.validity[folder] || m.baselines[folder] < old.next {
				return errors.New("请先刷新收件箱，再检查新邮件")
			}
			if m.baselines[folder] > old.next {
				return nil
			}
		}
		select {
		case <-m.ctx.Done():
			return m.ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}
}

// trackMailboxRefresh persists rotated tokens and updates the still-current grant.
// Its error is only read by the goroutine that owns reader.
func (a *admin) trackMailboxRefresh(reader *mailboxReader, sid, inboxID string) *error {
	cfg := reader.cfg
	var err error
	if cfg.tokenDoc != "" || inboxID != "" {
		previous := cfg.RefreshToken
		reader.onRefresh = func(updated *mailboxConfig) {
			if cfg.tokenDoc != "" {
				err = a.db.rotateMailboxToken(cfg.tokenDoc, previous, updated.RefreshToken)
			}
			if inboxID != "" {
				a.mu.Lock()
				defer a.mu.Unlock()
				if g := a.sessions[sid].inboxes[inboxID]; g != nil && g.cfg.RefreshToken == previous {
					g.cfg.RefreshToken = updated.RefreshToken
				}
			}
		}
	}
	return &err
}
