package pool

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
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
	Models         []string `json:"models,omitempty"`
	ID             string   `json:"id"`
	Name           string   `json:"name,omitempty"`
	CreatedAt      string   `json:"createdAt,omitempty"`
	Prefix         string   `json:"prefix,omitempty"`
	SealedSecret   string   `json:"sealedSecret,omitempty"`
	Hash           string   `json:"hash"`
	Enabled        bool     `json:"enabled"`
	AccountID      string   `json:"accountId"`
	Group          string   `json:"group"`
	MaxConcurrency int      `json:"maxConcurrency"`
	RPM            int      `json:"rpm"`
}

const defaultHeartbeatInterval = 1800
const defaultLoginConcurrency = 5
const defaultRegistrationConcurrency = 1
const maxPoolConcurrency = 16

type Pool struct {
	MinColdAccounts          int       `json:"minColdAccounts,omitempty"`
	MaxColdAccounts          int       `json:"maxColdAccounts,omitempty"`
	ColdIdleMinutes          int       `json:"coldIdleMinutes,omitempty"`
	MinWarmAccounts          int       `json:"minWarmAccounts,omitempty"`
	MaxWarmAccounts          int       `json:"maxWarmAccounts,omitempty"`
	DeveloperMode            bool      `json:"developerMode,omitempty"`
	HeartbeatIntervalSeconds int       `json:"heartbeatIntervalSeconds,omitempty"`
	LoginConcurrency         int       `json:"loginConcurrency,omitempty"`
	RegistrationConcurrency  int       `json:"registrationConcurrency,omitempty"`
	AccountGroups            []string  `json:"accountGroups,omitempty"`
	DefaultGroup             string    `json:"defaultGroup,omitempty"`
	Version                  int       `json:"version"`
	Accounts                 []Account `json:"accounts"`
	Keys                     []Key     `json:"keys"`
	keysByHash               map[string]Key
	routes                   *routingTable
}

