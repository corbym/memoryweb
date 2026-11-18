package db

import (
	"database/sql"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

// ConflictCandidate is a pair of nodes that are semantically adjacent and may
// warrant agent review for potential contradiction. The server never asserts
// these conflict — only that their embedding distance is low enough to warrant
// attention.
type ConflictCandidate struct {
	AID              string  `json:"a_id"`
	ALabel           string  `json:"a_label"`
	BID              string  `json:"b_id"`
	BLabel           string  `json:"b_label"`
	SemanticDistance float64 `json:"semantic_distance"`
	Reason           string  `json:"reason"`
}

// conflictsDomainThreshold is the cross-domain distance ceiling for the
// conflicts mode. Lower (stricter) than CandidateSimilarityFloor so cross-domain
// pairs are only surfaced when very semantically close.
const conflictsDomainThreshold = 0.3

// labelBudget is the rune limit for labels in lean/digest output. Must match
// the labelBudget constant in tools/lean.go.
const labelBudget = 120

// FindConflictCandidates returns pairs of live nodes whose embedding distance
// is below CandidateSimilarityFloor, excluding pairs that already have a
// contradicts edge between them. Same-domain pairs are preferred; cross-domain
// pairs are included only when their distance is below conflictsDomainThreshold.
// The result contains up to limit pairs. Empty slice (not nil) is returned when
// no embeddings exist.
//
// Implementation: all embeddings are loaded from SQL once, deserialized to
// []float32 in Go, then all (N*(N-1)/2) pairwise cosine distances are computed
// in pure Go. This is O(N²) arithmetic but avoids the N separate SQLite KNN
// queries that caused MCP bridge timeouts at ~1,100 live nodes — each SQLite
// round-trip incurs CGO overhead and a full-table scan, making the per-query
// approach ~60× slower than in-process Go arithmetic at N=1,000.
func (st *Store) FindConflictCandidates(domain string, limit int, tags, nodeKinds []string) ([]ConflictCandidate, error) {
	if limit <= 0 {
		limit = 10
	}
	domain = st.ResolveAlias(domain)

	if !st.vecAvailable {
		return []ConflictCandidate{}, nil
	}

	// Build adjudication-edge exclusion set. Pairs already connected by a
	// contradicts, resolved, resolved_by, or supersedes edge are suppressed.
	type pairKey struct{ a, b string }
	excluded := make(map[pairKey]bool)
	edgeRows, err := st.db.Query(
		`SELECT from_node, to_node FROM edges WHERE relationship IN ('contradicts', 'resolved', 'resolved_by', 'supersedes')`)
	if err != nil {
		return []ConflictCandidate{}, fmt.Errorf("FindConflictCandidates edges: %w", err)
	}
	for edgeRows.Next() {
		var fn, tn string
		if edgeRows.Scan(&fn, &tn) == nil {
			if fn > tn {
				fn, tn = tn, fn
			}
			excluded[pairKey{fn, tn}] = true
		}
	}
	edgeRows.Close()
	if err := edgeRows.Err(); err != nil {
		return []ConflictCandidate{}, nil
	}

	// Fetch all live, embedded nodes that match the caller's tag and node_kind
	// filters. Blobs are loaded into Go memory once; each is then deserialized
	// into a []float32 as one operand in the all-pairs cosine distance loop below.
	// Total memory is O(N × embedding size) — about 5 MB at N=1,300 with
	// 1024-dim floats, which is acceptable.
	// Domain filter is intentionally absent here: it is applied per-pair below
	// so that cross-domain pairs are included when "at least one side is in the
	// requested domain", preserving the prior semantics.
	type embeddedNode struct {
		id     string
		label  string
		domain string
		blob   []byte
	}
	fetchConds := []string{
		"n.archived_at IS NULL",
		"length(e.embedding) > 0",
	}
	fetchArgs := []interface{}{}
	fetchConds, fetchArgs = tagFilter("n.tags", tags, fetchConds, fetchArgs)
	fetchConds, fetchArgs = nodeKindFilter("n.node_kind", nodeKinds, fetchConds, fetchArgs)
	fetchQ := `SELECT n.id, n.label, n.domain, e.embedding
	           FROM nodes n
	           JOIN node_embeddings e ON e.node_id = n.id
	           WHERE ` + strings.Join(fetchConds, " AND ")
	fRows, err := st.db.Query(fetchQ, fetchArgs...)
	if err != nil {
		return []ConflictCandidate{}, nil
	}
	defer fRows.Close()
	// nodeForDistance holds only the fields the inner loop needs; the blob is
	// discarded after deserialization to avoid retaining ~4 KB per node.
	type nodeForDistance struct {
		id, label, domain string
		vec               []float32
	}
	var nodesVec []nodeForDistance
	for fRows.Next() {
		var id, label, domain string
		var blob []byte
		if err := fRows.Scan(&id, &label, &domain, &blob); err != nil {
			return nil, fmt.Errorf("FindConflictCandidates scan: %w", err)
		}
		v := blobToFloat32(blob)
		if len(v) > 0 {
			nodesVec = append(nodesVec, nodeForDistance{id, label, domain, v})
		}
	}
	if err := fRows.Err(); err != nil {
		return []ConflictCandidate{}, nil
	}
	if len(nodesVec) < 2 {
		return []ConflictCandidate{}, nil
	}

	// All-pairs cosine distance in Go. O(N²) arithmetic, but no CGO overhead
	// per pair — avoids N separate full-table-scan SQLite queries.
	// node_embeddings has node_id TEXT PRIMARY KEY, so each node appears once in
	// nodesVec; the j>i loop visits each pair exactly once and no dedup map is needed.
	// Accumulation is bounded to limit×4 pairs before sort+truncation so that a
	// densely-clustered domain with many sub-threshold pairs cannot build an
	// arbitrarily-large slice and stall on O(K²) sort.
	poolCap := limit * 4
	candidates := make([]ConflictCandidate, 0, poolCap)
outer:
	for i := range nodesVec {
		for j := i + 1; j < len(nodesVec); j++ {
			ni, nj := &nodesVec[i], &nodesVec[j]
			dist := cosineDistance(ni.vec, nj.vec)
			if dist > CandidateSimilarityFloor {
				continue
			}
			// Normalise pair to (smaller-id, larger-id).
			aID, aLabel, aDomain := ni.id, ni.label, ni.domain
			bID, bLabel, bDomain := nj.id, nj.label, nj.domain
			if aID > bID {
				aID, aLabel, aDomain, bID, bLabel, bDomain = bID, bLabel, bDomain, aID, aLabel, aDomain
			}
			key := pairKey{aID, bID}
			if excluded[key] {
				continue
			}
			// Cross-domain pairs need to be very semantically close.
			if aDomain != bDomain && dist > conflictsDomainThreshold {
				continue
			}
			// Domain filter: at least one node in the pair must belong to the
			// requested domain (mirrors the previous "(n1.domain=? OR n2.domain=?)"
			// self-join semantics).
			if domain != "" && aDomain != domain && bDomain != domain {
				continue
			}
			candidates = append(candidates, ConflictCandidate{
				AID:              aID,
				ALabel:           aLabel,
				BID:              bID,
				BLabel:           bLabel,
				SemanticDistance: dist,
				Reason:           "semantically adjacent — agent adjudicates whether these conflict",
			})
			if len(candidates) >= poolCap {
				break outer
			}
		}
	}

	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].SemanticDistance < candidates[j].SemanticDistance
	})
	if len(candidates) > limit {
		candidates = candidates[:limit]
	}
	return candidates, nil
}

