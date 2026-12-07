# STORY-027: Drift keyword matching: word-boundary instead of substring

**Type:** feature

## Goal

Raised for a decision, not yet agreed. Drift and placeholder keywords match with `LIKE '%kw%'` (`buildLikeOr`, db/util.go), so short keywords hit inside longer words: `old` matches "threshold" and "placeholders", `decide` matches "decides". On one real workspace at v1.67.7, `decide` caused 39 of 86 placeholder hits.

STORY-025 lets a user remove such words per database. Word-boundary matching would remove these false positives with no configuration, but it changes default behaviour for every deployment (for example, "todos" or "deprecation" would stop matching), so it needs its own decision and tests.

Constraint: memoryweb is a generic tool; do not bake one user's filing conventions into the defaults.

## Acceptance criteria

- [ ] Define acceptance criteria once the matching rule is agreed

## Notes
