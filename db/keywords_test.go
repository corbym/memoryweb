package db_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/corbym/memoryweb/db"
)

func TestKeywordSettings_ListsTheFiveKeysWithDefaults(t *testing.T) {
	settings := db.KeywordSettings()
	want := map[string][]string{
		"drift_superseded_keywords":    {"old", "deprecated", "replaced", "legacy", "previous"},
		"drift_open_question_keywords": {"open question", "unresolved", "tbd", "todo"},
		"drift_completion_keywords":    {"complete", "shipped", "resolved", "done", "closed"},
		"drift_placeholder_keywords":   {"tbd", "todo", "fixme", "open question", "pending", "placeholder", "decide"},
		"lifecycle_resolved_prefix":    {"RESOLVED"},
	}
	if len(settings) != len(want) {
		t.Fatalf("expected %d keyword settings, got %d", len(want), len(settings))
	}
	for _, s := range settings {
		defaults, ok := want[s.Key]
		if !ok {
			t.Errorf("unexpected keyword setting %q", s.Key)
			continue
		}
		if !reflect.DeepEqual(s.Defaults, defaults) {
			t.Errorf("%s defaults = %q, want %q", s.Key, s.Defaults, defaults)
		}
		if s.Description == "" {
			t.Errorf("%s has no description", s.Key)
		}
	}
}

func TestGetKeywordList_UnsetKey_ReturnsDefaults(t *testing.T) {
	s := newStore(t)
	values, isDefault, err := s.GetKeywordList("drift_placeholder_keywords")
	if err != nil {
		t.Fatalf("GetKeywordList: %v", err)
	}
	if !isDefault {
		t.Error("an unset key must report isDefault=true")
	}
	if len(values) == 0 || values[0] != "tbd" {
		t.Errorf("expected English defaults, got %q", values)
	}
}

func TestSetKeywordList_ThenFindPlaceholdersUsesIt(t *testing.T) {
	s := newStore(t)
	if err := s.SetKeywordList("drift_placeholder_keywords", `["zu erledigen"]`); err != nil {
		t.Fatalf("SetKeywordList: %v", err)
	}

	values, isDefault, err := s.GetKeywordList("drift_placeholder_keywords")
	if err != nil {
		t.Fatalf("GetKeywordList: %v", err)
	}
	if isDefault || !reflect.DeepEqual(values, []string{"zu erledigen"}) {
		t.Errorf("GetKeywordList after set = %q (isDefault=%v), want [zu erledigen]", values, isDefault)
	}

	domain := "kw-set-placeholder"
	custom := mustAddNode(t, s, "zu erledigen: auth redesign", domain)
	english := mustAddNode(t, s, "tbd: auth redesign", domain)
	anchor := mustAddNode(t, s, "auth service", domain)
	s.AddEdge(custom.ID, anchor.ID, "connects_to", "")
	s.AddEdge(english.ID, anchor.ID, "connects_to", "")

	got, err := s.FindPlaceholders(domain, 10, 30, 60, nil)
	if err != nil {
		t.Fatalf("FindPlaceholders: %v", err)
	}
	ids := map[string]bool{}
	for _, c := range got {
		ids[c.Node.ID] = true
	}
	if !ids[custom.ID] {
		t.Error("node with the configured keyword must be a placeholder")
	}
	if ids[english.ID] {
		t.Error("node with only an English default keyword must not be a placeholder once the key is set")
	}
}

func TestSetKeywordList_ThenFindDriftUsesIt(t *testing.T) {
	s := newStore(t)
	if err := s.SetKeywordList("drift_superseded_keywords", `["veraltet"]`); err != nil {
		t.Fatalf("SetKeywordList: %v", err)
	}
	domain := "kw-set-superseded"
	custom := mustAddNode(t, s, "veraltet: auth flow", domain)
	english := mustAddNode(t, s, "old auth flow", domain)

	got, err := s.FindDrift(domain, 50, nil, nil, "", 2)
	if err != nil {
		t.Fatalf("FindDrift: %v", err)
	}
	ids := map[string]bool{}
	for _, c := range got {
		if strings.Contains(c.Reason, "superseded") {
			ids[c.Node.ID] = true
		}
	}
	if !ids[custom.ID] {
		t.Error("label with the configured keyword must be flagged as superseded")
	}
	if ids[english.ID] {
		t.Error("label with only an English default keyword must not be flagged once the key is set")
	}
}

func TestSetKeywordList_DropsBlankEntries(t *testing.T) {
	s := newStore(t)
	if err := s.SetKeywordList("drift_placeholder_keywords", `["wip", "  ", ""]`); err != nil {
		t.Fatalf("SetKeywordList: %v", err)
	}
	values, _, err := s.GetKeywordList("drift_placeholder_keywords")
	if err != nil {
		t.Fatalf("GetKeywordList: %v", err)
	}
	if !reflect.DeepEqual(values, []string{"wip"}) {
		t.Errorf("expected blank entries to be dropped, got %q", values)
	}
}