// blobToFloat32 decodes a little-endian IEEE 754 float32 byte blob as produced
// by vec.SerializeFloat32. Returns nil for malformed input.
func blobToFloat32(b []byte) []float32 {
	if len(b)%4 != 0 {
		return nil
	}
	v := make([]float32, len(b)/4)
	for i := range v {
		v[i] = math.Float32frombits(
			uint32(b[i*4]) | uint32(b[i*4+1])<<8 | uint32(b[i*4+2])<<16 | uint32(b[i*4+3])<<24,
		)
	}
	return v
}

// cosineDistance returns 1 - cos(a, b). Returns 1.0 (maximum distance) for
// zero-magnitude vectors, mismatched lengths, or non-finite inputs.
func cosineDistance(a, b []float32) float64 {
	if len(a) != len(b) || len(a) == 0 {
		return 1.0
	}
	var dot, normA, normB float64
	for i := range a {
		ai := float64(a[i])
		bi := float64(b[i])
		dot += ai * bi
		normA += ai * ai
		normB += bi * bi
	}
	denom := math.Sqrt(normA * normB)
	if denom == 0 {
		return 1.0
	}
	result := 1.0 - dot/denom
	if math.IsNaN(result) || math.IsInf(result, 0) {
		return 1.0
	}
	if result < 0 {
		return 0
	}
	return result
}

// DriftCandidate is a node flagged as potentially stale or conflicting.
type DriftCandidate struct {
	Node          Node   `json:"node"`
	ConflictsWith *Node  `json:"conflicts_with,omitempty"`
	Reason        string `json:"reason"`
	EdgeCount     int    `json:"edge_count"` // total edges (from + to) incident to this node
}

// ── drift detection ───────────────────────────────────────────────────────────

