package pool

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"

	"capy-proxy/internal/register"
	"capy-proxy/internal/server"
)

func (a *admin) enqueueLogin(w http.ResponseWriter, r *http.Request) error {
	var in loginInput
	if err := readInput(w, r, inputLimit, &in); err != nil {
		return err
	}
	jobs, _, err := a.jobs.enqueue([]loginInput{in}, false)
	if err != nil {
		return err
	}
	server.JSON(w, http.StatusAccepted, jobs[0])
	return nil
}

func (a *admin) importAccounts(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Source      string
		Mailbox     map[string]json.RawMessage
		Group       string
		Concurrency *int
	}
	if err := readInput(w, r, 2<<20, &in); err != nil {
		return err
	}
	inputs, duplicates, err := parseMailboxImport(in.Source, in.Mailbox)
	if err != nil {
		return err
	}
	group, err := a.accountGroup(in.Group)
	if err != nil {
		return err
	}
	for i := range inputs {
		inputs[i].Group = group
	}
	if err := a.reuseAccountMailboxes(inputs); err != nil {
		return err
	}
	if in.Concurrency != nil {
		if err := a.setPoolConcurrency(in.Concurrency, nil); err != nil {
			return err
		}
	}
	jobs, queuedDuplicates, err := a.jobs.enqueue(inputs, true)
	if err != nil {
		return err
	}
	server.JSON(w, http.StatusAccepted, map[string]any{"jobs": jobs, "duplicates": append(duplicates, queuedDuplicates...)})
	return nil
}

func (a *admin) loginJob(w http.ResponseWriter, r *http.Request) error {
	detail, err := a.jobs.detail(r.PathValue("id"), adminSessionID(r))
	if err != nil {
		return err
	}
	server.JSON(w, http.StatusOK, detail)
	return nil
}

func (a *admin) loginQR(w http.ResponseWriter, r *http.Request) error {
	qr, err := a.jobs.qrImage(r.PathValue("id"))
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", mailQRType(qr))
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	_, _ = w.Write(qr)
	return nil
}

func (a *admin) submitLoginCode(w http.ResponseWriter, r *http.Request) error {
	var in struct{ Code string }
	if err := readInput(w, r, inputLimit, &in); err != nil {
		return err
	}
	code, err := requestText(in.Code, "验证码", 256)
	if err != nil {
		return err
	}
	view, err := a.jobs.submitCode(r.PathValue("id"), code)
	if err != nil {
		return err
	}
	server.JSON(w, http.StatusOK, view)
	return nil
}

func (a *admin) submitLoginProfile(w http.ResponseWriter, r *http.Request) error {
	var in struct{ Fields map[string]string }
	if err := readInput(w, r, inputLimit, &in); err != nil {
		return err
	}
	view, err := a.jobs.submitProfile(r.PathValue("id"), in.Fields)
	if err != nil {
		return err
	}
	server.JSON(w, http.StatusOK, view)
	return nil
}

func (a *admin) cancelLogin(w http.ResponseWriter, r *http.Request) error {
	done, err := a.jobs.cancelJob(r.PathValue("id"))
	if err != nil {
		return err
	}
	select {
	case <-done:
		writeOK(w)
	case <-r.Context().Done():
	}
	return nil
}

func (a *admin) importSignupAccounts(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Mode        string
		Group       string
		Concurrency *int
		Accounts    []struct {
			Email          string
			Name           string
			SignupPassword string
			Mailbox        *struct {
				Provider     string
				ClientID     string
				RefreshToken string
			}
		}
	}
	if err := readInput(w, r, 2<<20, &in); err != nil {
		return err
	}
	if len(in.Accounts) == 0 || len(in.Accounts) > 100 {
		return reject(400, "请提交 1 至 100 个待注册账号")
	}
	mode := in.Mode
	if mode == "" && a.jobs.runtime.browser != nil {
		mode = register.ModeCLI
	}
	group, err := a.accountGroup(in.Group)
	if err != nil {
		return err
	}
	inputs := make([]loginInput, 0, len(in.Accounts))
	profiles := make([]mailboxImport, 0, len(in.Accounts))
	for _, row := range in.Accounts {
		password := row.SignupPassword
		input := loginInput{Email: row.Email, Name: row.Name, Group: group, SignupPassword: &password, Mode: mode}
		if row.Mailbox != nil {
			// Reuse the mailbox for automatic code fetching and keep it in the
			// mailbox management list so later tasks can find it by address.
			profile := mailboxImport{mailboxProfile: mailboxProfile{
				User: strings.TrimSpace(row.Email), Provider: row.Mailbox.Provider,
				ClientID: row.Mailbox.ClientID,
			}, RefreshToken: row.Mailbox.RefreshToken}
			if !profile.valid() {
				return reject(400, "请检查待注册账号的邮箱信息（类型、Client ID 或 Refresh Token）")
			}
			profiles = append(profiles, profile)
			if row.Mailbox.RefreshToken != "" {
				// A token can also drive the non-browser signup flow.
				input.Mailbox = map[string]json.RawMessage{}
				for key, value := range map[string]string{
					"provider": row.Mailbox.Provider, "clientId": row.Mailbox.ClientID, "refreshToken": row.Mailbox.RefreshToken,
					"auth": "oauth2",
				} {
					if value != "" {
						input.Mailbox[key], _ = json.Marshal(value)
					}
				}
				cfg, err := normalizeMailbox(input.Mailbox, strings.TrimSpace(row.Email))
				if err != nil {
					return reject(400, "待注册账号的邮箱配置无效")
				}
				input.normalizedMailbox = cfg
			}
		}
		inputs = append(inputs, input)
	}
	if len(profiles) > 0 {
		if err := a.db.write(func(tx *sql.Tx) error {
			_, _, err := a.db.mergeMailboxProfiles(tx, profiles)
			return err
		}); err != nil {
			return err
		}
	}
	if in.Concurrency != nil {
		if err := a.setPoolConcurrency(nil, in.Concurrency); err != nil {
			return err
		}
	}
	jobs, duplicates, err := a.jobs.enqueue(inputs, true)
	if err != nil {
		return err
	}
	server.JSON(w, http.StatusAccepted, map[string]any{"jobs": jobs, "duplicates": duplicates})
	return nil
}

// setPoolConcurrency applies the concurrency chosen with a batch import. The
// queue is pumped again so newly freed limits take effect immediately.
func (a *admin) setPoolConcurrency(login, registration *int) error {
	for _, value := range []*int{login, registration} {
		if value != nil && (*value < 1 || *value > maxPoolConcurrency) {
			return reject(400, "并发线程数须为 1–16 的整数")
		}
	}
	if login == nil && registration == nil {
		return nil
	}
	if err := a.engine.Store.Edit(func(p *Pool) error {
		if login != nil {
			p.LoginConcurrency = *login
		}
		if registration != nil {
			p.RegistrationConcurrency = *registration
		}
		return nil
	}); err != nil {
		return err
	}
	a.jobs.mu.Lock()
	a.jobs.pump()
	a.jobs.mu.Unlock()
	return nil
}