func TestSetKeywordList_RejectsInvalidValues_LeavesStoredValue(t *testing.T) {
	cases := []struct {
		name    string
		value   string
		wantErr string
	}{
		{"malformed JSON", `["wip"`, "JSON array of strings"},
		{"JSON object", `{"a":"b"}`, "JSON array of strings"},
		{"JSON string", `"wip"`, "JSON array of strings"},
		{"array of numbers", `[1, 2]`, "JSON array of strings"},
		{"empty array", `[]`, "at least one non-blank"},
		{"only blank entries", `["", "   "]`, "at least one non-blank"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newStore(t)
			if err := s.SetKeywordList("drift_placeholder_keywords", `["wip"]`); err != nil {
				t.Fatalf("seed SetKeywordList: %v", err)
			}
			err := s.SetKeywordList("drift_placeholder_keywords", tc.value)
			if err == nil {
				t.Fatalf("expected an error for %s", tc.value)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error %q should mention %q", err, tc.wantErr)
			}
			values, isDefault, err := s.GetKeywordList("drift_placeholder_keywords")
			if err != nil {
				t.Fatalf("GetKeywordList: %v", err)
			}
			if isDefault || !reflect.DeepEqual(values, []string{"wip"}) {
				t.Errorf("a rejected value must leave the stored value unchanged; got %q (isDefault=%v)", values, isDefault)
			}
		})
	}
}

func TestSetKeywordList_UnknownKey_Rejected(t *testing.T) {
	s := newStore(t)
	err := s.SetKeywordList("drift_typo_keywords", `["wip"]`)
	if err == nil || !strings.Contains(err.Error(), "unknown keyword setting") {
		t.Fatalf("expected unknown keyword setting error, got %v", err)
	}
	if _, _, err := s.GetKeywordList("drift_typo_keywords"); err == nil {
		t.Error("GetKeywordList must reject an unknown key")
	}
	if err := s.ClearKeywordList("embedding_model"); err == nil {
		t.Error("ClearKeywordList must not touch config keys outside the keyword settings")
	}
}

func TestClearKeywordList_RestoresDefaults(t *testing.T) {
	s := newStore(t)
	if err := s.SetKeywordList("drift_placeholder_keywords", `["zu erledigen"]`); err != nil {
		t.Fatalf("SetKeywordList: %v", err)
	}
	if err := s.ClearKeywordList("drift_placeholder_keywords"); err != nil {
		t.Fatalf("ClearKeywordList: %v", err)
	}
	values, isDefault, err := s.GetKeywordList("drift_placeholder_keywords")
	if err != nil {
		t.Fatalf("GetKeywordList: %v", err)
	}
	if !isDefault || len(values) == 0 || values[0] != "tbd" {
		t.Errorf("expected defaults after clear, got %q (isDefault=%v)", values, isDefault)
	}

	domain := "kw-cleared"
	english := mustAddNode(t, s, "tbd: auth redesign", domain)
	anchor := mustAddNode(t, s, "auth service", domain)
	s.AddEdge(english.ID, anchor.ID, "connects_to", "")
	got, err := s.FindPlaceholders(domain, 10, 30, 60, nil)
	if err != nil {
		t.Fatalf("FindPlaceholders: %v", err)
	}
	found := false
	for _, c := range got {
		found = found || c.Node.ID == english.ID
	}
	if !found {
		t.Error("English default keyword must apply again after clear")
	}
}

func TestClearKeywordList_UnsetKey_NoError(t *testing.T) {
	s := newStore(t)
	if err := s.ClearKeywordList("lifecycle_resolved_prefix"); err != nil {
		t.Errorf("clearing an unset key should succeed, got %v", err)
	}
}

func TestGetKeywordList_InvalidStoredValue_ReturnsInvalidValueError(t *testing.T) {
	s := newStore(t)
	if _, err := s.DB().Exec(`INSERT INTO config(key,value) VALUES('drift_placeholder_keywords','["wip"')`); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	values, isDefault, err := s.GetKeywordList("drift_placeholder_keywords")
	var invalid *db.InvalidKeywordValueError
	if !errors.As(err, &invalid) {
		t.Fatalf("expected InvalidKeywordValueError, got %v", err)
	}
	if invalid.Raw != `["wip"` {
		t.Errorf("error should carry the stored raw value; got %q", invalid.Raw)
	}
	if !isDefault || len(values) == 0 || values[0] != "tbd" {
		t.Errorf("defaults must still be returned alongside the error; got %q (isDefault=%v)", values, isDefault)
	}

	// The drift rules keep working on the defaults.
	domain := "kw-invalid-stored"
	english := mustAddNode(t, s, "tbd: auth redesign", domain)
	anchor := mustAddNode(t, s, "auth service", domain)
	s.AddEdge(english.ID, anchor.ID, "connects_to", "")
	got, err := s.FindPlaceholders(domain, 10, 30, 60, nil)
	if err != nil {
		t.Fatalf("FindPlaceholders: %v", err)
	}
	if len(got) != 1 || got[0].Node.ID != english.ID {
		t.Errorf("defaults must apply when the stored value is invalid; got %d placeholders", len(got))
	}
}

func TestGetKeywordList_ReturnsCopyOfDefaults(t *testing.T) {
	s := newStore(t)
	first, _, err := s.GetKeywordList("drift_superseded_keywords")
	if err != nil {
		t.Fatalf("GetKeywordList: %v", err)
	}
	first[0] = "mutated"
	second, _, err := s.GetKeywordList("drift_superseded_keywords")
	if err != nil {
		t.Fatalf("GetKeywordList: %v", err)
	}
	if second[0] != "old" {
		t.Errorf("changing a returned list must not change the defaults; got %q", second[0])
	}
}
