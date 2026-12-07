# Requirements Index

## EPIC-001: Platform Integrations — `draft`

| Story | Title | Status | Type |
|-------|-------|--------|------|
| [STORY-002](./epic-001-platform-integrations/story-002.md) | Port memoryweb hooks to OpenCode as an event-bus plugin | draft | feature |
| [STORY-007](./epic-001-platform-integrations/story-007.md) | Add option to disable dream injection in the stop hook | done | feature |

## EPIC-002: Observability & CI — `draft`

| Story | Title | Status | Type |
|-------|-------|--------|------|
| [STORY-003](./epic-002-observability-ci/story-003.md) | Stats validation for description-only release batches | draft | chore |
| [STORY-004](./epic-002-observability-ci/story-004.md) | Remove self-signed cert fallback in release workflow | deferred | bug |

## EPIC-003: Deferred — `deferred`

| Story | Title | Status | Type |
|-------|-------|--------|------|
| [STORY-005](./epic-003-deferred/story-005.md) | Add occurred_at to embedding text for date-query recall | deferred | feature |
| [STORY-006](./epic-003-deferred/story-006.md) | HTTP MCP Bridge — memoryweb serve subcommand | deferred | feature |

## EPIC-004: CLI & Database Tooling — `draft`

| Story | Title | Status | Type |
|-------|-------|--------|------|
| [STORY-008](./epic-004-cli-database-tooling/story-008.md) | memoryweb import — cross-database merge CLI command | done | feature |
| [STORY-024](./epic-004-cli-database-tooling/story-024.md) | Embedding model check: a longer-named model with the same prefix must not count as installed | done | bug |
| [STORY-025](./epic-004-cli-database-tooling/story-025.md) | memoryweb keywords — CLI to read, set and clear the drift/lifecycle keyword lists | done | feature |

## EPIC-005: Issue #41 — Core correctness fixes — `draft`

| Story | Title | Status | Type |
|-------|-------|--------|------|
| [STORY-009](./epic-005-issue-41-core-correctness-fixes/story-009.md) | Label budget: soft-truncate label at 120 chars in lean/digest output | done | bug |
| [STORY-010](./epic-005-issue-41-core-correctness-fixes/story-010.md) | orient(topic=...) without domain silently drops topic — return error or run workspace-wide search | done | bug |
| [STORY-011](./epic-005-issue-41-core-correctness-fixes/story-011.md) | Misdomain check: run KNN check on all filings, not only new-domain creation | done | bug |
| [STORY-012](./epic-005-issue-41-core-correctness-fixes/story-012.md) | Staleness clock: measure transient and open-question rules from updated_at, not created_at | done | bug |
| [STORY-013](./epic-005-issue-41-core-correctness-fixes/story-013.md) | Hardcoded English keywords: move drift/placeholder keyword lists into config table | done | bug |
| [STORY-014](./epic-005-issue-41-core-correctness-fixes/story-014.md) | orient(topic=X) without domain runs workspace-wide semantic search | draft | feature |
| [STORY-015](./epic-005-issue-41-core-correctness-fixes/story-015.md) | Misdomain check: implement majority-rule to suppress false positives on correctly filed memories | done | bug |
| [STORY-016](./epic-005-issue-41-core-correctness-fixes/story-016.md) | Misdomain check: exclude batch siblings from KNN check to prevent cross-item false flags | done | bug |
| [STORY-017](./epic-005-issue-41-core-correctness-fixes/story-017.md) | remember tool description still says "new domain" for misdomain fields | done | bug |
| [STORY-018](./epic-005-issue-41-core-correctness-fixes/story-018.md) | audit(mode=orphans, digest=true) returns wrong shape when no orphans | done | bug |
| [STORY-019](./epic-005-issue-41-core-correctness-fixes/story-019.md) | Fix stale digest dropping placeholder fields; add tie-breaking and digest shape tests | done | bug |
| [STORY-020](./epic-005-issue-41-core-correctness-fixes/story-020.md) | Add review_after field to nodes — schema, remember, revise parameters | draft | feature |
| [STORY-021](./epic-005-issue-41-core-correctness-fixes/story-021.md) | Drift rule: flag nodes past their review_after date in audit(mode=stale) and stale_count | draft | feature |
| [STORY-022](./epic-005-issue-41-core-correctness-fixes/story-022.md) | revise(verified=true) — record in-place verification without content change | draft | feature |
| [STORY-023](./epic-005-issue-41-core-correctness-fixes/story-023.md) | Staleness clock: open-question rule ignores occurred_at so a revise always restarts it | done | bug |
| [STORY-026](./epic-005-issue-41-core-correctness-fixes/story-026.md) | audit(mode=stale) node_kind filter is not applied to the placeholders section | draft | bug |
| [STORY-027](./epic-005-issue-41-core-correctness-fixes/story-027.md) | Drift keyword matching: word-boundary instead of substring | draft | feature |
