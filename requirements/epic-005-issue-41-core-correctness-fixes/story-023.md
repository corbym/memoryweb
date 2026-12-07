# STORY-023: Staleness clock: open-question rule ignores occurred_at so a revise always restarts it

**Type:** bug

## Goal

Completes STORY-012 for nodes with `occurred_at` set. Found in the v1.67.5–v1.67.7 release check.

AC-STORY-012-1b856387 says a revised open-question node does not appear in `audit(mode=stale)` "regardless of when it was created". At v1.67.7 that held only when `occurred_at` was null. Rule 4 in `FindDrift` (db/audit.go) used:

```go
((occurred_at IS NOT NULL AND occurred_at < ?) OR (occurred_at IS NULL AND COALESCE(updated_at, created_at) < ?))
```

So a node with `occurred_at` older than 30 days was flagged even if it was revised today. `TestFindDrift_OpenQuestion_RevisedWithin30Days_NotFlagged` passed only because its node had no `occurred_at`.

Decision (Matt, 2026-12-07): **Option A** — a revise always restarts the clock. Rule 4's filter becomes `COALESCE(updated_at, created_at) < ?` only; `occurred_at` plays no part in Rule 4.

Options considered and not chosen:
- Option B: clock is the later of `occurred_at` and `updated_at`, so a future-dated `occurred_at` keeps the node quiet.
- Option C: keep the code and narrow STORY-012's AC to "nodes with no occurred_at".

Accepted trade-off (same as v1.54.17 for resolved pairs): any `revise`, including a tags-only edit, bumps `updated_at` and restarts the clock.

Refs: db/audit.go Rule 4 ageFilter and the FindDrift doc comment.

## Acceptance criteria

- [x] AC-STORY-023-05de70b0: Option A is recorded in this story
- [x] AC-STORY-023-e076d790: An open-question node with occurred_at 60 days ago and updated_at today is not flagged
- [x] AC-STORY-023-6e199290: An open-question node with occurred_at and updated_at both 60 days ago is flagged
- [x] AC-STORY-023-b682e16d: An open-question node with a future occurred_at and updated_at 60 days ago is flagged (occurred_at plays no part)
- [x] AC-STORY-023-d069883f: Rule 4 and the FindDrift doc comment describe the same rule
- [x] AC-STORY-023-f5c86d37: The four STORY-012 tests still pass
- [x] AC-STORY-023-611b1674: go test ./... green

## Notes

<!-- 2026-12-07 -->
Rule 4 ageFilter is now `COALESCE(updated_at, created_at) < ?` (one bind argument instead of two). FindDrift doc comment updated for Rules 4 and 6. Three new db tests: TestFindDrift_OpenQuestion_OldOccurredAt_RevisedToday_NotFlagged, TestFindDrift_OpenQuestion_OldOccurredAt_NotRevised_Flagged, TestFindDrift_OpenQuestion_RecentOccurredAt_NotRevised_Flagged. tools/archive_test.go TestDriftStaleOpenQuestion encoded the old occurred_at rule; it now back-dates created_at/updated_at instead. The reason string "open question older than 30 days" is unchanged, because agents and AGENTS.md quote it. Recorded by hand: backlog-mcp tools were not available in this session.