var validID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,47}$`)
var validHash = regexp.MustCompile(`^[a-f0-9]{64}$`)

func decodePool(data []byte) (*Pool, error) {
	p := Pool{
		MinWarmAccounts: 10, MaxWarmAccounts: 30,
		MinColdAccounts: 2, MaxColdAccounts: 10, ColdIdleMinutes: 30,
		HeartbeatIntervalSeconds: defaultHeartbeatInterval, LoginConcurrency: defaultLoginConcurrency,
		RegistrationConcurrency: defaultRegistrationConcurrency, DefaultGroup: "default",
	}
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
	if !p.validColdLimits() {
		return nil, errors.New(coldLimitsError)
	}
	if !p.validWarmLimits() {
		return nil, errors.New("热池上下限须满足 1 ≤ 下限 ≤ 上限")
	}
	if p.LoginConcurrency == 0 {
		p.LoginConcurrency = defaultLoginConcurrency
	}
	if p.RegistrationConcurrency == 0 {
		p.RegistrationConcurrency = defaultRegistrationConcurrency
	}
	if p.LoginConcurrency < 1 || p.RegistrationConcurrency < 1 {
		return nil, errors.New("池并发数须为 1–16 的整数")
	}
	// Older versions allowed up to 100 threads; clamp them to the current cap.
	if p.LoginConcurrency > maxPoolConcurrency {
		p.LoginConcurrency = maxPoolConcurrency
	}
	if p.RegistrationConcurrency > maxPoolConcurrency {
		p.RegistrationConcurrency = maxPoolConcurrency
	}
	if err := p.normalizeGroups(); err != nil {
		return nil, err
	}
	ids := map[string]bool{}
	for i, a := range p.Accounts {
		if !validID.MatchString(a.ID) || ids[a.ID] || len(a.Groups) != 1 || a.MaxConcurrency < 1 || a.Revision < 0 || (fields.Accounts[i]["revision"] != nil && !present(fields.Accounts[i], "revision")) || !present(fields.Accounts[i], "enabled", "priority") {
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
		} else if !validID.MatchString(k.Group) || !slices.Contains(p.AccountGroups, k.Group) {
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

// normalizeGroups migrates legacy multi-group accounts to exactly one group,
// keeps keys inside a valid group and moves ungrouped rows to the default.
func (p *Pool) normalizeGroups() error {
	add := func(groups *[]string, seen map[string]bool, group string) {
		if validID.MatchString(group) && !seen[group] {
			seen[group] = true
			*groups = append(*groups, group)
		}
	}
	if !validID.MatchString(p.DefaultGroup) {
		p.DefaultGroup = "default"
	}
	groups := make([]string, 0, len(p.AccountGroups)+2)
	seen := map[string]bool{}
	add(&groups, seen, p.DefaultGroup)
	for _, group := range p.AccountGroups {
		add(&groups, seen, group)
	}
	accountGroup := make(map[string]string, len(p.Accounts))
	for i := range p.Accounts {
		group := ""
		for _, candidate := range p.Accounts[i].Groups {
			if !validID.MatchString(candidate) {
				continue
			}
			// Keep legacy groups visible even after collapsing the account.
			add(&groups, seen, candidate)
			if group == "" {
				group = candidate
			}
		}
		if group == "" {
			group = p.DefaultGroup
		}
		p.Accounts[i].Groups = []string{group}
		accountGroup[p.Accounts[i].ID] = group
		add(&groups, seen, group)
	}
	for i := range p.Keys {
		if p.Keys[i].AccountID != "" {
			if group, ok := accountGroup[p.Keys[i].AccountID]; ok {
				p.Keys[i].Group = group
			}
		}
		if !validID.MatchString(p.Keys[i].Group) {
			p.Keys[i].Group = p.DefaultGroup
		}
		add(&groups, seen, p.Keys[i].Group)
	}
	if len(groups) > 100 {
		return errors.New("账号分组最多 100 个")
	}
	p.AccountGroups = groups
	return nil
}

func (p *Pool) hasGroup(group string) bool {
	for _, candidate := range p.AccountGroups {
		if candidate == group {
			return true
		}
	}
	return false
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

const coldLimitsError = "冷池须满足 0 ≤ 补充下限 < 上限，待命超时须为 1–10080 分钟"

func (p *Pool) validColdLimits() bool {
	return p.MinColdAccounts >= 0 && p.MinColdAccounts < p.MaxColdAccounts && p.ColdIdleMinutes >= 1 && p.ColdIdleMinutes <= 10080
}

func (p *Pool) validWarmLimits() bool {
	return p.MinWarmAccounts >= 1 && p.MinWarmAccounts <= p.MaxWarmAccounts
}

func permits(k Key, a Account) bool {
	if k.AccountID != "" {
		return k.AccountID == a.ID && slices.Contains(a.Groups, k.Group)
	}
	return slices.Contains(a.Groups, k.Group)
}

type Store struct {
	afterCommit func() error
	db          *stateDB
	cache       documentCache[*Pool]
}

func (s *Store) Load() (*Pool, error) {
	return s.cache.load(s.db, poolDoc, func(data []byte) (*Pool, error) {
		p, err := decodePool(data)
		if err == nil {
			p.routes = p.routing()
		}
		return p, err
	})
}

// Edit reloads state inside a write transaction and preserves unknown v1 fields.
func (s *Store) Edit(edit func(*Pool) error) error {
	return s.editTx(func(p *Pool, _ *sql.Tx) error { return edit(p) })
}

func (s *Store) editTx(edit func(*Pool, *sql.Tx) error) error {
	err := s.db.write(func(tx *sql.Tx) error {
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
		if doc["keys"], err = mergeRecords(doc["keys"], p.Keys, "models"); err != nil {
			return err
		}
		doc["heartbeatIntervalSeconds"], _ = json.Marshal(p.HeartbeatIntervalSeconds)
		doc["minColdAccounts"], _ = json.Marshal(p.MinColdAccounts)
		doc["maxColdAccounts"], _ = json.Marshal(p.MaxColdAccounts)
		doc["coldIdleMinutes"], _ = json.Marshal(p.ColdIdleMinutes)
		doc["minWarmAccounts"], _ = json.Marshal(p.MinWarmAccounts)
		doc["maxWarmAccounts"], _ = json.Marshal(p.MaxWarmAccounts)
		doc["developerMode"], _ = json.Marshal(p.DeveloperMode)
		doc["loginConcurrency"], _ = json.Marshal(p.LoginConcurrency)
		doc["registrationConcurrency"], _ = json.Marshal(p.RegistrationConcurrency)
		doc["accountGroups"], _ = json.Marshal(p.AccountGroups)
		doc["defaultGroup"], _ = json.Marshal(p.DefaultGroup)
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
	if err == nil && s.afterCommit != nil {
		return s.afterCommit()
	}
	return err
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