// FindDrift returns nodes that may be stale, contradicted, or superseded.
// Rules are applied in order; the first match per node wins:
//  1. Contradiction: connected by a "contradicts" edge.
//  2. Shadow domain: live node filed under a registered alias name (unreachable by
//     domain-scoped reads) — runs early so limit truncation does not hide data-loss rows.
//  3. Superseded label: contains "old", "deprecated", "replaced", "legacy", "previous".
//  4. Stale open question: contains open-question keywords and is older than 30 days.
//  5. Duplicate label: identical lowercased label in the same domain.
//  6. Transient node older than 7 days.
//  7. Standing node with fewer than 2 inbound edges and older than 30 days.
//  8. Connected placeholder whose target appears resolved.
func (st *Store) FindDrift(domain string, limit int, tags, nodeKinds []string, memoryID string, depth int) ([]DriftCandidate, error) {
	if limit <= 0 {
		limit = 10
	}
	domain = st.ResolveAlias(domain)

	var out []DriftCandidate
	seen := make(map[string]bool)

	add := func(n Node, cw *Node, reason string) {
		if !seen[n.ID] {
			seen[n.ID] = true
			out = append(out, DriftCandidate{Node: n, ConflictsWith: cw, Reason: reason})
		}
	}

	var err error

	// ── Rule 1: contradicts edges (excluding pairs with resolution edges) ────────
	// A pair is considered resolved when a resolved, resolved_by, or supersedes
	// edge connects the two contradicting nodes specifically, in either
	// direction (from either node to the other — "A supersedes B" and "B
	// resolved_by A" are both valid resolution phrasings). This implements
	// Option A from the story: the resolution is expressed as a graph action
	// (an additional edge), not a new DB column. Checking both directions and
	// requiring the edge to connect this exact pair (not an unrelated third
	// node) avoids both under- and over-excluding contradicts pairs. 'resolved'
	// is Recordari's canonical resolution relationship name, taught by the
	// shared recordari skill document — accepted here alongside memoryweb's
	// own resolved_by/supersedes so the same skill guidance works on both
	// products.
	// Timestamp guard: the resolution edge only suppresses the pair when it was
	// created at or after the last update to both nodes (r.created_at >= a/b.updated_at).
	// If either node is revised after the resolution, the anti-join returns no rows,
	// re-surfacing the pair for re-review. Accepted false-positive: any revise() call
	// (including tag-only) bumps updated_at and lifts suppression.
	rows, err := st.db.Query(`
		SELECT a.id, a.label, a.description, a.why_matters, a.domain,
		       a.created_at, a.updated_at, a.occurred_at, a.archived_at, a.tags, a.node_kind,
		       b.id, b.label, b.description, b.why_matters, b.domain,
		       b.created_at, b.updated_at, b.occurred_at, b.archived_at, b.tags, b.node_kind
		FROM edges e
		JOIN nodes a ON a.id = e.from_node AND a.archived_at IS NULL
		JOIN nodes b ON b.id = e.to_node   AND b.archived_at IS NULL
		WHERE e.relationship = 'contradicts'
		  AND NOT EXISTS (
		      SELECT 1 FROM edges r
		       WHERE r.relationship IN ('resolved', 'resolved_by', 'supersedes')
		         AND (
		             (r.from_node = a.id AND r.to_node = b.id) OR
		             (r.from_node = b.id AND r.to_node = a.id)
		         )
		         AND r.created_at >= a.updated_at
		         AND r.created_at >= b.updated_at
		  )`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var (
			aID, aLabel, aDesc, aWhy, aDomain string
			aCreated, aUpdated                time.Time
			aOA, aAA                          sql.NullTime
			aTags                             string
			aNodeKind                         string
			bID, bLabel, bDesc, bWhy, bDomain string
			bCreated, bUpdated                time.Time
			bOA, bAA                          sql.NullTime
			bTags                             string
			bNodeKind                         string
		)
		if err := rows.Scan(
			&aID, &aLabel, &aDesc, &aWhy, &aDomain, &aCreated, &aUpdated, &aOA, &aAA, &aTags, &aNodeKind,
			&bID, &bLabel, &bDesc, &bWhy, &bDomain, &bCreated, &bUpdated, &bOA, &bAA, &bTags, &bNodeKind,
		); err != nil {
			rows.Close()
			return nil, err
		}
		a := Node{ID: aID, Label: aLabel, Description: aDesc, WhyMatters: aWhy, Domain: aDomain, CreatedAt: aCreated, UpdatedAt: aUpdated, Tags: aTags, NodeKind: aNodeKind}
		a.OccurredAt = nullTimeToPtr(aOA)
		a.ArchivedAt = nullTimeToPtr(aAA)
		b := Node{ID: bID, Label: bLabel, Description: bDesc, WhyMatters: bWhy, Domain: bDomain, CreatedAt: bCreated, UpdatedAt: bUpdated, Tags: bTags, NodeKind: bNodeKind}
		b.OccurredAt = nullTimeToPtr(bOA)
		b.ArchivedAt = nullTimeToPtr(bAA)
		if domain == "" || a.Domain == domain {
			bc := b
			add(a, &bc, "explicitly marked as contradicting each other")
		}
		if domain == "" || b.Domain == domain {
			ac := a
			add(b, &ac, "explicitly marked as contradicting each other")
		}
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return nil, err
	}

	// ── Rule 2: shadow domain rows (filed under alias name, not canonical) ─────
	var rowsShadow *sql.Rows
	if domain != "" {
		rowsShadow, err = st.db.Query(
			`SELECT n.id, n.label, n.description, n.why_matters, n.domain,
			        n.created_at, n.updated_at, n.occurred_at, n.archived_at, n.tags, n.node_kind,
			        da.domain AS canonical_domain
			 FROM nodes n
			 JOIN domain_aliases da ON da.alias = n.domain
			 WHERE n.archived_at IS NULL AND da.domain = ?`,
			domain)
	} else {
		rowsShadow, err = st.db.Query(
			`SELECT n.id, n.label, n.description, n.why_matters, n.domain,
			        n.created_at, n.updated_at, n.occurred_at, n.archived_at, n.tags, n.node_kind,
			        da.domain AS canonical_domain
			 FROM nodes n
			 JOIN domain_aliases da ON da.alias = n.domain
			 WHERE n.archived_at IS NULL`)
	}
	if err != nil {
		return nil, err
	}
	for rowsShadow.Next() {
		var n Node
		var occurredAt, archivedAt sql.NullTime
		var canonical string
		if err := rowsShadow.Scan(&n.ID, &n.Label, &n.Description, &n.WhyMatters, &n.Domain,
			&n.CreatedAt, &n.UpdatedAt, &occurredAt, &archivedAt, &n.Tags, &n.NodeKind, &canonical); err != nil {
			rowsShadow.Close()
			return nil, err
		}
		n.OccurredAt = nullTimeToPtr(occurredAt)
		n.ArchivedAt = nullTimeToPtr(archivedAt)
		add(n, nil, fmt.Sprintf("filed under alias domain %q (canonical: %q) — unreachable by domain-scoped reads; revise domain to canonical", n.Domain, canonical))
	}
	rowsShadow.Close()
	if err = rowsShadow.Err(); err != nil {
		return nil, err
	}

	// ── Rule 3: superseded labels ─────────────────────────────────────────────
	const supersededKW = `(LOWER(label) LIKE '%old%' OR LOWER(label) LIKE '%deprecated%' OR ` +
		`LOWER(label) LIKE '%replaced%' OR LOWER(label) LIKE '%legacy%' OR LOWER(label) LIKE '%previous%')`
	var rows2 *sql.Rows
	if domain != "" {
		rows2, err = st.db.Query(
			`SELECT id, label, description, why_matters, domain, created_at, updated_at, occurred_at, archived_at, tags, node_kind `+
				`FROM nodes WHERE archived_at IS NULL AND domain = ? AND `+supersededKW, domain)
	} else {
		rows2, err = st.db.Query(
			`SELECT id, label, description, why_matters, domain, created_at, updated_at, occurred_at, archived_at, tags, node_kind ` +
				`FROM nodes WHERE archived_at IS NULL AND ` + supersededKW)
	}
	if err != nil {
		return nil, err
	}
	for rows2.Next() {
		n, err := scanNodeRow(rows2)
		if err != nil {
			rows2.Close()
			return nil, err
		}
		add(n, nil, "label suggests this may be superseded")
	}
	rows2.Close()
	if err = rows2.Err(); err != nil {
		return nil, err
	}

	// ── Rule 4: stale open questions ──────────────────────────────────────────
	cutoff30 := time.Now().UTC().AddDate(0, 0, -30)
	const staleKW = `(LOWER(label) LIKE '%open question%' OR LOWER(label) LIKE '%unresolved%' OR ` +
		`LOWER(label) LIKE '%tbd%' OR LOWER(label) LIKE '%todo%' OR ` +
		`LOWER(description) LIKE '%open question%' OR LOWER(description) LIKE '%unresolved%' OR ` +
		`LOWER(description) LIKE '%tbd%' OR LOWER(description) LIKE '%todo%')`
	const ageFilter = `((occurred_at IS NOT NULL AND occurred_at < ?) OR (occurred_at IS NULL AND COALESCE(updated_at, created_at) < ?))`
	var rows3 *sql.Rows
	if domain != "" {
		rows3, err = st.db.Query(
			`SELECT id, label, description, why_matters, domain, created_at, updated_at, occurred_at, archived_at, tags, node_kind `+
				`FROM nodes WHERE archived_at IS NULL AND domain = ? AND `+staleKW+` AND `+ageFilter,
			domain, cutoff30, cutoff30)
	} else {
		rows3, err = st.db.Query(
			`SELECT id, label, description, why_matters, domain, created_at, updated_at, occurred_at, archived_at, tags, node_kind `+
				`FROM nodes WHERE archived_at IS NULL AND `+staleKW+` AND `+ageFilter,
			cutoff30, cutoff30)
	}
	if err != nil {
		return nil, err
	}
	for rows3.Next() {
		n, err := scanNodeRow(rows3)
		if err != nil {
			rows3.Close()
			return nil, err
		}
		add(n, nil, "open question older than 30 days")
	}
	rows3.Close()
	if err = rows3.Err(); err != nil {
		return nil, err
	}

	// ── Rule 5: duplicate labels ──────────────────────────────────────────────
	const dupExists = `EXISTS (SELECT 1 FROM nodes n2 WHERE n2.archived_at IS NULL ` +
		`AND n2.domain = nodes.domain AND LOWER(n2.label) = LOWER(nodes.label) AND n2.id != nodes.id)`
	var rows4 *sql.Rows
	if domain != "" {
		rows4, err = st.db.Query(
			`SELECT id, label, description, why_matters, domain, created_at, updated_at, occurred_at, archived_at, tags, node_kind `+
				`FROM nodes WHERE archived_at IS NULL AND domain = ? AND `+dupExists, domain)
	} else {
		rows4, err = st.db.Query(
			`SELECT id, label, description, why_matters, domain, created_at, updated_at, occurred_at, archived_at, tags, node_kind ` +
				`FROM nodes WHERE archived_at IS NULL AND ` + dupExists)
	}
	if err != nil {
		return nil, err
	}
	for rows4.Next() {
		n, err := scanNodeRow(rows4)
		if err != nil {
			rows4.Close()
			return nil, err
		}
		add(n, nil, "possible duplicate of newer node")
	}
	rows4.Close()
	if err = rows4.Err(); err != nil {
		return nil, err
	}

	// ── Rule 6: transient nodes older than 7 days ─────────────────────────────
	cutoff7 := time.Now().UTC().AddDate(0, 0, -7)
	var rows5 *sql.Rows
	if domain != "" {
		rows5, err = st.db.Query(
			`SELECT id, label, description, why_matters, domain, created_at, updated_at, occurred_at, archived_at, tags, node_kind `+
				`FROM nodes WHERE archived_at IS NULL AND domain = ? AND node_kind = 'transient' AND COALESCE(updated_at, created_at) < ?`,
			domain, cutoff7)
	} else {
		rows5, err = st.db.Query(
			`SELECT id, label, description, why_matters, domain, created_at, updated_at, occurred_at, archived_at, tags, node_kind `+
				`FROM nodes WHERE archived_at IS NULL AND node_kind = 'transient' AND COALESCE(updated_at, created_at) < ?`,
			cutoff7)
	}
	if err != nil {
		return nil, err
	}
	for rows5.Next() {
		n, err := scanNodeRow(rows5)
		if err != nil {
			rows5.Close()
			return nil, err
		}
		add(n, nil, "transient node older than 7 days — consider archiving once the related work is complete")
	}
	rows5.Close()
	if err = rows5.Err(); err != nil {
		return nil, err
	}

	// ── Rule 7: standing nodes with low inbound edge count older than 30 days ──
	cutoff30standing := time.Now().UTC().AddDate(0, 0, -30)
	var rows6 *sql.Rows
	if domain != "" {
		rows6, err = st.db.Query(
			`SELECT n.id, n.label, n.description, n.why_matters, n.domain,
			        n.created_at, n.updated_at, n.occurred_at, n.archived_at, n.tags, n.node_kind,
			        COUNT(e.id) AS inbound_count
			 FROM nodes n
			 LEFT JOIN edges e ON e.to_node = n.id
			 WHERE n.archived_at IS NULL
			   AND n.node_kind = 'standing'
			   AND n.created_at < ?
			   AND n.domain = ?
			 GROUP BY n.id
			 HAVING inbound_count < 2`,
			cutoff30standing, domain)
	} else {
		rows6, err = st.db.Query(
			`SELECT n.id, n.label, n.description, n.why_matters, n.domain,
			        n.created_at, n.updated_at, n.occurred_at, n.archived_at, n.tags, n.node_kind,
			        COUNT(e.id) AS inbound_count
			 FROM nodes n
			 LEFT JOIN edges e ON e.to_node = n.id
			 WHERE n.archived_at IS NULL
			   AND n.node_kind = 'standing'
			   AND n.created_at < ?
			 GROUP BY n.id
			 HAVING inbound_count < 2`,
			cutoff30standing)
	}
	if err != nil {
		return nil, err
	}
	nodes6, err := scanRows(rows6, func(r *sql.Rows) (Node, error) {
		var n Node
		var occurredAt, archivedAt sql.NullTime
		var inboundCount int
		if err := r.Scan(&n.ID, &n.Label, &n.Description, &n.WhyMatters, &n.Domain,
			&n.CreatedAt, &n.UpdatedAt, &occurredAt, &archivedAt, &n.Tags, &n.NodeKind, &inboundCount); err != nil {
			return Node{}, err
		}
		n.OccurredAt = nullTimeToPtr(occurredAt)
		n.ArchivedAt = nullTimeToPtr(archivedAt)
		return n, nil
	})
	rows6.Close()
	if err != nil {
		return nil, err
	}
	for _, node := range nodes6 {
		add(node, nil, "standing rule with low connection count — may not be in use")
	}

	// ── Rule 8: connected placeholder whose target appears resolved ──────────────
	// A candidate matches when ALL of:
	//   a) node_kind='goal' OR label contains "Story needed:", "TODO:", or "Placeholder:" (case-insensitive)
	//   b) Has at least one outbound edge (connects_to OR led_to) to a node whose
	//      label OR description contains a completion signal
	//   c) The placeholder node's own label/description does NOT itself contain a completion signal
	const completionSignals = `(LOWER(n2.label) LIKE '%complete%' OR LOWER(n2.label) LIKE '%shipped%' OR ` +
		`LOWER(n2.label) LIKE '%resolved%' OR LOWER(n2.label) LIKE '%done%' OR LOWER(n2.label) LIKE '%closed%' OR ` +
		`LOWER(n2.description) LIKE '%complete%' OR LOWER(n2.description) LIKE '%shipped%' OR ` +
		`LOWER(n2.description) LIKE '%resolved%' OR LOWER(n2.description) LIKE '%done%' OR LOWER(n2.description) LIKE '%closed%')`
	const phKindOrLabel = `(n.node_kind = 'goal' OR LOWER(n.label) LIKE '%story needed:%' OR ` +
		`LOWER(n.label) LIKE '%todo:%' OR LOWER(n.label) LIKE '%placeholder:%')`
	const phNoSelfSignal = `NOT (LOWER(n.label) LIKE '%complete%' OR LOWER(n.label) LIKE '%shipped%' OR ` +
		`LOWER(n.label) LIKE '%resolved%' OR LOWER(n.label) LIKE '%done%' OR LOWER(n.label) LIKE '%closed%' OR ` +
		`LOWER(n.description) LIKE '%complete%' OR LOWER(n.description) LIKE '%shipped%' OR ` +
		`LOWER(n.description) LIKE '%resolved%' OR LOWER(n.description) LIKE '%done%' OR LOWER(n.description) LIKE '%closed%')`
	const hasResolvingOutbound = `EXISTS (
		SELECT 1 FROM edges e7
		JOIN nodes n2 ON n2.id = e7.to_node AND n2.archived_at IS NULL
		WHERE e7.from_node = n.id
		  AND (e7.relationship = 'connects_to' OR e7.relationship = 'led_to' OR e7.relationship = 'leads_to')
		  AND ` + completionSignals + `)`

	var rows7 *sql.Rows
	if domain != "" {
		rows7, err = st.db.Query(
			`SELECT n.id, n.label, n.description, n.why_matters, n.domain,
			        n.created_at, n.updated_at, n.occurred_at, n.archived_at, n.tags, n.node_kind
			 FROM nodes n
			 WHERE n.archived_at IS NULL
			   AND n.domain = ?
			   AND `+phKindOrLabel+`
			   AND `+phNoSelfSignal+`
			   AND `+hasResolvingOutbound,
			domain)
	} else {
		rows7, err = st.db.Query(
			`SELECT n.id, n.label, n.description, n.why_matters, n.domain,
			        n.created_at, n.updated_at, n.occurred_at, n.archived_at, n.tags, n.node_kind
			 FROM nodes n
			 WHERE n.archived_at IS NULL
			   AND ` + phKindOrLabel + `
			   AND ` + phNoSelfSignal + `
			   AND ` + hasResolvingOutbound)
	}
	if err != nil {
		return nil, err
	}
	for rows7.Next() {
		n, err := scanNodeRow(rows7)
		if err != nil {
			rows7.Close()
			return nil, err
		}
		add(n, nil, "connected placeholder — target appears resolved; revise or archive placeholder")
	}
	rows7.Close()
	if err = rows7.Err(); err != nil {
		return nil, err
	}

	// ── Rule 9: connected-stale (all edge endpoints archived) ────────────────
	// A live, non-transient node whose every connected neighbour has been
	// archived is no longer reachable through the live graph — it is orphaned
	// by attrition. It must have ≥1 edge (otherwise FindDisconnected catches it)
	// but no live node on the other end of any of those edges.
	var rows8 *sql.Rows
	if domain != "" {
		rows8, err = st.db.Query(
			`SELECT id, label, description, why_matters, domain, created_at, updated_at, occurred_at, archived_at, tags, node_kind
			 FROM nodes n
			 WHERE archived_at IS NULL
			   AND node_kind != 'transient'
			   AND domain = ?
			   AND EXISTS (SELECT 1 FROM edges e WHERE e.from_node = n.id OR e.to_node = n.id)
			   AND NOT EXISTS (
			       SELECT 1 FROM edges e
			       JOIN nodes n2 ON n2.id = CASE WHEN e.from_node = n.id THEN e.to_node ELSE e.from_node END
			       WHERE (e.from_node = n.id OR e.to_node = n.id)
			         AND n2.archived_at IS NULL
			   )`,
			domain)
	} else {
		rows8, err = st.db.Query(
			`SELECT id, label, description, why_matters, domain, created_at, updated_at, occurred_at, archived_at, tags, node_kind
			 FROM nodes n
			 WHERE archived_at IS NULL
			   AND node_kind != 'transient'
			   AND EXISTS (SELECT 1 FROM edges e WHERE e.from_node = n.id OR e.to_node = n.id)
			   AND NOT EXISTS (
			       SELECT 1 FROM edges e
			       JOIN nodes n2 ON n2.id = CASE WHEN e.from_node = n.id THEN e.to_node ELSE e.from_node END
			       WHERE (e.from_node = n.id OR e.to_node = n.id)
			         AND n2.archived_at IS NULL
			   )`)
	}
	if err != nil {
		return nil, err
	}
	for rows8.Next() {
		n, err := scanNodeRow(rows8)
		if err != nil {
			rows8.Close()
			return nil, err
		}
		add(n, nil, "connected-stale: all connected neighbours have been archived")
	}
	rows8.Close()
	if err = rows8.Err(); err != nil {
		return nil, err
	}

	// Post-filter by neighbourhood (memory_id scoping).
	if memoryID != "" {
		allowedIDs, _, err := st.neighbourhoodIDs(memoryID, depth)
		if err != nil {
			return nil, err
		}
		allowed := make(map[string]bool, len(allowedIDs))
		for _, id := range allowedIDs {
			allowed[id] = true
		}
		out = filter(out, func(c DriftCandidate) bool { return allowed[c.Node.ID] })
	}

	// Post-filter by tags (whole-word OR match).
	if len(tags) > 0 {
		out = filter(out, func(c DriftCandidate) bool { return nodeMatchesTags(c.Node.Tags, tags) })
	}

	// Post-filter by node_kind (OR match).
	if len(nodeKinds) > 0 {
		out = filter(out, func(c DriftCandidate) bool { return nodeMatchesNodeKind(c.Node.NodeKind, nodeKinds) })
	}

	if len(out) > limit {
		out = out[:limit]
	}

	// Enrich each candidate with its total edge count (from + to).
	if len(out) > 0 {
		ids := mapSlice(out, func(c DriftCandidate) string { return c.Node.ID })
		placeholders, placeholderArgs := inClause(ids)
		args := append(placeholderArgs, placeholderArgs...)
		ecRows, ecErr := st.db.Query(
			`SELECT id_val, COUNT(*) FROM (`+
				`SELECT from_node AS id_val FROM edges WHERE from_node IN (`+placeholders+`) `+
				`UNION ALL `+
				`SELECT to_node AS id_val FROM edges WHERE to_node IN (`+placeholders+`)`+
				`) GROUP BY id_val`,
			args...,
		)
		if ecErr == nil {
			counts := make(map[string]int)
			for ecRows.Next() {
				var id string
				var cnt int
				if ecRows.Scan(&id, &cnt) == nil {
					counts[id] = cnt
				}
			}
			ecRows.Close()
			for i := range out {
				out[i].EdgeCount = counts[out[i].Node.ID]
			}
		}
	}

	return out, nil
}

