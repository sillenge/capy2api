package pool

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
)

type accountAuth struct {
	SessionID string                     `json:"sessionId"`
	Jwt       string                     `json:"jwt"`
	Jar       map[string]any             `json:"jar"`
	OrgID     string                     `json:"orgId"`
	Email     string                     `json:"email"`
	Extra     map[string]json.RawMessage `json:"-"`
}

func (a *accountAuth) UnmarshalJSON(data []byte) error {
	type plain accountAuth
	var decoded plain
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	for _, key := range []string{"sessionId", "jwt", "jar", "orgId", "email"} {
		delete(fields, key)
	}
	*a = accountAuth(decoded)
	a.Extra = fields
	return nil
}

func (a accountAuth) MarshalJSON() ([]byte, error) {
	type plain accountAuth
	encoded, err := json.Marshal(plain(a))
	if err != nil {
		return nil, err
	}
	fields := make(map[string]json.RawMessage, len(a.Extra)+5)
	for key, value := range a.Extra {
		fields[key] = value
	}
	var known map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &known); err != nil {
		return nil, err
	}
	for key, value := range known {
		fields[key] = value
	}
	return json.Marshal(fields)
}

type accountDevice struct {
	ID    string `json:"deviceId"`
	Token string `json:"token"`
	OrgID string `json:"orgId"`
}

func validateCredentials(auth accountAuth, device accountDevice) error {
	if auth.Jar == nil || auth.SessionID == "" || device.ID == "" || device.Token == "" {
		return errors.New("需要有效的账号会话和已注册的设备")
	}
	if auth.OrgID != "" && device.OrgID != "" && auth.OrgID != device.OrgID {
		return errors.New("账号和设备所属组织不同，请重新注册设备")
	}
	return nil
}

var errInvalidCredentials = errors.New("账号凭据无效")

// Read auth and device from the same database snapshot.
func loadCredentials(q stateQueries, id string) (auth accountAuth, device accountDevice, version int64, err error) {
	var authData, deviceData []byte
	err = q.QueryRow(`SELECT a.payload, d.payload, a.version FROM state_documents a
		JOIN state_documents d ON d.scope = a.scope AND d.name = 'device'
		WHERE a.scope = ? AND a.name = 'auth'`, id).Scan(&authData, &deviceData, &version)
	if err != nil {
		return
	}
	if err = json.Unmarshal(authData, &auth); err == nil {
		err = json.Unmarshal(deviceData, &device)
	}
	if err == nil {
		err = validateCredentials(auth, device)
	}
	if err != nil {
		err = fmt.Errorf("%w: %w", errInvalidCredentials, err)
	}
	return
}

func (q *loginQueue) commit(j *loginJob, credentials *loginCredentials) error {
	var auth accountAuth
	var device accountDevice
	if credentials == nil || json.Unmarshal(credentials.Auth, &auth) != nil || json.Unmarshal(credentials.Device, &device) != nil {
		return errors.New("登录进程返回了无效的凭据")
	}
	if err := validateCredentials(auth, device); err != nil {
		return err
	}
	return q.runtime.engine.Store.editTx(func(p *Pool, tx *sql.Tx) error {
		for _, row := range p.Accounts {
			if row.ID == j.account.ID {
				continue
			}
			var other accountDevice
			err := readState(tx, row.ID, deviceDoc, &other)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return errors.New("无法检查已有账号的设备配置")
			}
			if device.ID == other.ID {
				return fmt.Errorf("设备已经由账号 %s 使用", row.ID)
			}
		}
		account, lookupErr := accountRecord(p, j.account.ID)
		if lookupErr != nil {
			return lookupErr
		}
		if j.view.Existing && account.Enabled {
			return errors.New("账号在重新登录期间已被启用，请重新尝试")
		}
		if !j.view.Existing && (account.LoginStatus != accountLoginLogging || account.Enabled) {
			return errors.New("账号已被其他操作占用，请重新添加")
		}
		if err := putState(tx, account.ID, authDoc, credentials.Auth); err != nil {
			return errors.New("无法保存账号凭据，请检查状态数据库")
		}
		if err := putState(tx, account.ID, deviceDoc, credentials.Device); err != nil {
			return errors.New("无法保存账号凭据，请检查状态数据库")
		}
		if j.mailbox != nil || j.accountPassword != "" {
			var password *string
			if j.accountPassword != "" {
				password = &j.accountPassword
			}
			if err := q.runtime.engine.Store.db.writeAccountMailbox(tx, account.ID, j.mailbox, password); err != nil {
				return errors.New("无法保存邮箱凭据，请检查状态数据库")
			}
		}
		account.Enabled = true
		account.Email = auth.Email
		account.LoginStatus = ""
		account.LoginError = ""
		account.Revision++
		return nil
	})
}
