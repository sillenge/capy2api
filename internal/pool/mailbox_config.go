package pool

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

type mailboxConfig struct {
	tokenDoc     string   // Internal reference for imported Outlook tokens only.
	Provider     string   `json:"provider"`
	Host         string   `json:"host"`
	Port         int      `json:"port"`
	User         string   `json:"user"`
	Folders      []string `json:"folders"`
	Auth         string   `json:"auth"`
	Password     string   `json:"password,omitempty"`
	ClientID     string   `json:"clientId,omitempty"`
	RefreshToken string   `json:"refreshToken,omitempty"`
	Tenant       string   `json:"tenant,omitempty"`
	ClientSecret string   `json:"clientSecret,omitempty"`
}

var imapHosts = map[string]string{
	"gmail": "imap.gmail.com", "outlook": "outlook.office365.com", "qq": "imap.qq.com",
	"163": "imap.163.com", "126": "imap.126.com", "icloud": "imap.mail.me.com",
}
var imapDomains = map[string]string{
	"gmail.com": "gmail", "googlemail.com": "gmail", "outlook.com": "outlook", "hotmail.com": "outlook",
	"live.com": "outlook", "msn.com": "outlook", "qq.com": "qq", "foxmail.com": "qq", "163.com": "163", "126.com": "126",
	"icloud.com": "icloud", "me.com": "icloud", "mac.com": "icloud",
}

// iCloud's standard addresses use the mailbox name as the IMAP login.
// Keep the complete address in User so we can retry it if the server rejects
// the short name and so saved settings retain the original mailbox address.
func (cfg *mailboxConfig) passwordUsers() []string {
	local, domain, _ := strings.Cut(cfg.User, "@")
	if cfg.Provider == "icloud" && local != "" && imapDomains[strings.ToLower(domain)] == "icloud" {
		return []string{local, cfg.User}
	}
	return []string{cfg.User}
}

var hostname = regexp.MustCompile(`^[a-zA-Z0-9.-]+$`)
var emailAddress = regexp.MustCompile(`^[^\s@]+@[^\s@]+\.[^\s@]+$`)

