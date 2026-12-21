package pool

import (
	"net/http"
	"slices"
	"strings"

	"capy-proxy/internal/server"
)

// accountGroupList validates a user-supplied group list and returns the
// trimmed, de-duplicated names.
func accountGroupList(groups []string) ([]string, error) {
	if len(groups) < 1 || len(groups) > 100 {
		return nil, reject(400, "账号分组须为 1 至 100 个")
	}
	cleaned := make([]string, 0, len(groups))
	for _, group := range groups {
		name := strings.TrimSpace(group)
		if !validID.MatchString(name) {
			return nil, reject(400, "分组名称只能包含字母、数字、下划线和短横线，且以字母或数字开头")
		}
		if slices.Contains(cleaned, name) {
			return nil, reject(400, "分组名称不能重复")
		}
		cleaned = append(cleaned, name)
	}
	return cleaned, nil
}

func (a *admin) updateAccountGroups(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Groups       []string
		DefaultGroup string
	}
	if err := readInput(w, r, inputLimit, &in); err != nil {
		return err
	}
	groups, err := accountGroupList(in.Groups)
	if err != nil {
		return err
	}
	defaultGroup := strings.TrimSpace(in.DefaultGroup)
	if defaultGroup == "" {
		defaultGroup = groups[0]
	}
	if !slices.Contains(groups, defaultGroup) {
		return reject(400, "默认分组必须存在于分组列表中")
	}
	err = a.engine.Store.Edit(func(p *Pool) error {
		p.AccountGroups = groups
		p.DefaultGroup = defaultGroup
		for i := range p.Accounts {
			if !slices.Contains(groups, p.Accounts[i].Groups[0]) {
				p.Accounts[i].Groups = []string{defaultGroup}
			}
		}
		for i := range p.Keys {
			if p.Keys[i].AccountID != "" {
				if account, err := accountRecord(p, p.Keys[i].AccountID); err == nil {
					p.Keys[i].Group = account.Groups[0]
				}
				continue
			}
			if !slices.Contains(groups, p.Keys[i].Group) {
				p.Keys[i].Group = defaultGroup
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	server.JSON(w, http.StatusOK, map[string]any{"groups": groups, "defaultGroup": defaultGroup})
	return nil
}

// moveAccounts moves selected accounts (and their bound keys) into one group.
func (a *admin) moveAccounts(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		IDs   []string
		Group string
	}
	if err := readInput(w, r, inputLimit, &in); err != nil {
		return err
	}
	group := strings.TrimSpace(in.Group)
	if group == "" || len(in.IDs) == 0 || len(in.IDs) > 10050 {
		return reject(400, "请选择账号和目标分组")
	}
	moved := 0
	err := a.engine.Store.Edit(func(p *Pool) error {
		if !p.hasGroup(group) {
			return reject(400, "目标分组不存在")
		}
		for _, id := range in.IDs {
			account, err := accountRecord(p, id)
			if err != nil {
				continue
			}
			if account.Groups[0] != group {
				account.Groups = []string{group}
				moved++
			}
			for i := range p.Keys {
				if p.Keys[i].AccountID == account.ID {
					p.Keys[i].Group = group
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	server.JSON(w, http.StatusOK, map[string]int{"moved": moved})
	return nil
}

// accountGroup resolves an optional requested group to an existing one.
func (a *admin) accountGroup(group string) (string, error) {
	group = strings.TrimSpace(group)
	p, err := a.engine.Store.Load()
	if err != nil {
		return "", err
	}
	if group == "" {
		return p.DefaultGroup, nil
	}
	if !p.hasGroup(group) {
		return "", reject(400, "请选择有效的账号分组")
	}
	return group, nil
}
