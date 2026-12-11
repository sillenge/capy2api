package pool

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
)

type Account struct {
	ID             string   `json:"id"`
	Name           string   `json:"name,omitempty"`
	Email          string   `json:"email,omitempty"`
	CreatedAt      string   `json:"createdAt,omitempty"`
	Groups         []string `json:"groups"`
	Enabled        bool     `json:"enabled"`
	MaxConcurrency int      `json:"maxConcurrency"`
	Priority       int      `json:"priority"`
	Revision       int64    `json:"revision"`
	LoginStatus    string   `json:"loginStatus,omitempty"`
	LoginError     string   `json:"loginError,omitempty"`
}
type Key struct {
	ID             string `json:"id"`
	Name           string `json:"name,omitempty"`
	CreatedAt      string `json:"createdAt,omitempty"`
	Prefix         string `json:"prefix,omitempty"`
	SealedSecret   string `json:"sealedSecret,omitempty"`
	Hash           string `json:"hash"`
	Enabled        bool   `json:"enabled"`
	AccountID      string `json:"accountId"`
	Group          string `json:"group"`
	MaxConcurrency int    `json:"maxConcurrency"`
	RPM            int    `json:"rpm"`
}

const defaultHeartbeatInterval = 60

type Pool struct {
	DeveloperMode            bool      `json:"developerMode,omitempty"`
	HeartbeatIntervalSeconds int       `json:"heartbeatIntervalSeconds,omitempty"`
	Version                  int       `json:"version"`
	Accounts                 []Account `json:"accounts"`
	Keys                     []Key     `json:"keys"`
	keysByHash               map[string]Key
}

var validID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,47}$`)
var validHash = regexp.MustCompile(`^[a-f0-9]{64}$`)

func decodePool(data []byte) (*Pool, error) {
	p := Pool{HeartbeatIntervalSeconds: defaultHeartbeatInterval}
	if err := json.Unmarshal(data, &p); err != nil {
		return nil, err
	}
	if p.Version != 1 || p.Accounts == nil || p.Keys == nil {
		return nil, errors.New("号池配置格式错误")
	}
	// Preserve validation of required fields in existing version-1 files.
	var fields struct {
		HeartbeatInterval json.RawMessage `json:"heartbeatIntervalSeconds"`
		Accounts          []map[string]json.RawMessage
		Keys              []map[string]json.RawMessage
	}
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, err
	}
	if p.HeartbeatIntervalSeconds < 1 || p.HeartbeatIntervalSeconds > 86400 || string(fields.HeartbeatInterval) == "null" {
		return nil, errors.New("心跳间隔须为 1–86400 秒的整数")
	}
	ids := map[string]bool{}
	for i, a := range p.Accounts {
		if !validID.MatchString(a.ID) || ids[a.ID] || len(a.Groups) == 0 || a.MaxConcurrency < 1 || a.Revision < 0 || (fields.Accounts[i]["revision"] != nil && !present(fields.Accounts[i], "revision")) || !present(fields.Accounts[i], "enabled", "priority") {
			return nil, errors.New("账号调度配置错误")
		}
		ids[a.ID] = true
		for _, g := range a.Groups {
			if !validID.MatchString(g) {
				return nil, errors.New("账号分组格式错误")
			}
		}
	}
	keyIDs := map[string]bool{}
	p.keysByHash = map[string]Key{}
	for i, k := range p.Keys {
		if !validID.MatchString(k.ID) || keyIDs[k.ID] || !validHash.MatchString(k.Hash) || k.MaxConcurrency < 1 || k.RPM < 1 || !present(fields.Keys[i], "enabled") {
			return nil, errors.New("密钥配置错误")
		}
		if k.AccountID != "" {
			if !ids[k.AccountID] {
				return nil, errors.New("密钥绑定的账号不存在")
			}
		} else if !validID.MatchString(k.Group) {
			return nil, errors.New("密钥分组格式错误")
		}
		keyIDs[k.ID] = true
		if k.Enabled {
			if _, exists := p.keysByHash[k.Hash]; !exists {
				p.keysByHash[k.Hash] = k
			}
		}
	}
	return &p, nil
}
func present(fields map[string]json.RawMessage, names ...string) bool {
	for _, name := range names {
		if len(fields[name]) == 0 || string(fields[name]) == "null" {
			return false
		}
	}
	return true
}
func (p *Pool) authenticate(secret string) (Key, bool) {
	if secret == "" || len(secret) > 512 {
		return Key{}, false
	}
	k, ok := p.keysByHash[hashSecret(secret)]
	return k, ok
}
func permits(k Key, a Account) bool {
	if k.AccountID != "" {
		return k.AccountID == a.ID
	}
	for _, g := range a.Groups {
		if g == k.Group {
			return true
		}
	}
	return false
}

type Store struct {
	db    *stateDB
	cache documentCache[*Pool]
}

func (s *Store) Load() (*Pool, error) {
	return s.cache.load(s.db, poolDoc, decodePool)
}

// Edit reloads state inside a write transaction and preserves unknown v1 fields.
func (s *Store) Edit(edit func(*Pool) error) error {
	return s.editTx(func(p *Pool, _ *sql.Tx) error { return edit(p) })
}

func (s *Store) editTx(edit func(*Pool, *sql.Tx) error) error {
	return s.db.write(func(tx *sql.Tx) error {
		data, _, err := stateDocument(tx, "", poolDoc)
		if err != nil {
			return err
		}
		p, err := decodePool(data)
		if err != nil {
			return err
		}
		if err := edit(p, tx); err != nil {
			return err
		}
		var doc map[string]json.RawMessage
		if err := json.Unmarshal(data, &doc); err != nil {
			return err
		}
		if doc["accounts"], err = mergeRecords(doc["accounts"], p.Accounts, "loginStatus", "loginError"); err != nil {
			return err
		}
		if doc["keys"], err = mergeRecords(doc["keys"], p.Keys); err != nil {
			return err
		}
		doc["heartbeatIntervalSeconds"], _ = json.Marshal(p.HeartbeatIntervalSeconds)
		doc["developerMode"], _ = json.Marshal(p.DeveloperMode)
		next, err := json.Marshal(doc)
		if err != nil {
			return err
		}
		if bytes.Equal(data, next) {
			return nil
		}
		if _, err := decodePool(next); err != nil {
			return err
		}
		return putStateJSON(tx, "", poolDoc, next)
	})
}

func mergeRecords(old json.RawMessage, current any, ownedOptional ...string) (json.RawMessage, error) {
	var previous []map[string]json.RawMessage
	if err := json.Unmarshal(old, &previous); err != nil {
		return nil, err
	}
	byID := make(map[string]map[string]json.RawMessage, len(previous))
	for _, row := range previous {
		var id string
		_ = json.Unmarshal(row["id"], &id)
		byID[id] = row
	}
	data, err := json.Marshal(current)
	if err != nil {
		return nil, err
	}
	var records []map[string]json.RawMessage
	if err := json.Unmarshal(data, &records); err != nil {
		return nil, err
	}
	for _, row := range records {
		var id string
		_ = json.Unmarshal(row["id"], &id)
		// An omitted field owned by Go was cleared, not an unknown field
		// to carry forward (for example after a successful re-login).
		for _, key := range ownedOptional {
			delete(byID[id], key)
		}
		for key, value := range byID[id] {
			if _, exists := row[key]; !exists {
				row[key] = value
			}
		}
		// Shared keys historically have a null rather than an empty account ID.
		if string(row["accountId"]) == `""` {
			row["accountId"] = json.RawMessage("null")
		}
	}
	return json.Marshal(records)
}