func mailboxField(s, label string, max int) error {
	if strings.TrimSpace(s) == "" || jsLen(s) > max || strings.ContainsAny(s, "\r\n\x00") {
		return reject(400, "请填写有效的"+label)
	}
	return nil
}
func normalizeMailbox(raw map[string]json.RawMessage, email string) (*mailboxConfig, error) {
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil, err
	}
	var fields struct {
		Provider, Host, User, Auth, Password, ClientID, RefreshToken, Tenant, ClientSecret string
		Port, Folders                                                                      json.RawMessage
	}
	if raw == nil || json.Unmarshal(encoded, &fields) != nil {
		return nil, reject(400, "请填写邮箱收信配置")
	}
	cfg := &mailboxConfig{Provider: fields.Provider, Host: fields.Host, User: valueOr(fields.User, email), Auth: valueOr(fields.Auth, "password"), Port: 993, Folders: []string{"INBOX"}}
	if err := mailboxField(cfg.User, "收信邮箱", 254); err != nil {
		return nil, err
	}
	cfg.User = strings.TrimSpace(cfg.User)
	if cfg.Provider == "" || cfg.Provider == "auto" {
		_, domain, _ := strings.Cut(cfg.User, "@")
		cfg.Provider = valueOr(imapDomains[strings.ToLower(domain)], "custom")
	}
	if _, ok := imapHosts[cfg.Provider]; !ok && cfg.Provider != "custom" {
		return nil, reject(400, "不支持此邮箱类型")
	}
	cfg.Host = valueOr(cfg.Host, imapHosts[cfg.Provider])
	if err := mailboxField(cfg.Host, "IMAP 服务器", 253); err != nil {
		return nil, err
	}
	cfg.Host = strings.TrimSpace(cfg.Host)
	if !hostname.MatchString(cfg.Host) {
		return nil, reject(400, "IMAP 服务器应填写主机名")
	}
	switch string(fields.Port) {
	case "", "null", `""`, "0":
	default:
		var v string
		if json.Unmarshal(fields.Port, &v) != nil {
			v = string(fields.Port)
		}
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil || n < 1 || n > 65535 {
			return nil, reject(400, "IMAP 端口无效")
		}
		cfg.Port = n
	}
	if len(fields.Folders) > 0 && string(fields.Folders) != "null" {
		var list string
		if json.Unmarshal(fields.Folders, &list) == nil {
			cfg.Folders = strings.Split(list, ",")
			for i := range cfg.Folders {
				cfg.Folders[i] = strings.TrimSpace(cfg.Folders[i])
			}
		} else if json.Unmarshal(fields.Folders, &cfg.Folders) != nil {
			return nil, reject(400, "请指定 1 至 5 个收信文件夹")
		}
	}
	if len(cfg.Folders) < 1 || len(cfg.Folders) > 5 {
		return nil, reject(400, "请指定 1 至 5 个收信文件夹")
	}
	seen := map[string]bool{}
	unique := make([]string, 0, len(cfg.Folders))
	for _, folder := range cfg.Folders {
		if err := mailboxField(folder, "收信文件夹", 200); err != nil {
			return nil, err
		}
		if !seen[folder] {
			seen[folder] = true
			unique = append(unique, folder)
		}
	}
	cfg.Folders = unique
	switch cfg.Auth {
	case "password":
		if err := mailboxField(fields.Password, "邮箱密码或 IMAP 授权码", 4096); err != nil {
			return nil, err
		}
		cfg.Password = fields.Password
	case "oauth2":
		if cfg.Provider != "outlook" {
			return nil, reject(400, "刷新令牌登录当前支持 Outlook / Microsoft 邮箱")
		}
		if err := mailboxField(fields.ClientID, "Microsoft 应用 Client ID", 200); err != nil {
			return nil, err
		}
		if err := mailboxField(fields.RefreshToken, "Refresh Token", 16384); err != nil {
			return nil, err
		}
		cfg.ClientID, cfg.RefreshToken = strings.TrimSpace(fields.ClientID), strings.TrimSpace(fields.RefreshToken)
		cfg.Tenant = strings.TrimSpace(valueOr(fields.Tenant, "common"))
		if !hostname.MatchString(cfg.Tenant) {
			return nil, reject(400, "Microsoft 租户无效")
		}
		if fields.ClientSecret != "" {
			if err := mailboxField(fields.ClientSecret, "Client Secret", 4096); err != nil {
				return nil, err
			}
			cfg.ClientSecret = fields.ClientSecret
		}
	default:
		return nil, reject(400, "邮箱认证方式无效")
	}
	return cfg, nil
}

