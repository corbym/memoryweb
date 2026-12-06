# STORY-021: Drift rule: flag nodes past their review_after date in audit(mode=stale) and stale_count

**Type:** feature

## Goal

Issue #41 Section 2 (part 2 of 3): depends on STORY-020 (review_after column present).

Add a new FindDrift rule: a live node whose `review_after` date is in the past surfaces as a stale candidate with reason "past review_after date". Include these nodes in the `stale_count` returned by orient so agents react to the number rather than relying on recall. Optionally annotate digest lines for review_after nodes with their age since the review date (e.g. "(overdue 3d)"). Tests must cover: node with no review_after is unaffected; node with future review_after is not flagged; node with past review_after surfaces with correct reason; stale_count increments; digest line annotation present when digest=true.

## Acceptance criteria

- [ ] Define acceptance criteria
