package pool

import (
	"context"
	"database/sql"
	"net/http"
	"os"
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

// deleteAccountGroup removes one group and either moves its accounts to another
// group or deletes them together with their bound keys.
func (a *admin) deleteAccountGroup(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Group       string
		Mode        string
		TargetGroup string
	}
	if err := readInput(w, r, inputLimit, &in); err != nil {
		return err
	}
	group := strings.TrimSpace(in.Group)
	target := strings.TrimSpace(in.TargetGroup)
	if !validID.MatchString(group) {
		return reject(400, "请选择要删除的分组")
	}
	if in.Mode != "move" && in.Mode != "delete" {
		return reject(400, "请选择分组内账号的处理方式")
	}
	p, err := a.engine.Store.Load()
	if err != nil {
		return err
	}
	if !p.hasGroup(group) {
		return reject(404, "分组不存在")
	}
	if group == p.DefaultGroup {
		return reject(400, "默认分组不能删除，请先把其他分组设为默认分组")
	}
	if in.Mode == "move" && (target == group || !p.hasGroup(target)) {
		return reject(400, "请选择另一个已存在的目标分组")
	}

	// Deleting accounts must not race a login commit or another administrator.
	locks := make(map[string]*os.File)
	defer func() {
		for _, lock := range locks {
			lock.Close()
		}
	}()
	if in.Mode == "delete" {
		for _, row := range p.Accounts {
			if !slices.Contains(row.Groups, group) {
				continue
			}
			lock, err := accountLock(a.options.Data, row.ID)
			if err != nil {
				return reject(409, "分组内有账号正在登录或被其他操作使用，请稍后重试")
			}
			locks[row.ID] = lock
			if row.LoginStatus == accountLoginLogging {
				return reject(409, "分组内有账号正在登录，请稍后重试")
			}
		}
	}

	var moved, deleted, revoked int
	var groups []string
	var defaultGroup string
	var removed []string
	err = a.engine.Store.editTx(func(p *Pool, tx *sql.Tx) error {
		if !p.hasGroup(group) {
			return reject(404, "分组不存在")
		}
		if p.DefaultGroup == group {
			return reject(400, "默认分组不能删除，请先把其他分组设为默认分组")
		}
		p.AccountGroups = slices.DeleteFunc(p.AccountGroups, func(name string) bool { return name == group })
		if in.Mode == "move" {
			for i := range p.Accounts {
				if !slices.Contains(p.Accounts[i].Groups, group) {
					continue
				}
				p.Accounts[i].Groups = []string{target}
				moved++
			}
			for i := range p.Keys {
				if p.Keys[i].Group == group {
					p.Keys[i].Group = target
				}
			}
		} else {
			ids := make(map[string]bool, len(locks))
			for _, row := range p.Accounts {
				if slices.Contains(row.Groups, group) {
					ids[row.ID] = true
					removed = append(removed, row.ID)
				}
			}
			for id := range ids {
				if _, err := tx.Exec(`DELETE FROM state_documents WHERE scope = ?`, id); err != nil {
					return err
				}
			}
			p.Accounts = slices.DeleteFunc(p.Accounts, func(row Account) bool { return ids[row.ID] })
			before := len(p.Keys)
			// Shared keys of the removed group have no accounts left to serve.
			p.Keys = slices.DeleteFunc(p.Keys, func(key Key) bool { return ids[key.AccountID] || key.Group == group })
			revoked = before - len(p.Keys)
			deleted = len(ids)
		}
		groups, defaultGroup = p.AccountGroups, p.DefaultGroup
		return nil
	})
	if err != nil {
		return err
	}
	var warnings []batchIssue
	if deleted != 0 {
		// Credentials and keys have already been revoked. Stop the workers before
		// removing their local logs and worktrees.
		stopped := a.jobs.runtime.waitStopped(context.WithoutCancel(r.Context()), removed...) == nil
		for _, id := range removed {
			if !stopped || os.RemoveAll(accountDir(a.options.Data, id)) != nil {
				warnings = append(warnings, batchIssue{id, "账号已移出号池，但本地账号目录未能清理，请检查数据目录"})
			}
		}
	}
	out := map[string]any{
		"groups": groups, "defaultGroup": defaultGroup,
		"moved": moved, "deleted": deleted, "revokedKeys": revoked,
	}
	if len(warnings) != 0 {
		out["warnings"] = warnings
	}
	server.JSON(w, http.StatusOK, out)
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
