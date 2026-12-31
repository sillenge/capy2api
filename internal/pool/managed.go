package pool

import (
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"sync"

	gwpool "capy-proxy/internal/gateway/pool"
	gw "capy-proxy/internal/gateway/server"
	"capy-proxy/internal/gateway/store"
)

// Keep SQLite authoritative. Publish after a committed edit (including the
// asynchronous login commit), never by exporting cookies or keys to JSON.
func (r *runtime) attachGateway() error {
	s := r.engine.Store
	var mu sync.Mutex
	s.afterCommit = func() error {
		mu.Lock()
		defer mu.Unlock()
		accounts, keys, err := s.managedSnapshot()
		// Fail closed on a broken snapshot, notably after a key revocation.
		r.gateway.SyncManaged(accounts, keys)
		return err
	}
	r.gateway.SetManagedUsage(func(u gw.ManagedUsage) {
		ev := u.Event
		row := requestRecord{RequestID: ev.RequestID, At: ev.Time, KeyID: u.KeyID, KeyName: ev.KeyName, AccountID: u.AccountID, AccountName: u.AccountName, Model: ev.Model, Status: ev.Status, DurationMS: ev.DurationMs, AccountAttempts: ev.Attempts, FailureReason: ev.ErrorCode}
		if !ev.OK && row.Status < 400 {
			row.Status = 502
		}
		if ev.TTFTMs > 0 {
			row.FirstTokenMS = &ev.TTFTMs
		}
		if u.Usage != nil {
			row.InputTokens = &u.Usage.InputTokens
			row.OutputTokens = &u.Usage.OutputTokens
			row.CachedInputTokens = &u.Usage.CacheReadTokens
		}
		if err := s.db.appendUsage(row); err != nil {
			log.Print("写入后台用量失败")
		}
	})
	return s.afterCommit()
}

func (s *Store) managedSnapshot() ([]gwpool.ManagedAccount, []gw.ManagedKey, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()
	data, _, err := stateDocument(tx, "", poolDoc)
	if err != nil {
		return nil, nil, err
	}
	p, err := decodePool(data)
	if err != nil {
		return nil, nil, err
	}
	accounts := make([]gwpool.ManagedAccount, 0, len(p.Accounts))
	seen := map[string]bool{}
	for _, a := range p.Accounts {
		if !a.Enabled {
			continue
		}
		auth, device, _, err := loadCredentials(tx, a.ID)
		if errors.Is(err, sql.ErrNoRows) || errors.Is(err, errInvalidCredentials) {
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		client, _ := auth.Jar["__client"].(string)
		org := valueOr(auth.OrgID, device.OrgID)
		var uid string
		_ = json.Unmarshal(auth.Extra["userId"], &uid)
		if uid == "" {
			uid, _ = jwtClaimsMap(auth.Jwt)["sub"].(string)
		}
		if uid == "" || seen[uid] || org == "" || client == "" {
			continue
		}
		seen[uid] = true
		acc := &store.Account{UID: uid, Name: valueOr(a.Name, a.ID), Email: auth.Email, SessionID: auth.SessionID, ClientJWT: client, OrgIDs: []string{org}, DeviceID: device.ID, DeviceToken: device.Token, Enabled: true}
		accounts = append(accounts, gwpool.ManagedAccount{Account: acc, ID: a.ID, Group: a.Groups[0], MaxConcurrency: a.MaxConcurrency, Revision: a.Revision})
	}
	keys := make([]gw.ManagedKey, 0, len(p.Keys))
	for _, k := range p.keysByHash {
		key := gw.ManagedKey{Models: k.Models, ID: k.ID, Name: valueOr(k.Name, k.ID), RPM: k.RPM, MaxConcurrent: k.MaxConcurrency, Access: gwpool.Access{AccountID: k.AccountID, Group: k.Group}}
		if _, err := hex.Decode(key.Hash[:], []byte(k.Hash)); err != nil {
			return nil, nil, err
		}
		keys = append(keys, key)
	}
	return accounts, keys, nil
}
