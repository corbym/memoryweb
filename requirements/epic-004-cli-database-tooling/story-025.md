# STORY-025: memoryweb keywords — CLI to read, set and clear the drift/lifecycle keyword lists

**Type:** feature

## Goal

STORY-013 (v1.67.6) moved five keyword lists into the SQLite `config` table so users can remove false positives and file in other languages. No command, tool or doc let a user set them: `memoryweb options set` writes `~/.memoryweb/config.json`, not the database, and the tests used raw `INSERT INTO config`.

Evidence from a real workspace at v1.67.7, with defaults: `old` matches "threshold" and "placeholders"; `decide` matches "decides" (39 of 86 placeholder hits); `pending` accounts for 18 of 86.

Fix:
- `db/keywords.go`: one registry (`KeywordSettings`) of the five keys with descriptions and defaults; `loadKeywordList` now takes its defaults from it, so the CLI and the drift rules cannot disagree. `Store.GetKeywordList`, `SetKeywordList`, `ClearKeywordList`.
- Validation: the value must be a JSON array of strings with at least one non-blank entry. Blank entries are dropped before storing. Unknown keys are rejected, so the commands cannot touch other config rows such as `embedding_model`. A rejected value leaves the stored value unchanged.
- CLI: `memoryweb keywords [--db <path>] [list | get <key> | set <key> <json-array> | clear <key>]`, a subcommand of the main binary per the CLI rule.
- Docs: docs/user-guide.md "Tuning the stale-check keywords" (keys, defaults, format, worked example); README CLI section. docs/memoryweb-skill.md is unchanged: this is an operator command, not something agents call.

Keys: `drift_superseded_keywords`, `drift_open_question_keywords`, `drift_completion_keywords`, `drift_placeholder_keywords`, `lifecycle_resolved_prefix`.

Out of scope (see STORY-027): word-boundary matching instead of substring matching.

## Acceptance criteria

- [x] AC-STORY-025-eca47c67: A user can set, read and clear each of the five keys without SQL
- [x] AC-STORY-025-dc30d2f8: Setting a key changes what FindDrift and FindPlaceholders match
- [x] AC-STORY-025-ff9fc630: Malformed JSON, a non-array value, an array of non-strings and an array that is empty after blank entries are removed are rejected and leave the stored value unchanged
- [x] AC-STORY-025-bd5d72fc: Clearing a key restores the defaults
- [x] AC-STORY-025-bf518095: The docs list the keys, defaults and value format, with one worked example
- [x] AC-STORY-025-aed6960a: go test ./... green

## Notes

<!-- 2026-12-07 -->
Tests: db/keywords_test.go (registry, get/set/clear, validation table, unknown key, FindDrift and FindPlaceholders pick up a set value); main_test.go TestRunKeywordsCmd_* (list, round trip, invalid value, usage errors). Recorded by hand: backlog-mcp tools were not available in this session.
