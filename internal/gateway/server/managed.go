package server

import (
	"context"
	"encoding/hex"
	"time"

	"capy-proxy/internal/gateway/config"
	"capy-proxy/internal/gateway/pool"
	"capy-proxy/internal/gateway/reqlog"
	"capy-proxy/internal/gateway/upstream"
)

// ManagedKey carries a digest only; neither config.json nor the panel receives
// the secrets issued through the password-protected admin.
type ManagedKey struct {
	Models             []string
	ID, Name           string
	Hash               [32]byte
	RPM, MaxConcurrent int
	Access             pool.Access
}

type ManagedUsage struct {
	KeyID, AccountID, AccountName string
	Event                         reqlog.Event
	Usage                         *upstream.Usage
}

func (s *Server) SetManagedUsage(f func(ManagedUsage)) { s.managedUsage = f }
func (s *Server) DeviceTunnelEnabled() bool            { return s.cfg.DeviceTunnel.Enabled }
func (s *Server) ManagedStatus() []pool.Snapshot       { return s.pool.Snap() }

func (s *Server) SyncManaged(accounts []pool.ManagedAccount, keys []ManagedKey) {
	g := s.keys
	g.mu.Lock()
	next := make(map[[32]byte]*keyIdentity, len(keys))
	for i := range keys {
		k := keys[i]
		spec := config.APIKeySpec{Name: k.Name, RPM: k.RPM, MaxConcurrent: k.MaxConcurrent}
		state := &keyState{spec: spec}
		if old := g.managed[k.Hash]; old != nil {
			state = old.state
			state.mu.Lock()
			state.spec = spec
			state.mu.Unlock()
		}
		next[k.Hash] = &keyIdentity{models: toModelSet(k.Models), name: k.Name, scope: "admin:" + hex.EncodeToString(k.Hash[:16]) + ":" + k.Access.Group + ":" + k.Access.AccountID, state: state, managed: &k}
	}
	removed, added := s.pool.SyncManaged(accounts)
	g.managed = next
	g.mu.Unlock()
	for _, a := range removed {
		if s.tunnels != nil {
			s.tunnels.StopOne(a.UID)
		}
		s.auth.Invalidate(a.UID)
		s.rtMu.Lock()
		h := s.rtHubs[a.UID]
		delete(s.rtHubs, a.UID)
		s.rtMu.Unlock()
		if h != nil {
			h.Close()
		}
		s.models.mu.Lock()
		delete(s.models.per, a.UID)
		s.models.mu.Unlock()
	}
	for _, a := range added {
		if s.tunnels != nil {
			s.tunnels.Ensure(a)
		}
	}
}

// ProbeManaged uses the same token exchange and API base as inference.
func (s *Server) ProbeManaged(ctx context.Context, id string) bool {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	for _, a := range s.pool.Accounts() {
		e := s.pool.Get(a.UID)
		if e == nil || e.ManagedID() != id {
			continue
		}
		jwt, err := s.auth.SessionJWT(ctx, a.UID, a.SessionID, a.ClientJWT)
		if err != nil {
			return false
		}
		_, err = s.client.GetMe(ctx, jwt)
		return err == nil
	}
	return false
}