// PlaceholderCandidate is a connected live node whose label or node_kind signals
// it is an unresolved placeholder (TBD, open question, stale issue/goal).
type PlaceholderCandidate struct {
	Node
	AgeDays         int    `json:"age_days"`
	ConnectionCount int    `json:"connection_count"`
	Reason          string `json:"reason"`
}

// FindPlaceholders returns connected live nodes whose label or node_kind signals
// they are unresolved placeholders, ordered by age descending.
// staleIssueDays: issue node_kind with no occurred_at older than this many days.
// staleGoalDays: goal node_kind with no resolution edge older than this many days.
func (st *Store) FindPlaceholders(domain string, limit, staleIssueDays, staleGoalDays int, tags []string) ([]PlaceholderCandidate, error) {
	if limit <= 0 {
		limit = 10
	}
	domain = st.ResolveAlias(domain)

	query := `
WITH edge_counts AS (
    SELECT node_id, COUNT(*) AS cnt
    FROM (
        SELECT from_node AS node_id FROM edges
        UNION ALL
        SELECT to_node   AS node_id FROM edges
    )
    GROUP BY node_id
)
SELECT n.id, n.label, n.description, n.why_matters, n.domain,
       n.created_at, n.updated_at, n.occurred_at, n.archived_at, n.tags, n.node_kind,
       ec.cnt AS connection_count,
       CAST((julianday('now') - julianday(COALESCE(n.occurred_at, n.created_at))) AS INTEGER) AS age_days
FROM nodes n
JOIN edge_counts ec ON ec.node_id = n.id
WHERE n.archived_at IS NULL
  AND (? = '' OR n.domain = ?)
  AND ec.cnt >= 1
  AND (
        LOWER(n.label) LIKE '%tbd%'
     OR LOWER(n.label) LIKE '%todo%'
     OR LOWER(n.label) LIKE '%fixme%'
     OR LOWER(n.label) LIKE '%open question%'
     OR LOWER(n.label) LIKE '%pending%'
     OR LOWER(n.label) LIKE '%placeholder%'
     OR LOWER(n.label) LIKE '%decide%'
     OR (n.node_kind = 'issue' AND n.occurred_at IS NULL
         AND CAST((julianday('now') - julianday(n.created_at)) AS INTEGER) > ?)
     OR (n.node_kind = 'goal'
         AND CAST((julianday('now') - julianday(COALESCE(n.occurred_at, n.created_at))) AS INTEGER) > ?
         AND NOT EXISTS (
             SELECT 1 FROM edges e
             WHERE (e.from_node = n.id OR e.to_node = n.id)
               AND e.relationship IN ('led_to', 'resolved', 'resolved_by')
         ))
  )
ORDER BY age_days DESC
LIMIT ?`

	rows, err := st.db.Query(query, domain, domain, staleIssueDays, staleGoalDays, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []PlaceholderCandidate
	for rows.Next() {
		var n Node
		var occurredAt, archivedAt sql.NullTime
		var connCount, ageDays int
		if err := rows.Scan(
			&n.ID, &n.Label, &n.Description, &n.WhyMatters, &n.Domain,
			&n.CreatedAt, &n.UpdatedAt, &occurredAt, &archivedAt, &n.Tags, &n.NodeKind,
			&connCount, &ageDays,
		); err != nil {
			return nil, err
		}
		n.OccurredAt = nullTimeToPtr(occurredAt)
		n.ArchivedAt = nullTimeToPtr(archivedAt)
		reason := placeholderReason(n, ageDays, connCount)
		out = append(out, PlaceholderCandidate{Node: n, AgeDays: ageDays, ConnectionCount: connCount, Reason: reason})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(tags) > 0 {
		out = filter(out, func(c PlaceholderCandidate) bool { return nodeMatchesTags(c.Node.Tags, tags) })
	}
	return out, nil
}

func placeholderReason(n Node, ageDays, connCount int) string {
	label := strings.ToLower(n.Label)
	for _, kw := range []string{"tbd", "todo", "fixme", "open question", "pending", "placeholder", "decide"} {
		if strings.Contains(label, kw) {
			return fmt.Sprintf("placeholder keyword %q in label, %d days old, %d connections", kw, ageDays, connCount)
		}
	}
	if n.NodeKind == "issue" && n.OccurredAt == nil {
		return fmt.Sprintf("stale issue (no occurred_at), %d days old, %d connections", ageDays, connCount)
	}
	if n.NodeKind == "goal" {
		return fmt.Sprintf("unresolved goal, %d days old, %d connections", ageDays, connCount)
	}
	return fmt.Sprintf("placeholder pattern, %d days old, %d connections", ageDays, connCount)
}

// CountStaleDrift returns the number of live nodes that would be surfaced by
// audit(mode=stale) — i.e. the union of all FindDrift rules. Used to populate
// the stale_count field in the orient response.
func (st *Store) CountStaleDrift(domain string) (int, error) {
	candidates, err := st.FindDrift(domain, 1000, nil, nil, "", 2)
	if err != nil {
		return 0, err
	}
	return len(candidates), nil
}

// FindDisconnected returns live, non-transient nodes that have no edges
// (neither as from_node nor as to_node), optionally scoped to a domain.
// limit caps results (default 50 when limit <= 0); query fetches limit+1 rows.
func (st *Store) FindDisconnected(domain string, tags, nodeKinds []string, limit int) ([]Node, error) {
	if limit <= 0 {
		limit = 50
	}
	domain = st.ResolveAlias(domain)

	conds := []string{
		"archived_at IS NULL",
		"node_kind != 'transient'",
		"id NOT IN (SELECT from_node FROM edges UNION SELECT to_node FROM edges)",
	}
	args := []interface{}{}

	if domain != "" {
		conds = append(conds, "domain = ?")
		args = append(args, domain)
	}
	conds, args = tagFilter("tags", tags, conds, args)
	conds, args = nodeKindFilter("node_kind", nodeKinds, conds, args)
	args = append(args, limit+1)

	query := "SELECT id, label, description, why_matters, domain, created_at, updated_at, occurred_at, archived_at, tags, node_kind FROM nodes WHERE " +
		strings.Join(conds, " AND ") + " ORDER BY created_at DESC LIMIT ?"

	rows, err := st.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	return scanNodeRows(rows)
}

// KindCoverageResult is the store-layer result for audit(mode=kind_coverage).
// The audit tool maps MigrationCandidates to lean entries before responding.
type KindCoverageResult struct {
	TotalNodes          int            `json:"total_nodes"`
	ByKind              map[string]int `json:"by_kind"`
	LegacyDominantPct   float64        `json:"legacy_dominant_pct"`
	MigrationCandidates []Node         `json:"migration_candidates"`
	ResultsTruncated    bool           `json:"results_truncated"`
}

var findingKindPatterns = []string{
	"found that", "observed", "confirmed", "verified", "discovered", "measured", "demonstrated",
}
var issueKindPatterns = []string{
	"should we", "unclear whether", "open question", "unknown whether", "do we need",
}

func textMatchesAnyPattern(text string, patterns []string) bool {
	lower := strings.ToLower(text)
	for _, p := range patterns {
		if strings.Contains(lower, p) {
			return true
		}
	}
	return false
}

func kindMigrationPatternSQL() string {
	allPatterns := append(append([]string{}, findingKindPatterns...), issueKindPatterns...)
	var parts []string
	for _, p := range allPatterns {
		like := "'%" + strings.ReplaceAll(p, "'", "''") + "%'"
		parts = append(parts, fmt.Sprintf(
			"(LOWER(label) LIKE %s OR LOWER(description) LIKE %s OR LOWER(why_matters) LIKE %s)",
			like, like, like,
		))
	}
	return "(" + strings.Join(parts, " OR ") + ")"
}

// FindKindCoverage returns per-kind counts, legacy-dominance measure, and
// migration candidates for nodes whose node_kind looks stale relative to text.
func (st *Store) FindKindCoverage(domain string, limit int, tags, nodeKinds []string) (KindCoverageResult, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}
	domain = st.ResolveAlias(domain)

	conds := []string{"archived_at IS NULL"}
	args := []interface{}{}
	if domain != "" {
		conds = append(conds, "domain = ?")
		args = append(args, domain)
	}
	conds, args = tagFilter("tags", tags, conds, args)
	conds, args = nodeKindFilter("node_kind", nodeKinds, conds, args)

	rows, err := st.db.Query(
		`SELECT node_kind, COUNT(*) FROM nodes WHERE `+strings.Join(conds, " AND ")+` GROUP BY node_kind`,
		args...,
	)
	if err != nil {
		return KindCoverageResult{}, err
	}
	defer rows.Close()

	byKind := map[string]int{}
	total := 0
	legacy := 0
	for rows.Next() {
		var kind string
		var count int
		if err := rows.Scan(&kind, &count); err != nil {
			return KindCoverageResult{}, err
		}
		if kind == "" {
			kind = "decision"
		}
		byKind[kind] = count
		total += count
		if kind == "decision" || kind == "standing" {
			legacy += count
		}
	}
	if err := rows.Err(); err != nil {
		return KindCoverageResult{}, err
	}
	if byKind == nil {
		byKind = map[string]int{}
	}

	legacyPct := 0.0
	if total > 0 {
		legacyPct = float64(legacy) / float64(total) * 100
	}

	candidateConds := append([]string{}, conds...)
	candidateConds = append(candidateConds, fmt.Sprintf("((node_kind = 'decision' AND %s) OR length(label) > %d)", kindMigrationPatternSQL(), labelBudget))
	candidateArgs := append([]interface{}{}, args...)
	candidateArgs = append(candidateArgs, limit+1)
	candidateQ := `SELECT id, label, description, why_matters, domain, created_at, updated_at, occurred_at, archived_at, tags, node_kind
		FROM nodes WHERE ` + strings.Join(candidateConds, " AND ") + ` ORDER BY updated_at DESC LIMIT ?`
	cRows, err := st.db.Query(candidateQ, candidateArgs...)
	if err != nil {
		return KindCoverageResult{}, err
	}
	defer cRows.Close()

	candidates, err := scanNodeRows(cRows)
	if err != nil {
		return KindCoverageResult{}, err
	}
	if candidates == nil {
		candidates = []Node{}
	}
	truncated := len(candidates) > limit
	if truncated {
		candidates = candidates[:limit]
	}

	return KindCoverageResult{
		TotalNodes:          total,
		ByKind:              byKind,
		LegacyDominantPct:   legacyPct,
		MigrationCandidates: candidates,
		ResultsTruncated:    truncated,
	}, nil
}