// parseMailboxImport reports repeated addresses separately so the caller can
// include them alongside duplicates already present in the account pool.
func joinWrappedImportLines(source string) []string {
	lines := strings.Split(source, "\n")
	records := make([]string, 0, len(lines))
	for _, raw := range lines {
		line := strings.TrimSuffix(raw, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		trimmed := strings.TrimSpace(line)
		if len(records) > 0 {
			previous := records[len(records)-1]
			columns := len(strings.Split(previous, "----"))
			if strings.Contains(previous, "\t") {
				columns = len(strings.Split(previous, "\t"))
			}
			if columns >= 4 &&
				!strings.Contains(trimmed, "----") && !strings.Contains(trimmed, "\t") &&
				!emailAddress.MatchString(trimmed) {
				records[len(records)-1] = previous + trimmed
				continue
			}
		}
		records = append(records, line)
	}
	return records
}

func parseMailboxImport(source string, defaults map[string]json.RawMessage) ([]loginInput, []duplicateLogin, error) {
	if strings.TrimSpace(source) == "" || jsLen(source) > 1<<20 {
		return nil, nil, reject(400, "请粘贴最多 100 个账号")
	}
	type record struct {
		Email, Name, Password string
		Mailbox               map[string]json.RawMessage
	}
	var rows []record
	if strings.HasPrefix(strings.TrimSpace(source), "[") {
		if json.Unmarshal([]byte(source), &rows) != nil {
			return nil, nil, reject(400, "批量账号 JSON 格式错误")
		}
	} else {
		for _, line := range joinWrappedImportLines(source) {
			if len(rows) == 100 {
				return nil, nil, reject(400, "每批可导入 1 至 100 个账号")
			}
			delimiter := "----"
			if strings.Contains(line, "\t") {
				delimiter = "\t"
			}
			columns := strings.Split(line, delimiter)
			fields := map[string]string{}
			capyPassword := ""
			switch len(columns) {
			case 2:
				// Two columns keep the mailbox authorization-code login flow.
				fields["auth"], fields["password"] = "password", columns[1]
			case 4:
				// Four columns log in with the second column as the Capy account
				// password; the OAuth token still feeds mailbox code lookups.
				fields["provider"], fields["auth"], fields["clientId"], fields["refreshToken"] = "outlook", "oauth2", strings.TrimSpace(columns[2]), strings.TrimSpace(columns[3])
				if password := columns[1]; strings.TrimSpace(password) != "" {
					capyPassword = password
				}
			default:
				return nil, nil, reject(400, fmt.Sprintf("第 %d 行需要邮箱和密码，或邮箱、密码、Client ID、Refresh Token", len(rows)+1))
			}
			mail := map[string]json.RawMessage{}
			for key, value := range fields {
				mail[key], _ = json.Marshal(value)
			}
			rows = append(rows, record{Email: columns[0], Password: capyPassword, Mailbox: mail})
		}
	}
	if len(rows) < 1 || len(rows) > 100 {
		return nil, nil, reject(400, "每批可导入 1 至 100 个账号")
	}
	seen := map[string]bool{}
	inputs := make([]loginInput, 0, len(rows))
	duplicates := make([]duplicateLogin, 0)
	for i, row := range rows {
		invalid := func(msg string) error { return reject(400, fmt.Sprintf("第 %d 个账号：%s", i+1, msg)) }
		mail := map[string]json.RawMessage{}
		for key, v := range defaults {
			mail[key] = v
		}
		for key, v := range row.Mailbox {
			mail[key] = v
		}
		email := strings.TrimSpace(row.Email)
		if err := mailboxField(row.Email, "账号邮箱", 254); err != nil {
			return nil, nil, invalid(err.Error())
		}
		if !emailAddress.MatchString(email) {
			return nil, nil, invalid("邮箱地址格式错误")
		}
		id := strings.ToLower(email)
		if seen[id] {
			duplicates = append(duplicates, duplicateLogin{Email: email, Name: strings.TrimSpace(row.Name), Reason: "同一批次中邮箱重复"})
			continue
		}
		seen[id] = true
		var cfg *mailboxConfig
		if len(mail) > 0 {
			var err error
			cfg, err = normalizeMailbox(mail, email)
			if err != nil {
				return nil, nil, invalid(err.Error())
			}
		}
		name, err := requestText(valueOr(row.Name, emailName(email)), "账号备注", 80)
		if err != nil {
			return nil, nil, invalid(err.Error())
		}
		input := loginInput{Email: email, Name: name, normalizedMailbox: cfg}
		if password := row.Password; strings.TrimSpace(password) != "" {
			value := password
			input.Password = &value
		}
		if input.Password == nil && cfg == nil {
			return nil, nil, invalid("请填写邮箱收信配置或 Capy 账号密码")
		}
		inputs = append(inputs, input)
	}
	return inputs, duplicates, nil
}

func emailName(email string) string {
	units := 0
	for i, r := range email {
		units++
		if r > 0xffff {
			units++
		}
		if units > 80 {
			return email[:i]
		}
	}
	return email
}
