# STORY-026: audit(mode=stale) node_kind filter is not applied to the placeholders section

**Type:** bug

## Goal

Seen live at v1.67.7: `audit(mode=stale, node_kind=transient)` returned only transient drift candidates, but its `placeholders` section held 86 entries, including `finding` and `decision` nodes. The audit tool description says the node_kind filter applies to all modes.

Confirmed in code (2026-12-07): `tools/archive.go` calls `hnd.store.FindPlaceholders(params.Domain, params.Limit+1, 30, 60, tags)`. `FindPlaceholders` (db/audit.go) takes no node-kinds argument, so the filter cannot reach it. `tools/node_kind_filter_test.go` has no placeholders assertion.

Fix: add a `nodeKinds []string` parameter to `FindPlaceholders`, apply it with `nodeKindFilter` (the same helper `FindDisconnected` uses), and pass the parsed node_kind from the audit handler. Write the failing tool test first.

## Acceptance criteria

- [ ] AC-STORY-026-82607f13: audit(mode=stale, node_kind=X) returns only placeholders whose node_kind is in X
- [ ] AC-STORY-026-6a8e3c27: audit(mode=stale) without node_kind returns the same placeholders as before
- [ ] AC-STORY-026-49451a00: go test ./... green

## Notes
