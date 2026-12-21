package pool

import (
	"database/sql"
	"errors"
	"net/http"
	"os"
	"regexp"
	"strings"

	"capy-proxy/internal/server"
)

const mailboxProfilesDoc = "mailbox-profiles"

// Keep the directory separate from the tokens: listing addresses should never
// require decrypting a token, and neither API response includes its reference.
type mailboxProfile struct {
	User     string `json:"user"`
	Provider string `json:"provider"`
	ClientID string `json:"clientId"`
}

type mailboxImport struct {
	mailboxProfile
	RefreshToken string `json:"refreshToken"`
}

type savedMailbox struct {
	mailboxProfile
	TokenDoc string `json:"tokenDoc,omitempty"`
}

type mailboxProfileView struct {
	mailboxProfile
	HasRefreshToken bool `json:"hasRefreshToken"`
}

func (p savedMailbox) view() mailboxProfileView {
	return mailboxProfileView{p.mailboxProfile, p.TokenDoc != ""}
}

var profileAddress = regexp.MustCompile(`^[^\p{Z}\p{C}@,;<>:]+@[^\p{Z}\p{C}@,;<>:]+\.[a-zA-Z]{2,}$`)
var profileClientID = regexp.MustCompile(`(?i)^[a-f0-9]{8}(-[a-f0-9]{4}){3}-[a-f0-9]{12}$`)

func (p mailboxImport) valid() bool {
	return jsLen(p.User) <= 254 && profileAddress.MatchString(p.User) &&
		(p.Provider == "auto" || imapHosts[p.Provider] != "") &&
		(p.ClientID == "" || p.Provider == "outlook" && profileClientID.MatchString(p.ClientID)) &&
		(p.RefreshToken == "" || p.ClientID != "" && mailboxField(p.RefreshToken, "Refresh Token", 16384) == nil)
}

func (db *stateDB) mailboxProfiles(q stateQueries) ([]savedMailbox, error) {
	var profiles []savedMailbox
	err := db.readMailbox(q, "", mailboxProfilesDoc, &profiles)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return profiles, err
}

func (a *admin) listMailboxProfiles(w http.ResponseWriter, _ *http.Request) error {
	profiles, err := a.db.mailboxProfiles(a.db)
	if err != nil {
		return err
	}
	views := make([]mailboxProfileView, len(profiles))
	for i, p := range profiles {
		views[i] = p.view()
	}
	server.JSON(w, http.StatusOK, views)
	return nil
}

func (a *admin) importMailboxProfiles(w http.ResponseWriter, r *http.Request) error {
	var input struct{ Profiles []mailboxImport }
	// Allow for JSON field names when importing 50,000 characters of short addresses.
	if err := readInput(w, r, 1<<20, &input); err != nil {
		return err
	}
	if len(input.Profiles) == 0 || len(input.Profiles) > 10000 {
		return reject(400, "请提交 1 至 10,000 个邮箱")
	}
	for _, profile := range input.Profiles {
		if !profile.valid() {
			return reject(400, "邮箱地址、类型、Client ID 或 Refresh Token 无效")
		}
	}
	var changed []savedMailbox
	updated := 0
	err := a.db.write(func(tx *sql.Tx) error {
		var err error
		changed, updated, err = a.db.mergeMailboxProfiles(tx, input.Profiles)
		return err
	})
	if err != nil {
		return err
	}
	views := make([]mailboxProfileView, len(changed))
	for i, p := range changed {
		views[i] = p.view()
	}
	server.JSON(w, http.StatusOK, map[string]any{"profiles": views, "updated": updated})
	return nil
}

// mergeMailboxProfiles upserts the supplied profiles. An address-only row never
// replaces a saved token, and importing a token replaces the previous ciphertext.
func (db *stateDB) mergeMailboxProfiles(tx *sql.Tx, inputs []mailboxImport) ([]savedMailbox, int, error) {
	profiles, err := db.mailboxProfiles(tx)
	if err != nil {
		return nil, 0, err
	}
	known := make(map[string]int, len(profiles))
	for i, p := range profiles {
		known[strings.ToLower(p.User)] = i
	}
	changed := make([]savedMailbox, 0, len(inputs))
	updated := 0
	seen := make(map[string]bool)
	for _, p := range inputs {
		key := strings.ToLower(p.User)
		if seen[key] {
			continue
		}
		seen[key] = true
		i, exists := known[key]
		if exists {
			if p.RefreshToken == "" {
				continue // An address-only import never replaces a saved token.
			}
			updated++
		} else {
			i = len(profiles)
			profiles = append(profiles, savedMailbox{})
			known[key] = i
		}
		entry := &profiles[i]
		entry.mailboxProfile = p.mailboxProfile
		if p.RefreshToken != "" {
			if entry.TokenDoc != "" {
				if _, err := tx.Exec(`DELETE FROM state_documents WHERE scope = '' AND name = ?`, entry.TokenDoc); err != nil {
					return nil, 0, err
				}
			}
			entry.TokenDoc = "mailbox-token:" + randomHex(16)
			if err := db.putMailbox(tx, "", entry.TokenDoc, p.RefreshToken); err != nil {
				return nil, 0, err
			}
		}
		changed = append(changed, *entry)
	}
	if len(changed) == 0 {
		return nil, 0, nil
	}
	if len(profiles) > 10000 {
		return nil, 0, reject(400, "邮箱列表最多保存 10,000 个地址")
	}
	if err := db.putMailbox(tx, "", mailboxProfilesDoc, profiles); err != nil {
		return nil, 0, err
	}
	return changed, updated, nil
}

