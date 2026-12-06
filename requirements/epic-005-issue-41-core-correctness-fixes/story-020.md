# STORY-020: Add review_after field to nodes — schema, remember, revise parameters

**Type:** feature

## Goal

Issue #41 Section 2 (part 1 of 3): some memories are true until someone changes their mind; others are true until the world changes (a version number, a price, an API behaviour). The existing staleness rules cannot distinguish these. Add an optional `review_after` field that lets a node declare its own shelf life.

Add a migration with the next version number that adds `review_after TEXT` to the nodes table (nullable; ISO-8601 date or duration string such as "14d"). Update the Node struct, AddNode, UpdateNode, GetNode, and all SELECT paths to include the column. Expose `review_after` as an optional parameter on `remember` and `revise`. Duration strings ("14d", "30d") are resolved at filing time to an absolute ISO-8601 date stored in the column; the tool description documents the accepted formats. All existing behaviour is unchanged when the field is absent.

## Acceptance criteria

- [ ] Define acceptance criteria
