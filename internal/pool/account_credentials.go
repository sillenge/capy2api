package pool

import (
	"encoding/json"
	"errors"
	"os"
)

// writeAccountMailbox stores the mailbox settings and/or the Capy account
// password in the account's encrypted mailbox document. Passing a nil password
// preserves an already saved password; passing mailbox == nil preserves the
// existing mailbox settings.
func (db *stateDB) writeAccountMailbox(q stateQueries, scope string, mailbox *mailboxConfig, accountPassword *string) error {
	var existing map[string]json.RawMessage
	err := db.readMailbox(q, scope, mailboxDoc, &existing)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	record := map[string]json.RawMessage{}
	if mailbox != nil {
		encoded, err := json.Marshal(mailbox)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(encoded, &record); err != nil {
			return err
		}
	} else if existing != nil {
		for key, value := range existing {
			record[key] = value
		}
	}
	if accountPassword != nil {
		value, err := json.Marshal(*accountPassword)
		if err != nil {
			return err
		}
		record["accountPassword"] = value
	} else if mailbox != nil && existing != nil {
		if value, ok := existing["accountPassword"]; ok {
			record["accountPassword"] = value
		}
	}
	if len(record) == 0 {
		return nil
	}
	return db.putMailbox(q, scope, mailboxDoc, record)
}

func (db *stateDB) accountPassword(q stateQueries, scope string) (string, error) {
	var record struct {
		AccountPassword string `json:"accountPassword"`
	}
	if err := db.readMailbox(q, scope, mailboxDoc, &record); err != nil {
		return "", err
	}
	return record.AccountPassword, nil
}
