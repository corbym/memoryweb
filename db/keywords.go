package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// KeywordSetting describes one configurable keyword list stored in the config
// table. Each value is a JSON array of strings. An absent key means Defaults
// apply (STORY-013); the keyword settings commands set, read and clear the
// keys (STORY-025).
type KeywordSetting struct {
	Key         string
	Description string
	Defaults    []string
}

// keywordSettings is the single source of truth for the configurable keyword
// keys and their English defaults. loadKeywordList reads its defaults from
// here, so the CLI and the drift rules can never disagree about them.
var keywordSettings = []KeywordSetting{
	{
		Key:         "drift_superseded_keywords",
		Description: "audit(mode=stale) Rule 3: labels containing any of these are flagged as possibly superseded",
		Defaults:    []string{"old", "deprecated", "replaced", "legacy", "previous"},
	},
	{
		Key:         "drift_open_question_keywords",
		Description: "audit(mode=stale) Rule 4: labels or descriptions containing any of these are open questions (flagged when not revised for 30 days)",
		Defaults:    []string{"open question", "unresolved", "tbd", "todo"},
	},
	{
		Key:         "drift_completion_keywords",
		Description: "audit(mode=stale) Rule 8 and placeholders: a connected memory whose label or description contains any of these signals completion",
		Defaults:    []string{"complete", "shipped", "resolved", "done", "closed"},
	},
	{
		Key:         "drift_placeholder_keywords",
		Description: "audit(mode=stale) placeholders: labels containing any of these are treated as placeholders",
		Defaults:    []string{"tbd", "todo", "fixme", "open question", "pending", "placeholder", "decide"},
	},
	{
		Key:         "lifecycle_resolved_prefix",
		Description: "lifecycle_state: a label starting with any of these marks a legacy resolved memory",
		Defaults:    []string{"RESOLVED"},
	},
}

// KeywordSettings returns a copy of the configurable keyword settings.
func KeywordSettings() []KeywordSetting {
	out := make([]KeywordSetting, len(keywordSettings))
	for i, setting := range keywordSettings {
		setting.Defaults = append([]string(nil), setting.Defaults...)
		out[i] = setting
	}
	return out
}

// keywordSetting looks up a keyword setting by key.
func keywordSetting(key string) (KeywordSetting, error) {
	for _, setting := range keywordSettings {
		if setting.Key == key {
			return setting, nil
		}
	}
	names := mapSlice(keywordSettings, func(s KeywordSetting) string { return s.Key })
	return KeywordSetting{}, fmt.Errorf("unknown keyword setting %q (valid keys: %s)", key, strings.Join(names, ", "))
}

// keywordDefaults returns a copy of the defaults for a known key, or nil for
// an unknown one. A copy, so no caller can change the registry in place.
func keywordDefaults(key string) []string {
	setting, err := keywordSetting(key)
	if err != nil {
		return nil
	}
	return append([]string(nil), setting.Defaults...)
}

// InvalidKeywordValueError reports a stored keyword value that is not a valid
// keyword list (for example, one written with raw SQL). The defaults apply
// while it is stored; GetKeywordList returns them alongside this error.
type InvalidKeywordValueError struct {
	Key string
	Raw string
	Err error
}

func (e *InvalidKeywordValueError) Error() string {
	return fmt.Sprintf("stored value for %s is invalid (%v); defaults apply: %s", e.Key, e.Err, e.Raw)
}

func (e *InvalidKeywordValueError) Unwrap() error { return e.Err }

// parseKeywordList validates a keyword list value: it must be a JSON array of
// strings with at least one non-blank entry. Blank entries are dropped,
// because an empty string becomes LIKE '%%' and matches every row.
func parseKeywordList(raw string) ([]string, error) {
	var list []string
	if err := json.Unmarshal([]byte(raw), &list); err != nil || list == nil {
		return nil, fmt.Errorf(`value must be a JSON array of strings, for example ["tbd", "todo"]`)
	}
	list = filter(list, func(s string) bool { return strings.TrimSpace(s) != "" })
	if len(list) == 0 {
		return nil, fmt.Errorf("value must contain at least one non-blank string; to restore the defaults, clear the key instead")
	}
	return list, nil
}

// GetKeywordList returns the effective keyword list for key. isDefault is true
// when no valid value is stored and the defaults apply. When a value is
// stored but invalid, it returns the defaults with isDefault=true and an
// *InvalidKeywordValueError, so callers can show the bad row instead of
// hiding it behind "(default)".
func (st *Store) GetKeywordList(key string) (values []string, isDefault bool, err error) {
	if _, err := keywordSetting(key); err != nil {
		return nil, false, err
	}
	var raw string
	err = st.db.QueryRow(`SELECT value FROM config WHERE key = ?`, key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return keywordDefaults(key), true, nil
	}
	if err != nil {
		return nil, false, err
	}
	list, parseErr := parseKeywordList(raw)
	if parseErr != nil {
		return keywordDefaults(key), true, &InvalidKeywordValueError{Key: key, Raw: raw, Err: parseErr}
	}
	return list, false, nil
}

// SetKeywordList validates raw and stores it under key. An invalid value is
// rejected and the stored value is left unchanged. The stored form is the
// re-encoded list with blank entries removed.
func (st *Store) SetKeywordList(key, raw string) error {
	if _, err := keywordSetting(key); err != nil {
		return err
	}
	list, err := parseKeywordList(raw)
	if err != nil {
		return err
	}
	encoded, err := json.Marshal(list)
	if err != nil {
		return err
	}
	_, err = st.db.Exec(
		`INSERT INTO config(key, value) VALUES(?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, string(encoded))
	return err
}

// ClearKeywordList removes key from the config table so the defaults apply
// again. Clearing an unset key is not an error.
func (st *Store) ClearKeywordList(key string) error {
	if _, err := keywordSetting(key); err != nil {
		return err
	}
	_, err := st.db.Exec(`DELETE FROM config WHERE key = ?`, key)
	return err
}

// loadKeywordList returns the effective keyword list for key, falling back to
// the defaults in keywordSettings when the key is absent, the stored value is
// not valid JSON, or the parsed list is empty after blank entries are removed,
// so existing deployments see no behaviour change.
func loadKeywordList(st *Store, key string) []string {
	values, _, err := st.GetKeywordList(key)
	if err != nil {
		// Covers an invalid stored value and a failed read alike.
		return keywordDefaults(key)
	}
	return values
}
