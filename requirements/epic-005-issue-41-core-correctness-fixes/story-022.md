# STORY-022: revise(verified=true) — record in-place verification without content change

**Type:** feature

## Goal

Issue #41 Section 2 (part 3 of 3): depends on STORY-020 (review_after column present) and STORY-021 (drift rule).

Add a `verified` boolean parameter to `revise`. When `verified=true`, the tool updates `updated_at` to now and writes an audit_log row with action='verified' — without requiring any content fields to change. If the node has a `review_after` set and the caller also supplies a new `review_after` in the same call, both are applied atomically. This "restarts the clock" for the Rule 6 and review_after drift rules, so a node checked and confirmed correct yesterday is no longer flagged as stale today. The tool description must explain that `verified=true` and content edits are independent and may be combined in one call. Tests: verified=true alone updates updated_at and writes audit row; verified=true with new review_after updates both; node no longer surfaces in audit(mode=stale) after verification.

## Acceptance criteria

- [ ] Define acceptance criteria
