package pool

import (
	"context"
	"database/sql"
	"net/http"
	"os"
	"slices"

	"capy-proxy/internal/server"
)

type batchIssue struct {
	ID      string `json:"id"`
	Message string `json:"message"`
}

type batchResult struct {
	Succeeded   []string     `json:"succeeded"`
	Failed      []batchIssue `json:"failed"`
	Warnings    []batchIssue `json:"warnings,omitempty"`
	RevokedKeys int          `json:"revokedKeys,omitempty"`
}

func (a *admin) batchRecords(w http.ResponseWriter, r *http.Request, accounts bool) error {
	var in struct {
		IDs    []string
		Action string
	}
	if err := readInput(w, r, inputLimit, &in); err != nil {
		return err
	}
	switch in.Action {
	case "enable", "disable", "delete":
	case "reconnect":
		if !accounts {
			return reject(400, "密钥不支持重连")
		}
	default:
		return reject(400, "不支持此批量操作")
	}
	if len(in.IDs) == 0 {
		return reject(400, "请至少选择一项")
	}
	ids := make(map[string]bool, len(in.IDs))
	for _, id := range in.IDs {
		if !validID.MatchString(id) {
			return reject(400, "选中项 ID 格式错误")
		}
		ids[id] = true
	}

	result := batchResult{Succeeded: []string{}, Failed: []batchIssue{}}
	locks := make(map[string]*os.File)
	defer func() {
		for _, lock := range locks {
			lock.Close()
		}
	}()
	if accounts {
		p, err := a.engine.Store.Load()
		if err != nil {
			return err
		}
		for _, row := range p.Accounts {
			if ids[row.ID] {
				// Do not race login commits or another administrator's account action.
				lock, err := accountLock(a.options.Data, row.ID)
				if err == nil {
					locks[row.ID] = lock
				}
			}
		}
	}

	if err := a.engine.Store.editTx(func(p *Pool, tx *sql.Tx) error {
		if accounts {
			return a.editAccountsBatch(tx, p, in.Action, ids, locks, &result)
		}
		for i := range p.Keys {
			key := &p.Keys[i]
			if !ids[key.ID] {
				continue
			}
			delete(ids, key.ID)
			if in.Action != "delete" {
				key.Enabled = in.Action == "enable"
			}
			result.Succeeded = append(result.Succeeded, key.ID)
		}
		if in.Action == "delete" {
			deleted := batchIDSet(result.Succeeded)
			p.Keys = slices.DeleteFunc(p.Keys, func(key Key) bool { return deleted[key.ID] })
		}
		return nil
	}); err != nil {
		return err
	}
	for _, id := range in.IDs {
		if ids[id] {
			delete(ids, id)
			result.Failed = append(result.Failed, batchIssue{id, "记录已不存在"})
		}
	}
	if accounts && in.Action == "delete" && len(result.Succeeded) != 0 {
		// Credentials and keys have already been revoked. Stop the workers before
		// removing their local logs and worktrees.
		stopped := a.jobs.runtime.waitStopped(context.WithoutCancel(r.Context()), result.Succeeded...) == nil
		for _, id := range result.Succeeded {
			if !stopped || os.RemoveAll(accountDir(a.options.Data, id)) != nil {
				result.Warnings = append(result.Warnings, batchIssue{id, "账号已移出号池，但本地账号目录未能清理，请检查数据目录"})
			}
		}
	}
	server.JSON(w, http.StatusOK, result)
	return nil
}

func (a *admin) editAccountsBatch(tx *sql.Tx, p *Pool, action string, ids map[string]bool, locks map[string]*os.File, result *batchResult) error {
	for i := range p.Accounts {
		row := &p.Accounts[i]
		if !ids[row.ID] {
			continue
		}
		delete(ids, row.ID)
		if locks[row.ID] == nil || row.LoginStatus == accountLoginLogging {
			result.Failed = append(result.Failed, batchIssue{row.ID, "账号正在登录或被其他操作使用，请稍后重试"})
			continue
		}
		switch action {
		case "enable", "reconnect":
			if row.LoginStatus != "" {
				result.Failed = append(result.Failed, batchIssue{row.ID, "账号尚未登录成功，请先重新登录"})
				continue
			}
			if action == "reconnect" && !row.Enabled {
				result.Failed = append(result.Failed, batchIssue{row.ID, "账号已停用，请先启用"})
				continue
			}
			if _, _, _, err := loadCredentials(tx, row.ID); err != nil {
				result.Failed = append(result.Failed, batchIssue{row.ID, "账号凭据不可用，请先重新登录"})
				continue
			}
			if !row.Enabled || action == "reconnect" {
				row.Enabled = true
				row.Revision++ // The runtime supervisor replaces the old connection.
			}
		case "disable":
			if row.Enabled {
				row.Enabled = false
				row.Revision++
			}
		}
		result.Succeeded = append(result.Succeeded, row.ID)
	}
	if action == "delete" {
		for _, id := range result.Succeeded {
			if _, err := tx.Exec(`DELETE FROM state_documents WHERE scope = ?`, id); err != nil {
				return err
			}
		}
		deleted := batchIDSet(result.Succeeded)
		p.Accounts = slices.DeleteFunc(p.Accounts, func(row Account) bool { return deleted[row.ID] })
		before := len(p.Keys)
		p.Keys = slices.DeleteFunc(p.Keys, func(key Key) bool { return deleted[key.AccountID] })
		result.RevokedKeys = before - len(p.Keys)
	}
	return nil
}

func batchIDSet(ids []string) map[string]bool {
	set := make(map[string]bool, len(ids))
	for _, id := range ids {
		set[id] = true
	}
	return set
}