// mailboxImportFromConfig reuses an imported account mailbox in the mailbox
// management tab. Only Outlook OAuth tokens can be read back without the
// password, so other providers remain address-only entries.
func mailboxImportFromConfig(email string, cfg *mailboxConfig) (mailboxImport, bool) {
	if cfg == nil {
		return mailboxImport{}, false
	}
	provider := cfg.Provider
	if _, ok := imapHosts[provider]; !ok {
		provider = "auto"
	}
	profile := mailboxImport{mailboxProfile: mailboxProfile{User: email, Provider: provider}}
	if cfg.Auth == "oauth2" && provider == "outlook" && cfg.ClientID != "" && cfg.RefreshToken != "" {
		profile.ClientID = cfg.ClientID
		profile.RefreshToken = cfg.RefreshToken
	}
	if !profile.valid() {
		return mailboxImport{}, false
	}
	return profile, true
}

// reuseAccountMailboxes saves imported account mailboxes into the mailbox
// management list so later code fetches can find them by address.
func (a *admin) reuseAccountMailboxes(inputs []loginInput) error {
	profiles := make([]mailboxImport, 0, len(inputs))
	for _, in := range inputs {
		if in.normalizedMailbox == nil {
			continue
		}
		if profile, ok := mailboxImportFromConfig(in.Email, in.normalizedMailbox); ok {
			profiles = append(profiles, profile)
		}
	}
	if len(profiles) == 0 {
		return nil
	}
	return a.db.write(func(tx *sql.Tx) error {
		_, _, err := a.db.mergeMailboxProfiles(tx, profiles)
		return err
	})
}

func (a *admin) removeMailboxProfiles(w http.ResponseWriter, r *http.Request) error {
	var input struct {
		Users []string
	}
	if err := readInput(w, r, 1<<20, &input); err != nil {
		return err
	}
	if len(input.Users) == 0 || len(input.Users) > 10050 {
		return reject(400, "请选择要移除的邮箱")
	}
	remove := make(map[string]bool, len(input.Users))
	for _, user := range input.Users {
		remove[strings.ToLower(user)] = true
	}
	err := a.db.write(func(tx *sql.Tx) error {
		profiles, err := a.db.mailboxProfiles(tx)
		if err != nil {
			return err
		}
		kept := profiles[:0]
		for _, p := range profiles {
			if !remove[strings.ToLower(p.User)] {
				kept = append(kept, p)
			} else if p.TokenDoc != "" {
				if _, err := tx.Exec(`DELETE FROM state_documents WHERE scope = '' AND name = ?`, p.TokenDoc); err != nil {
					return err
				}
			}
		}
		if len(kept) == len(profiles) {
			return nil
		}
		return a.db.putMailbox(tx, "", mailboxProfilesDoc, kept)
	})
	if err != nil {
		return err
	}
	writeOK(w)
	return nil
}

// A saved token may only be used with its original Microsoft application and
// the built-in Outlook endpoint. Never merge browser-supplied IMAP settings.
func (db *stateDB) savedOutlookMailbox(user string) (*mailboxConfig, error) {
	profiles, err := db.mailboxProfiles(db)
	if err != nil {
		return nil, err
	}
	for _, p := range profiles {
		if !strings.EqualFold(p.User, user) || p.TokenDoc == "" || p.Provider != "outlook" {
			continue
		}
		var token string
		if err := db.readMailbox(db, "", p.TokenDoc, &token); err != nil {
			return nil, err
		}
		return &mailboxConfig{
			User: p.User, Provider: "outlook", Host: imapHosts["outlook"], Port: 993,
			Folders: []string{"INBOX"}, Auth: "oauth2", Tenant: "common", ClientID: p.ClientID,
			RefreshToken: token, tokenDoc: p.TokenDoc,
		}, nil
	}
	return nil, reject(409, "没有已保存的 Refresh Token，请重新导入邮箱")
}

// A late refresh must not recreate a removed token or overwrite a newer import.
func (db *stateDB) rotateMailboxToken(doc, previous, next string) error {
	return db.write(func(tx *sql.Tx) error {
		var current string
		err := db.readMailbox(tx, "", doc, &current)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil || current != previous {
			return err
		}
		return db.putMailbox(tx, "", doc, next)
	})
}

// Keep the encrypted token in a saved Outlook profile current. A late refresh
// must not recreate a removed token or overwrite a newer import.
func (a *admin) trackMailboxRefresh(reader *mailboxReader, tokenDoc string) *error {
	var err error
	if tokenDoc == "" {
		return &err
	}
	previous := reader.cfg.RefreshToken
	reader.onRefresh = func(updated *mailboxConfig) {
		err = a.db.rotateMailboxToken(tokenDoc, previous, updated.RefreshToken)
	}
	return &err
}
