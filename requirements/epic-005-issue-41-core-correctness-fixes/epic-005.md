# EPIC-005: Issue #41 — Core correctness fixes

## Goal

Five bugs and design gaps filed by Fable 2 in GitHub issue #41. In priority order: label budget, staleness clock, hardcoded English keywords, orient-topic/no-domain silent drop, misdomain check scope. Each is a self-contained fix with no cross-dependencies.

## Stories

- [x] [STORY-009](story-009.md) — Label budget: soft-truncate label at 120 chars in lean/digest output
- [x] [STORY-010](story-010.md) — orient(topic=...) without domain silently drops topic — return error or run workspace-wide search
- [x] [STORY-011](story-011.md) — Misdomain check: run KNN check on all filings, not only new-domain creation
- [x] [STORY-012](story-012.md) — Staleness clock: measure transient and open-question rules from updated_at, not created_at
- [x] [STORY-013](story-013.md) — Hardcoded English keywords: move drift/placeholder keyword lists into config table
- [ ] [STORY-014](story-014.md) — orient(topic=X) without domain runs workspace-wide semantic search
- [x] [STORY-015](story-015.md) — Misdomain check: implement majority-rule to suppress false positives on correctly filed memories
- [x] [STORY-016](story-016.md) — Misdomain check: exclude batch siblings from KNN check to prevent cross-item false flags
- [x] [STORY-017](story-017.md) — remember tool description still says "new domain" for misdomain fields
- [x] [STORY-018](story-018.md) — audit(mode=orphans, digest=true) returns wrong shape when no orphans
- [x] [STORY-019](story-019.md) — Fix stale digest dropping placeholder fields; add tie-breaking and digest shape tests
- [ ] [STORY-020](story-020.md) — Add review_after field to nodes — schema, remember, revise parameters
- [ ] [STORY-021](story-021.md) — Drift rule: flag nodes past their review_after date in audit(mode=stale) and stale_count
- [ ] [STORY-022](story-022.md) — revise(verified=true) — record in-place verification without content change
- [x] [STORY-023](story-023.md) — Staleness clock: open-question rule ignores occurred_at so a revise always restarts it
- [ ] [STORY-026](story-026.md) — audit(mode=stale) node_kind filter is not applied to the placeholders section
- [ ] [STORY-027](story-027.md) — Drift keyword matching: word-boundary instead of substring
