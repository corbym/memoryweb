package db_test

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/corbym/memoryweb/db"
)

// TestFindConflictCandidates_PairIDsAreDistinct guards against the pair-
// normalisation swap collapsing a_id and b_id into the same value.
func TestFindConflictCandidates_PairIDsAreDistinct(t *testing.T) {
	s := newStore(t)
	a := mustAddNode(t, s, "Node one marker-pair-a", "conf-pair-domain")
	b := mustAddNode(t, s, "Node two marker-pair-b", "conf-pair-domain")

	sharedVec := makeDenseVector(100)
	withFakeEmbeddings(t, map[string][]float32{
		"marker-pair-a": sharedVec,
		"marker-pair-b": sharedVec, // identical embedding → distance 0
	})
	if _, err := s.BackfillEmbeddings(nil); err != nil {
		t.Fatalf("BackfillEmbeddings: %v", err)
	}

	candidates, err := s.FindConflictCandidates("conf-pair-domain", 10, nil, nil)
	if err != nil {
		t.Fatalf("FindConflictCandidates: %v", err)
	}
	if len(candidates) != 1 {
		t.Fatalf("expected exactly 1 candidate pair for 2 identical-embedding nodes, got %d: %+v", len(candidates), candidates)
	}
	c := candidates[0]
	if c.AID == c.BID {
		t.Errorf("self-pair detected: a_id == b_id == %s", c.AID)
	}
	gotIDs := map[string]bool{c.AID: true, c.BID: true}
	if !gotIDs[a.ID] || !gotIDs[b.ID] {
		t.Errorf("expected candidate pair to reference both %s and %s, got a_id=%s b_id=%s", a.ID, b.ID, c.AID, c.BID)
	}
}

// TestFindConflictCandidates_ExcludesResolvedPairs guards against
// FindConflictCandidates having no resolved_by/supersedes exclusion at all.
// Per the story ("exists between the contradicting nodes"), the resolution
// edge connects the two contradicting nodes directly.
func TestFindConflictCandidates_ExcludesResolvedPairs(t *testing.T) {
	s := newStore(t)
	a := mustAddNode(t, s, "Cap the pool at 20 marker-res-a", "conf-res-domain")
	b := mustAddNode(t, s, "Cap the pool at 35 marker-res-b", "conf-res-domain")

	sharedVec := makeDenseVector(200)
	withFakeEmbeddings(t, map[string][]float32{
		"marker-res-a": sharedVec,
		"marker-res-b": sharedVec,
	})
	if _, err := s.BackfillEmbeddings(nil); err != nil {
		t.Fatalf("BackfillEmbeddings: %v", err)
	}

	// "B supersedes A" — direct edge between the two contradicting nodes.
	if _, err := s.AddEdge(b.ID, a.ID, "supersedes", "final decision"); err != nil {
		t.Fatalf("AddEdge: %v", err)
	}

	candidates, err := s.FindConflictCandidates("conf-res-domain", 10, nil, nil)
	if err != nil {
		t.Fatalf("FindConflictCandidates: %v", err)
	}
	for _, c := range candidates {
		if (c.AID == a.ID && c.BID == b.ID) || (c.AID == b.ID && c.BID == a.ID) {
			t.Errorf("resolved pair (%s, %s) should be excluded from conflicts mode after supersedes resolution", a.ID, b.ID)
		}
	}
}

// TestFindConflictCandidates_ExcludesResolvedRelationshipPairs guards against
// FindConflictCandidates failing to recognise the 'resolved' relationship
// (Recordari's canonical resolution name) as an exclusion signal, alongside
// the existing resolved_by/supersedes exclusion.
func TestFindConflictCandidates_ExcludesResolvedRelationshipPairs(t *testing.T) {
	s := newStore(t)
	a := mustAddNode(t, s, "Cap the pool at 40 marker-resd-a", "conf-resd-domain")
	b := mustAddNode(t, s, "Cap the pool at 55 marker-resd-b", "conf-resd-domain")

	sharedVec := makeDenseVector(300)
	withFakeEmbeddings(t, map[string][]float32{
		"marker-resd-a": sharedVec,
		"marker-resd-b": sharedVec,
	})
	if _, err := s.BackfillEmbeddings(nil); err != nil {
		t.Fatalf("BackfillEmbeddings: %v", err)
	}

	if _, err := s.AddEdge(a.ID, b.ID, "resolved", "adjudicated"); err != nil {
		t.Fatalf("AddEdge: %v", err)
	}

	candidates, err := s.FindConflictCandidates("conf-resd-domain", 10, nil, nil)
	if err != nil {
		t.Fatalf("FindConflictCandidates: %v", err)
	}
	for _, c := range candidates {
		if (c.AID == a.ID && c.BID == b.ID) || (c.AID == b.ID && c.BID == a.ID) {
			t.Errorf("resolved pair (%s, %s) should be excluded from conflicts mode after 'resolved' relationship", a.ID, b.ID)
		}
	}
}

// TestFindConflictCandidates_TagsFilterAppliesToBothSidesOfPair guards
// against the inner distance query ignoring the caller's tags filter.
func TestFindConflictCandidates_TagsFilterAppliesToBothSidesOfPair(t *testing.T) {
	s := newStore(t)
	taggedA := mustAddNodeWithTags(t, s, "Security node A marker-tags-a", "conf-tags-domain", "security")
	taggedC := mustAddNodeWithTags(t, s, "Security node C marker-tags-c", "conf-tags-domain", "security")
	untaggedB := mustAddNode(t, s, "Infra node marker-tags-b", "conf-tags-domain")

	sharedVec := makeDenseVector(300)
	withFakeEmbeddings(t, map[string][]float32{
		"marker-tags-a": sharedVec,
		"marker-tags-c": makeDenseVector(301), // unrelated — keeps A/C out of the floor, just pads nodes to length 2
		"marker-tags-b": sharedVec,            // identical to A — would wrongly match if the inner query weren't tag-scoped
	})
	if _, err := s.BackfillEmbeddings(nil); err != nil {
		t.Fatalf("BackfillEmbeddings: %v", err)
	}

	candidates, err := s.FindConflictCandidates("conf-tags-domain", 10, []string{"security"}, nil)
	if err != nil {
		t.Fatalf("FindConflictCandidates: %v", err)
	}
	for _, c := range candidates {
		if c.AID == untaggedB.ID || c.BID == untaggedB.ID {
			t.Errorf("untagged node %s should not appear in a tags=security scoped conflicts search", untaggedB.ID)
		}
	}
	_ = taggedA
	_ = taggedC
}

// TestFindConflictCandidates_ReturnsEmptySliceNotNilWhenNothingQualifies
// guards against candidates being left nil (JSON null) instead of an empty
// slice when the search loop completes without adding any candidate. Uses
// two identical (reliably distance-0, always-qualifying) embeddings but an
// existing contradicts edge between them, so the pair is filtered out by the
// already-contradicting exclusion rather than the distance floor — this
// exercises the exact same "loop finished, nothing appended" code path
// without depending on a specific non-identical embedding distance.
func TestFindConflictCandidates_ReturnsEmptySliceNotNilWhenNothingQualifies(t *testing.T) {
	s := newStore(t)
	a := mustAddNode(t, s, "Node A marker-empty-a", "conf-empty-domain")
	b := mustAddNode(t, s, "Node B marker-empty-b", "conf-empty-domain")

	sharedVec := makeDenseVector(400)
	withFakeEmbeddings(t, map[string][]float32{
		"marker-empty-a": sharedVec,
		"marker-empty-b": sharedVec,
	})
	if _, err := s.BackfillEmbeddings(nil); err != nil {
		t.Fatalf("BackfillEmbeddings: %v", err)
	}
	if _, err := s.AddEdge(a.ID, b.ID, "contradicts", "already flagged"); err != nil {
		t.Fatalf("AddEdge: %v", err)
	}

	candidates, err := s.FindConflictCandidates("conf-empty-domain", 10, nil, nil)
	if err != nil {
		t.Fatalf("FindConflictCandidates: %v", err)
	}
	if candidates == nil {
		t.Error("expected non-nil empty slice, got nil — JSON would marshal as null instead of []")
	}
	if len(candidates) != 0 {
		t.Errorf("expected 0 candidates (pair already has a contradicts edge), got %d: %+v", len(candidates), candidates)
	}
}

// TestFindConflictCandidates_Performance guards against the conflicts sweep
// regressing to a superlinear algorithm: 200 identical-embedding nodes must
// complete well within budget even when every pair qualifies.
func TestFindConflictCandidates_Performance(t *testing.T) {
	s := newStore(t)
	const n = 200
	sharedVec := makeDenseVector(1234)
	vecs := make(map[string][]float32, n)
	for i := 0; i < n; i++ {
		marker := fmt.Sprintf("conf-perf-%03d", i)
		mustAddNode(t, s, marker+" marker", "conf-perf-domain")
		vecs[marker] = sharedVec // identical embeddings → every pair is distance 0
	}
	withFakeEmbeddings(t, vecs)
	if _, err := s.BackfillEmbeddings(nil); err != nil {
		t.Fatalf("BackfillEmbeddings: %v", err)
	}

	start := time.Now()
	candidates, err := s.FindConflictCandidates("conf-perf-domain", 10, nil, nil)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("FindConflictCandidates: %v", err)
	}
	if elapsed > 2000*time.Millisecond {
		t.Fatalf("200-node conflicts sweep took %s — expected < 2s", elapsed)
	}
	if len(candidates) > 10 {
		t.Errorf("expected at most 10 candidates, got %d", len(candidates))
	}
}

// TestFindConflictCandidates_ScalesTo1000 is a regression guard against the
// O(N²) SQL approaches (self-join, per-node KNN) that caused MCP bridge
// timeouts at ~1,100 live nodes. At N=1,000 the all-pairs Go distance loop
// must finish within 20 s. Embeddings are inserted directly via SQL (bypassing
// the Ollama HTTP path) so setup is instantaneous and only the sweep is timed.
func TestFindConflictCandidates_ScalesTo1000(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping scale test in short mode")
	}
	s := newStore(t)
	if !s.VecAvailable() {
		t.Skip("sqlite-vec not available")
	}
	const n = 1000
	sharedVec := makeDenseVector(9999)
	vecs := make(map[string][]float32, n)
	for i := 0; i < n; i++ {
		node := mustAddNode(t, s, fmt.Sprintf("conf-scale-%04d marker", i), "conf-scale-domain")
		vecs[node.ID] = sharedVec
	}
	insertEmbeddingsDirect(t, s, vecs)

	start := time.Now()
	_, err := s.FindConflictCandidates("conf-scale-domain", 50, nil, nil)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("conflicts sweep did not finish: %v", err)
	}
	if elapsed > 20*time.Second {
		t.Fatalf("1000-node conflicts sweep took %s — expected < 20s (O(N²) self-join regression?)", elapsed)
	}
}

// TestFindDrift_ContradictsPair_ExcludedWhenResolvedByReverseDirection guards
// against Rule 1's exclusion only checking one direction of the resolution
// edge between the two contradicting nodes — "B supersedes A" (from=B, to=A)
// is an equally natural phrasing to "A resolved_by B" and must also retire
// the pair.
func TestFindDrift_ContradictsPair_ExcludedWhenResolvedByReverseDirection(t *testing.T) {
	s := newStore(t)
	a := mustAddNode(t, s, "Option A", "drift-resolve-domain")
	b := mustAddNode(t, s, "Option B", "drift-resolve-domain")

	if _, err := s.AddEdge(a.ID, b.ID, "contradicts", "these conflict"); err != nil {
		t.Fatalf("AddEdge contradicts: %v", err)
	}
	if _, err := s.AddEdge(b.ID, a.ID, "supersedes", "B supersedes A"); err != nil {
		t.Fatalf("AddEdge supersedes: %v", err)
	}

	drift, err := s.FindDrift("drift-resolve-domain", 100, nil, nil, "", 2)
	if err != nil {
		t.Fatalf("FindDrift: %v", err)
	}
	for _, d := range drift {
		if d.Node.ID == a.ID || d.Node.ID == b.ID {
			t.Errorf("contradicts pair should be excluded after reverse-direction resolution; got %s flagged with reason %q", d.Node.ID, d.Reason)
		}
	}
}

// TestFindDrift_ContradictsPair_NotExcludedByUnrelatedPriorResolution guards
// against Rule 1's exclusion being too broad — a resolution edge from A to
// an unrelated node Z must not suppress a brand-new, unresolved A-vs-B
// contradiction.
func TestFindDrift_ContradictsPair_NotExcludedByUnrelatedPriorResolution(t *testing.T) {
	s := newStore(t)
	a := mustAddNode(t, s, "Node A", "drift-unrelated-domain")
	z := mustAddNode(t, s, "Node Z", "drift-unrelated-domain")
	if _, err := s.AddEdge(a.ID, z.ID, "supersedes", "resolved an unrelated earlier disagreement"); err != nil {
		t.Fatalf("AddEdge: %v", err)
	}

	b := mustAddNode(t, s, "Node B", "drift-unrelated-domain")
	if _, err := s.AddEdge(a.ID, b.ID, "contradicts", "these conflict"); err != nil {
		t.Fatalf("AddEdge: %v", err)
	}

	drift, err := s.FindDrift("drift-unrelated-domain", 100, nil, nil, "", 2)
	if err != nil {
		t.Fatalf("FindDrift: %v", err)
	}
	found := false
	for _, d := range drift {
		if d.Node.ID == a.ID || d.Node.ID == b.ID {
			found = true
		}
	}
	if !found {
		t.Error("new A-vs-B contradiction should still be flagged; an unrelated prior resolution on A (to node Z) must not suppress it")
	}
}

func TestFindDrift_TransientOlderThan7Days_IsDriftCandidate(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	s, err := db.New(dbPath)
	if err != nil {
		t.Fatalf("db.New: %v", err)
	}
	defer s.Close()

	n, err := s.AddNode("sprint ticket stale", "d", "w", "transient-drift", nil, "", "transient")
	if err != nil {
		t.Fatalf("AddNode: %v", err)
	}

	// Backdate both created_at and updated_at to 8 days ago — simulates a node
	// that was created and never revised since then.
	rawDB, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	defer rawDB.Close()
	stale := time.Now().UTC().AddDate(0, 0, -8).Format("2006-01-02T15:04:05Z")
	if _, err := rawDB.Exec(`UPDATE nodes SET created_at = ?, updated_at = ? WHERE id = ?`, stale, stale, n.ID); err != nil {
		t.Fatalf("backdate: %v", err)
	}
	rawDB.Close()

	candidates, err := s.FindDrift("transient-drift", 10, nil, nil, "", 2)
	if err != nil {
		t.Fatalf("FindDrift: %v", err)
	}
	found := false
	for _, c := range candidates {
		if c.Node.ID == n.ID {
			found = true
			if !strings.Contains(c.Reason, "transient") {
				t.Errorf("reason should mention 'transient'; got %q", c.Reason)
			}
		}
	}
	if !found {
		t.Errorf("stale transient node (%s) should appear in drift candidates", n.ID)
	}
}

func TestFindDrift_TransientNewerThan7Days_NotDriftCandidate(t *testing.T) {
	s := newStore(t)
	n, err := s.AddNode("recent sprint ticket", "d", "w", "transient-new", nil, "", "transient")
	if err != nil {
		t.Fatalf("AddNode: %v", err)
	}

	candidates, err := s.FindDrift("transient-new", 10, nil, nil, "", 2)
	if err != nil {
		t.Fatalf("FindDrift: %v", err)
	}
	for _, c := range candidates {
		if c.Node.ID == n.ID {
			t.Errorf("recent transient node should NOT appear in drift; got reason: %q", c.Reason)
		}
	}
}

// TestFindDrift_LowConnectionStandingNode: a standing node with 0 inbound edges
// older than 30 days must be flagged by rule 6.
func TestFindDrift_LowConnectionStandingNode(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	s, err := db.New(dbPath)
	if err != nil {
		t.Fatalf("db.New: %v", err)
	}
	defer s.Close()

	n, err := s.AddNode("orphaned standing rule", "desc", "why", "standing-low-conn", nil, "", "standing")
	if err != nil {
		t.Fatalf("AddNode: %v", err)
	}

	rawDB, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	defer rawDB.Close()
	old := time.Now().UTC().AddDate(0, 0, -31).Format("2006-01-02T15:04:05Z")
	if _, err := rawDB.Exec(`UPDATE nodes SET created_at = ? WHERE id = ?`, old, n.ID); err != nil {
		t.Fatalf("backdate: %v", err)
	}
	rawDB.Close()

	candidates, err := s.FindDrift("standing-low-conn", 10, nil, nil, "", 2)
	if err != nil {
		t.Fatalf("FindDrift: %v", err)
	}
	found := false
	for _, c := range candidates {
		if c.Node.ID == n.ID {
			found = true
			if !strings.Contains(c.Reason, "low connection count") {
				t.Errorf("reason should mention 'low connection count'; got %q", c.Reason)
			}
		}
	}
	if !found {
		t.Errorf("old standing node with no edges (%s) should appear in drift candidates", n.ID)
	}
}

// TestFindDrift_StandingNodeNotFlaggedWhenYoung: a standing node younger than 30
// days must not be flagged by rule 6, even with 0 edges.
func TestFindDrift_StandingNodeNotFlaggedWhenYoung(t *testing.T) {
	s := newStore(t)
	n, err := s.AddNode("fresh standing rule", "desc", "why", "standing-young", nil, "", "standing")
	if err != nil {
		t.Fatalf("AddNode: %v", err)
	}

	candidates, err := s.FindDrift("standing-young", 10, nil, nil, "", 2)
	if err != nil {
		t.Fatalf("FindDrift: %v", err)
	}
	for _, c := range candidates {
		if c.Node.ID == n.ID {
			t.Errorf("young standing node should NOT appear in drift; got reason: %q", c.Reason)
		}
	}
}

// TestFindDrift_StandingNodeNotFlaggedWhenWellConnected: a standing node older
// than 30 days with at least 2 inbound edges must not be flagged by rule 6.
func TestFindDrift_StandingNodeNotFlaggedWhenWellConnected(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	s, err := db.New(dbPath)
	if err != nil {
		t.Fatalf("db.New: %v", err)
	}
	defer s.Close()

	rule, err := s.AddNode("well connected rule", "desc", "why", "standing-connected", nil, "", "standing")
	if err != nil {
		t.Fatalf("AddNode rule: %v", err)
	}
	src1, err := s.AddNode("source one", "d", "w", "standing-connected", nil, "", "")
	if err != nil {
		t.Fatalf("AddNode src1: %v", err)
	}
	src2, err := s.AddNode("source two", "d", "w", "standing-connected", nil, "", "")
	if err != nil {
		t.Fatalf("AddNode src2: %v", err)
	}
	if _, err := s.AddEdge(src1.ID, rule.ID, "governed_by", "s1 governed by rule"); err != nil {
		t.Fatalf("AddEdge 1: %v", err)
	}
	if _, err := s.AddEdge(src2.ID, rule.ID, "governed_by", "s2 governed by rule"); err != nil {
		t.Fatalf("AddEdge 2: %v", err)
	}

	rawDB, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	defer rawDB.Close()
	old := time.Now().UTC().AddDate(0, 0, -31).Format("2006-01-02T15:04:05Z")
	if _, err := rawDB.Exec(`UPDATE nodes SET created_at = ? WHERE id = ?`, old, rule.ID); err != nil {
		t.Fatalf("backdate: %v", err)
	}
	rawDB.Close()

	candidates, err := s.FindDrift("standing-connected", 10, nil, nil, "", 2)
	if err != nil {
		t.Fatalf("FindDrift: %v", err)
	}
	for _, c := range candidates {
		if c.Node.ID == rule.ID {
			t.Errorf("well-connected standing node should NOT appear in drift; got reason: %q", c.Reason)
		}
	}
}

// TestGetOrphans_ExcludesReference: only 'transient' nodes are excluded from
// orphan detection. A 'reference' node with no edges must still be surfaced.
func TestGetOrphans_ExcludesReference(t *testing.T) {
	s := newStore(t)
	refID, err := s.AddNode("a person", "d", "w", "orphans-ref", nil, "", "reference")
	if err != nil {
		t.Fatalf("AddNode: %v", err)
	}

	orphans, err := s.FindDisconnected("orphans-ref", nil, nil, 50)
	if err != nil {
		t.Fatalf("FindDisconnected: %v", err)
	}
	if !contains(nodeIDs(orphans), refID.ID) {
		t.Error("expected reference node with no edges to be surfaced as an orphan")
	}
}

// TestGetStaleDrift_TransientNodes: a transient node older than 7 days is
// surfaced as a drift candidate.
func TestGetStaleDrift_TransientNodes(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	s, err := db.New(dbPath)
	if err != nil {
		t.Fatalf("db.New: %v", err)
	}
	defer s.Close()

	n, err := s.AddNode("old sprint ticket", "d", "w", "stale-transient", nil, "", "transient")
	if err != nil {
		t.Fatalf("AddNode: %v", err)
	}

	rawDB, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	old := time.Now().UTC().AddDate(0, 0, -8).Format("2006-01-02T15:04:05Z")
	if _, err := rawDB.Exec(`UPDATE nodes SET created_at = ?, updated_at = ? WHERE id = ?`, old, old, n.ID); err != nil {
		t.Fatalf("backdate: %v", err)
	}
	rawDB.Close()

	drift, err := s.FindDrift("stale-transient", 10, nil, nil, "", 2)
	if err != nil {
		t.Fatalf("FindDrift: %v", err)
	}
	found := false
	for _, d := range drift {
		if d.Node.ID == n.ID {
			found = true
		}
	}
	if !found {
		t.Error("expected stale transient node to be surfaced as a drift candidate")
	}
}

func TestFindDrift_TagsFilter(t *testing.T) {
	s := newStore(t)
	// "old" in label triggers Rule 2 (superseded label) — instant stale candidate.
	mustAddNodeWithTags(t, s, "old plan TDD", "proj", "TDD")
	mustAddNodeWithTags(t, s, "old approach other", "proj", "other")

	candidates, err := s.FindDrift("proj", 10, []string{"TDD"}, nil, "", 2)
	if err != nil {
		t.Fatalf("FindDrift with tags: %v", err)
	}
	for _, c := range candidates {
		if c.Node.Tags != "TDD" {
			t.Errorf("expected only TDD-tagged candidate, got tag %q (label %q)", c.Node.Tags, c.Node.Label)
		}
	}
	if len(candidates) == 0 {
		t.Error("expected at least one TDD-tagged candidate")
	}
}

func TestFindDrift_MemoryID_NeighbourhoodOnly(t *testing.T) {
	s := newStore(t)
	anchor := mustAddNode(t, s, "anchor", "proj")
	inNeighbour := mustAddNode(t, s, "old neighbour plan", "proj")
	unrelated := mustAddNode(t, s, "old unrelated plan", "proj")
	s.AddEdge(anchor.ID, inNeighbour.ID, "connects_to", "")

	candidates, err := s.FindDrift("", 10, nil, nil, anchor.ID, 2)
	if err != nil {
		t.Fatalf("FindDrift with memory_id: %v", err)
	}
	for _, c := range candidates {
		if c.Node.ID == unrelated.ID {
			t.Errorf("unrelated node %q should be excluded when memory_id is set", c.Node.Label)
		}
	}
	found := false
	for _, c := range candidates {
		if c.Node.ID == inNeighbour.ID {
			found = true
		}
	}
	if !found {
		t.Error("neighbour node should be included in memory_id-scoped drift results")
	}
}

// TestFindDrift_ContradictsPair_ExcludedWhenResolvedBy: a contradicts pair
// where at least one node has a resolved_by edge to another node must not be
// re-flagged by rule 1 of FindDrift.
func TestFindDrift_ContradictsPair_ExcludedWhenResolvedBy(t *testing.T) {
	s := newStore(t)
	nA := mustAddNode(t, s, "approach A", "rules")
	nB := mustAddNode(t, s, "approach B", "rules")

	// A contradicts B.
	if _, err := s.AddEdge(nA.ID, nB.ID, "contradicts", ""); err != nil {
		t.Fatalf("AddEdge contradicts: %v", err)
	}
	// A is resolved_by B — the resolution edge connects the two
	// contradicting nodes directly (per the story: "exists between the
	// contradicting nodes"), not a third unrelated node.
	if _, err := s.AddEdge(nA.ID, nB.ID, "resolved_by", ""); err != nil {
		t.Fatalf("AddEdge resolved_by: %v", err)
	}

	candidates, err := s.FindDrift("rules", 10, nil, nil, "", 2)
	if err != nil {
		t.Fatalf("FindDrift: %v", err)
	}
	for _, c := range candidates {
		if c.ConflictsWith != nil && c.Reason == "explicitly marked as contradicting each other" {
			if (c.Node.ID == nA.ID && c.ConflictsWith.ID == nB.ID) ||
				(c.Node.ID == nB.ID && c.ConflictsWith.ID == nA.ID) {
				t.Errorf("resolved contradicts pair must not appear in drift; got: %+v", c)
			}
		}
	}
}

// TestFindDrift_ContradictsPair_ExcludedWhenResolved: a contradicts pair
// resolved via the 'resolved' relationship (Recordari's canonical resolution
// name) must not be re-flagged by rule 1 of FindDrift, exactly like
// resolved_by/supersedes.
func TestFindDrift_ContradictsPair_ExcludedWhenResolved(t *testing.T) {
	s := newStore(t)
	nA := mustAddNode(t, s, "approach C", "rules")
	nB := mustAddNode(t, s, "approach D", "rules")

	if _, err := s.AddEdge(nA.ID, nB.ID, "contradicts", ""); err != nil {
		t.Fatalf("AddEdge contradicts: %v", err)
	}
	if _, err := s.AddEdge(nA.ID, nB.ID, "resolved", ""); err != nil {
		t.Fatalf("AddEdge resolved: %v", err)
	}

	candidates, err := s.FindDrift("rules", 10, nil, nil, "", 2)
	if err != nil {
		t.Fatalf("FindDrift: %v", err)
	}
	for _, c := range candidates {
		if c.ConflictsWith != nil && c.Reason == "explicitly marked as contradicting each other" {
			if (c.Node.ID == nA.ID && c.ConflictsWith.ID == nB.ID) ||
				(c.Node.ID == nB.ID && c.ConflictsWith.ID == nA.ID) {
				t.Errorf("contradicts pair resolved via 'resolved' relationship must not appear in drift; got: %+v", c)
			}
		}
	}
}

// TestFindDrift_ContradictsPair_StillFlaggedWithoutResolution: an unresolved
// contradicts pair must still be flagged.
func TestFindDrift_ContradictsPair_StillFlaggedWithoutResolution(t *testing.T) {
	s := newStore(t)
	nA := mustAddNode(t, s, "approach alpha", "rules2")
	nB := mustAddNode(t, s, "approach beta", "rules2")

	if _, err := s.AddEdge(nA.ID, nB.ID, "contradicts", ""); err != nil {
		t.Fatalf("AddEdge: %v", err)
	}

	candidates, err := s.FindDrift("rules2", 10, nil, nil, "", 2)
	if err != nil {
		t.Fatalf("FindDrift: %v", err)
	}
	found := false
	for _, c := range candidates {
		if c.Node.ID == nA.ID || c.Node.ID == nB.ID {
			found = true
		}
	}
	if !found {
		t.Errorf("unresolved contradicts pair must still appear in drift")
	}
}

// TestFindConflictCandidates_ExcludesPairsAlreadyLinked: pairs that already
// have a contradicts edge must not appear in the conflict candidates output.
func TestFindConflictCandidates_ExcludesPairsAlreadyLinked(t *testing.T) {
	s := newStore(t)
	nA := mustAddNode(t, s, "cap pool at 20", "rules")
	nB := mustAddNode(t, s, "cap pool at 35", "rules")
	// Mark them as contradicting.
	s.AddEdge(nA.ID, nB.ID, "contradicts", "different pool sizes")

	// No embeddings available (no Ollama) — result must be empty, not error.
	candidates, err := s.FindConflictCandidates("rules", 10, nil, nil)
	if err != nil {
		t.Fatalf("FindConflictCandidates: %v", err)
	}
	// With no embeddings, result will be empty — that's expected.
	for _, c := range candidates {
		if (c.AID == nA.ID && c.BID == nB.ID) || (c.AID == nB.ID && c.BID == nA.ID) {
			t.Errorf("contradicts-linked pair must be excluded; got candidate: %+v", c)
		}
	}
}

// TestFindConflictCandidates_EmptyWhenNoEmbeddings: without embeddings, the
// result must be an empty slice (not an error).
func TestFindConflictCandidates_EmptyWhenNoEmbeddings(t *testing.T) {
	s := newStore(t)
	mustAddNode(t, s, "cap pool at 20", "rules")
	mustAddNode(t, s, "cap pool at 35", "rules")

	candidates, err := s.FindConflictCandidates("rules", 10, nil, nil)
	if err != nil {
		t.Fatalf("FindConflictCandidates: %v", err)
	}
	if candidates == nil {
		t.Error("expected a non-nil slice (may be empty) when no embeddings exist")
	}
}

func TestFindDisconnected_TagsFilter(t *testing.T) {
	s := newStore(t)
	inResult := mustAddNodeWithTags(t, s, "orphan review", "proj", "review")
	mustAddNodeWithTags(t, s, "orphan other", "proj", "other")

	nodes, err := s.FindDisconnected("", []string{"review"}, nil, 50)
	if err != nil {
		t.Fatalf("FindDisconnected with tags: %v", err)
	}
	ids := nodeIDs(nodes)
	if !contains(ids, inResult.ID) {
		t.Error("review-tagged orphan should be included")
	}
	for _, n := range nodes {
		if n.Tags != "review" {
			t.Errorf("expected only review-tagged orphan, got tag %q", n.Tags)
		}
	}
}

// ── Rule 7: connected placeholder with resolved target ────────────────────────

// TestFindDrift_GoalPlaceholder_ConnectsTo_CompletionNode:
// A goal-kind node with an outbound connects_to edge to a node whose label
// contains "complete" must appear as a drift candidate with the placeholder reason.
func TestFindDrift_GoalPlaceholder_ConnectsTo_CompletionNode(t *testing.T) {
	s := newStore(t)

	placeholder, err := s.AddNode("Story needed: wire up payment gateway", "desc", "why", "ph-domain", nil, "", "goal")
	if err != nil {
		t.Fatalf("AddNode placeholder: %v", err)
	}
	completion, err := s.AddNode("STORY-42 payment gateway complete", "shipped and done", "why", "ph-domain", nil, "", "decision")
	if err != nil {
		t.Fatalf("AddNode completion: %v", err)
	}
	if _, err := s.AddEdge(placeholder.ID, completion.ID, "connects_to", "placeholder links to completion"); err != nil {
		t.Fatalf("AddEdge: %v", err)
	}

	candidates, err := s.FindDrift("ph-domain", 10, nil, nil, "", 2)
	if err != nil {
		t.Fatalf("FindDrift: %v", err)
	}
	found := false
	for _, c := range candidates {
		if c.Node.ID == placeholder.ID {
			found = true
			if !strings.Contains(c.Reason, "placeholder") {
				t.Errorf("reason should mention 'placeholder'; got %q", c.Reason)
			}
		}
	}
	if !found {
		t.Errorf("goal placeholder (%s) connected to completion node should appear in drift", placeholder.ID)
	}
}

// TestFindDrift_GoalPlaceholder_LedTo_DoneNode:
// A goal-kind placeholder with an outbound led_to edge to a node whose
// description contains "done" must also be flagged.
func TestFindDrift_GoalPlaceholder_LedTo_DoneNode(t *testing.T) {
	s := newStore(t)

	placeholder, err := s.AddNode("TODO: refactor auth module", "desc", "why", "ph-domain2", nil, "", "goal")
	if err != nil {
		t.Fatalf("AddNode placeholder: %v", err)
	}
	doneNode, err := s.AddNode("auth refactor", "this is done and merged", "why", "ph-domain2", nil, "", "decision")
	if err != nil {
		t.Fatalf("AddNode done: %v", err)
	}
	if _, err := s.AddEdge(placeholder.ID, doneNode.ID, "led_to", "todo led to done work"); err != nil {
		t.Fatalf("AddEdge: %v", err)
	}

	candidates, err := s.FindDrift("ph-domain2", 10, nil, nil, "", 2)
	if err != nil {
		t.Fatalf("FindDrift: %v", err)
	}
	found := false
	for _, c := range candidates {
		if c.Node.ID == placeholder.ID {
			found = true
		}
	}
	if !found {
		t.Errorf("TODO placeholder (%s) led_to done node should appear in drift", placeholder.ID)
	}
}

// TestFindDrift_GoalNode_NoCompletionSignal_NotFlagged:
// A live goal-kind node whose outbound targets show no completion signal
// must NOT be flagged by this rule.
func TestFindDrift_GoalNode_NoCompletionSignal_NotFlagged(t *testing.T) {
	s := newStore(t)

	goal, err := s.AddNode("Improve CI pipeline speed", "desc", "why", "ph-domain3", nil, "", "goal")
	if err != nil {
		t.Fatalf("AddNode goal: %v", err)
	}
	inProgress, err := s.AddNode("CI pipeline work in progress", "still being investigated", "why", "ph-domain3", nil, "", "decision")
	if err != nil {
		t.Fatalf("AddNode inProgress: %v", err)
	}
	if _, err := s.AddEdge(goal.ID, inProgress.ID, "connects_to", "goal links to wip"); err != nil {
		t.Fatalf("AddEdge: %v", err)
	}

	candidates, err := s.FindDrift("ph-domain3", 10, nil, nil, "", 2)
	if err != nil {
		t.Fatalf("FindDrift: %v", err)
	}
	for _, c := range candidates {
		if c.Node.ID == goal.ID && strings.Contains(c.Reason, "placeholder") {
			t.Errorf("goal node with no completion signal should NOT be flagged as placeholder; got reason: %q", c.Reason)
		}
	}
}

// TestFindDrift_PlaceholderLabelKeyword_ConnectsTo_CompletionNode:
// A node (non-goal kind) whose label contains "Placeholder:" connected to
// a shipped node must be flagged.
func TestFindDrift_PlaceholderLabelKeyword_ConnectsTo_CompletionNode(t *testing.T) {
	s := newStore(t)

	ph, err := s.AddNode("Placeholder: openapi admin schema", "desc", "why", "ph-domain4", nil, "", "decision")
	if err != nil {
		t.Fatalf("AddNode placeholder: %v", err)
	}
	shipped, err := s.AddNode("admin schema shipped", "RESOLVED and closed", "why", "ph-domain4", nil, "", "decision")
	if err != nil {
		t.Fatalf("AddNode shipped: %v", err)
	}
	if _, err := s.AddEdge(ph.ID, shipped.ID, "connects_to", "ph to shipped"); err != nil {
		t.Fatalf("AddEdge: %v", err)
	}

	candidates, err := s.FindDrift("ph-domain4", 10, nil, nil, "", 2)
	if err != nil {
		t.Fatalf("FindDrift: %v", err)
	}
	// Note: "Placeholder:" labels also trigger Rule 2 (superseded label) because
	// "placeholder" contains the substring "old" (h-o-l-d-er). So the node is
	// guaranteed to appear in drift — verify it appears for any reason.
	found := false
	for _, c := range candidates {
		if c.Node.ID == ph.ID {
			found = true
		}
	}
	if !found {
		t.Errorf("Placeholder: label node (%s) connected to resolved node should appear in drift", ph.ID)
	}
}

// TestFindDrift_Placeholder_NoOutboundEdges_NotDoubleFlaged:
// An orphan goal-kind node (no edges) must NOT be flagged by the placeholder rule.
// It may be caught by orphan mode separately, but FindDrift must not add it.
func TestFindDrift_Placeholder_NoOutboundEdges_NotDoubleFlaged(t *testing.T) {
	s := newStore(t)

	orphanGoal, err := s.AddNode("Story needed: some future work", "desc", "why", "ph-domain5", nil, "", "goal")
	if err != nil {
		t.Fatalf("AddNode orphanGoal: %v", err)
	}

	candidates, err := s.FindDrift("ph-domain5", 10, nil, nil, "", 2)
	if err != nil {
		t.Fatalf("FindDrift: %v", err)
	}
	for _, c := range candidates {
		if c.Node.ID == orphanGoal.ID && strings.Contains(c.Reason, "placeholder") {
			t.Errorf("orphan goal node should NOT be flagged by placeholder rule (no outbound edges); got reason: %q", c.Reason)
		}
	}
}

// TestFindDrift_PlaceholderItself_HasCompletionSignal_NotFlagged:
// If the placeholder's own label/description already contains a completion
// signal, it should NOT be flagged (it may have been updated in-place).
func TestFindDrift_PlaceholderItself_HasCompletionSignal_NotFlagged(t *testing.T) {
	s := newStore(t)

	updatedPh, err := s.AddNode("Story needed: gateway — RESOLVED", "shipped and done", "why", "ph-domain6", nil, "", "goal")
	if err != nil {
		t.Fatalf("AddNode updatedPh: %v", err)
	}
	completion, err := s.AddNode("gateway work complete", "desc", "why", "ph-domain6", nil, "", "decision")
	if err != nil {
		t.Fatalf("AddNode completion: %v", err)
	}
	if _, err := s.AddEdge(updatedPh.ID, completion.ID, "connects_to", "link"); err != nil {
		t.Fatalf("AddEdge: %v", err)
	}

	candidates, err := s.FindDrift("ph-domain6", 10, nil, nil, "", 2)
	if err != nil {
		t.Fatalf("FindDrift: %v", err)
	}
	for _, c := range candidates {
		if c.Node.ID == updatedPh.ID && strings.Contains(c.Reason, "placeholder") {
			t.Errorf("placeholder whose own label/desc already signals completion should NOT be flagged; got reason: %q", c.Reason)
		}
	}
}

func TestFindDrift_ShadowDomainRows(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	s, err := db.New(dbPath)
	if err != nil {
		t.Fatalf("db.New: %v", err)
	}
	defer s.Close()

	s.AddAlias("engine", "deep-engine")
	// Simulate pre-fix shadow row: domain stored as alias name verbatim.
	now := time.Now().UTC()
	rawDB, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	_, err = rawDB.Exec(
		`INSERT INTO nodes (id, label, description, why_matters, domain, created_at, updated_at, node_kind)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		"shadow-row-abc12345", "Shadow row", "desc", "why", "engine", now, now, "decision",
	)
	rawDB.Close()
	if err != nil {
		t.Fatalf("insert shadow row: %v", err)
	}

	candidates, err := s.FindDrift("deep-engine", 100, nil, nil, "", 2)
	if err != nil {
		t.Fatalf("FindDrift: %v", err)
	}
	found := false
	for _, c := range candidates {
		if c.Node.ID == "shadow-row-abc12345" {
			found = true
			if !strings.Contains(c.Reason, "alias") {
				t.Errorf("shadow row reason should mention alias; got %q", c.Reason)
			}
		}
	}
	if !found {
		t.Error("shadow row filed under alias domain name should be flagged by FindDrift")
	}
}

func TestFindDrift_ShadowDomainRowsSurvivesLimit(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	s, err := db.New(dbPath)
	if err != nil {
		t.Fatalf("db.New: %v", err)
	}
	defer s.Close()

	s.AddAlias("engine", "deep-engine")
	now := time.Now().UTC()
	rawDB, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	for i := 0; i < 8; i++ {
		_, err = rawDB.Exec(
			`INSERT INTO nodes (id, label, description, why_matters, domain, created_at, updated_at, node_kind)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			fmt.Sprintf("legacy-node-%d-abc12345", i),
			fmt.Sprintf("legacy deprecated node %d", i),
			"desc", "why", "deep-engine", now, now, "decision",
		)
		if err != nil {
			t.Fatalf("insert superseded node %d: %v", i, err)
		}
	}
	_, err = rawDB.Exec(
		`INSERT INTO nodes (id, label, description, why_matters, domain, created_at, updated_at, node_kind)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		"shadow-row-limit-abc12345", "Shadow row limit", "desc", "why", "engine", now, now, "decision",
	)
	rawDB.Close()
	if err != nil {
		t.Fatalf("insert shadow row: %v", err)
	}

	candidates, err := s.FindDrift("deep-engine", 5, nil, nil, "", 2)
	if err != nil {
		t.Fatalf("FindDrift: %v", err)
	}
	found := false
	for _, c := range candidates {
		if c.Node.ID == "shadow-row-limit-abc12345" {
			found = true
		}
	}
	if !found {
		t.Errorf("shadow row should survive limit=5 (rule 2 runs before superseded labels); got %d candidates", len(candidates))
	}
}

func TestFindKindCoverage_ResultsTruncated(t *testing.T) {
	s := newStore(t)
	domain := "kind-cov-trunc"
	for i := 0; i < 3; i++ {
		mustAddNode(t, s, "We found that pattern alpha", domain)
	}
	result, err := s.FindKindCoverage(domain, 1, nil, nil)
	if err != nil {
		t.Fatalf("FindKindCoverage: %v", err)
	}
	if len(result.MigrationCandidates) != 1 {
		t.Fatalf("expected 1 candidate, got %d", len(result.MigrationCandidates))
	}
	if !result.ResultsTruncated {
		t.Error("expected results_truncated=true when more migration candidates exist")
	}
}

// ── FindPlaceholders tests ────────────────────────────────────────────────────

func TestFindPlaceholders_TBDLabel(t *testing.T) {
	s := newStore(t)
	n := mustAddNode(t, s, "TBD: auth strategy", "ph-domain")
	other := mustAddNode(t, s, "some other node", "ph-domain")
	if _, err := s.AddEdge(n.ID, other.ID, "depends_on", "waiting"); err != nil {
		t.Fatalf("AddEdge: %v", err)
	}
	got, err := s.FindPlaceholders("ph-domain", 10, 30, 60, nil)
	if err != nil {
		t.Fatalf("FindPlaceholders: %v", err)
	}
	for _, c := range got {
		if c.Node.ID == n.ID {
			return
		}
	}
	t.Errorf("expected TBD-labelled node to appear in placeholders; got %d results", len(got))
}

func TestFindPlaceholders_OpenQuestion(t *testing.T) {
	s := newStore(t)
	n := mustAddNode(t, s, "open question: should we use gRPC", "ph-oq")
	other := mustAddNode(t, s, "service layer", "ph-oq")
	if _, err := s.AddEdge(other.ID, n.ID, "depends_on", "blocked"); err != nil {
		t.Fatalf("AddEdge: %v", err)
	}
	got, err := s.FindPlaceholders("ph-oq", 10, 30, 60, nil)
	if err != nil {
		t.Fatalf("FindPlaceholders: %v", err)
	}
	for _, c := range got {
		if c.Node.ID == n.ID {
			return
		}
	}
	t.Errorf("expected open-question node to appear in placeholders; got %d results", len(got))
}

func TestFindPlaceholders_StaleIssue(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	s, err := db.New(dbPath)
	if err != nil {
		t.Fatalf("db.New: %v", err)
	}
	t.Cleanup(func() { s.Close() })

	n, err := s.AddNode("auth flakiness", "desc", "why", "ph-issue", nil, "", "issue")
	if err != nil {
		t.Fatalf("AddNode: %v", err)
	}
	other, err := s.AddNode("issue anchor", "desc", "why", "ph-issue", nil, "", "")
	if err != nil {
		t.Fatalf("AddNode anchor: %v", err)
	}
	if _, err := s.AddEdge(n.ID, other.ID, "connects_to", "related"); err != nil {
		t.Fatalf("AddEdge: %v", err)
	}

	rawDB, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	old := time.Now().UTC().AddDate(0, 0, -31).Format("2006-01-02T15:04:05Z")
	if _, err := rawDB.Exec(`UPDATE nodes SET created_at = ? WHERE id = ?`, old, n.ID); err != nil {
		t.Fatalf("backdate: %v", err)
	}
	rawDB.Close()

	got, err := s.FindPlaceholders("ph-issue", 10, 30, 60, nil)
	if err != nil {
		t.Fatalf("FindPlaceholders: %v", err)
	}
	for _, c := range got {
		if c.Node.ID == n.ID {
			return
		}
	}
	t.Errorf("expected stale issue node to appear in placeholders; got %d results", len(got))
}

func TestFindPlaceholders_StaleGoal_NoResolution(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	s, err := db.New(dbPath)
	if err != nil {
		t.Fatalf("db.New: %v", err)
	}
	t.Cleanup(func() { s.Close() })

	n, err := s.AddNode("reduce p99 latency", "desc", "why", "ph-goal", nil, "", "goal")
	if err != nil {
		t.Fatalf("AddNode: %v", err)
	}
	other, err := s.AddNode("infra work", "desc", "why", "ph-goal", nil, "", "")
	if err != nil {
		t.Fatalf("AddNode anchor: %v", err)
	}
	if _, err := s.AddEdge(n.ID, other.ID, "connects_to", "related"); err != nil {
		t.Fatalf("AddEdge: %v", err)
	}

	rawDB, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	old := time.Now().UTC().AddDate(0, 0, -61).Format("2006-01-02T15:04:05Z")
	if _, err := rawDB.Exec(`UPDATE nodes SET created_at = ? WHERE id = ?`, old, n.ID); err != nil {
		t.Fatalf("backdate: %v", err)
	}
	rawDB.Close()

	got, err := s.FindPlaceholders("ph-goal", 10, 30, 60, nil)
	if err != nil {
		t.Fatalf("FindPlaceholders: %v", err)
	}
	for _, c := range got {
		if c.Node.ID == n.ID {
			return
		}
	}
	t.Errorf("expected stale goal to appear in placeholders; got %d results", len(got))
}

func TestFindPlaceholders_StaleGoal_WithResolution(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	s, err := db.New(dbPath)
	if err != nil {
		t.Fatalf("db.New: %v", err)
	}
	t.Cleanup(func() { s.Close() })

	n, err := s.AddNode("reduce p99 latency", "desc", "why", "ph-goal-res", nil, "", "goal")
	if err != nil {
		t.Fatalf("AddNode: %v", err)
	}
	other, err := s.AddNode("infra shipped", "desc", "why", "ph-goal-res", nil, "", "")
	if err != nil {
		t.Fatalf("AddNode anchor: %v", err)
	}
	if _, err := s.AddEdge(n.ID, other.ID, "led_to", "completed"); err != nil {
		t.Fatalf("AddEdge led_to: %v", err)
	}

	rawDB, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	old := time.Now().UTC().AddDate(0, 0, -61).Format("2006-01-02T15:04:05Z")
	if _, err := rawDB.Exec(`UPDATE nodes SET created_at = ? WHERE id = ?`, old, n.ID); err != nil {
		t.Fatalf("backdate: %v", err)
	}
	rawDB.Close()

	got, err := s.FindPlaceholders("ph-goal-res", 10, 30, 60, nil)
	if err != nil {
		t.Fatalf("FindPlaceholders: %v", err)
	}
	for _, c := range got {
		if c.Node.ID == n.ID {
			t.Errorf("goal with led_to resolution edge must not appear in placeholders")
			return
		}
	}
}

func TestFindPlaceholders_Orphan(t *testing.T) {
	s := newStore(t)
	n := mustAddNode(t, s, "TBD: decide on infra", "ph-orphan")
	_ = n
	got, err := s.FindPlaceholders("ph-orphan", 10, 30, 60, nil)
	if err != nil {
		t.Fatalf("FindPlaceholders: %v", err)
	}
	for _, c := range got {
		if c.Node.ID == n.ID {
			t.Errorf("orphan node (no edges) must not appear in placeholders; it belongs in orphans mode")
			return
		}
	}
}

// ── STORY-013: configurable keyword lists ─────────────────────────────────────

// TestFindDrift_CustomSupersededKeywords: setting drift_superseded_keywords
// replaces the English defaults for Rule 3 entirely — only the configured word
// is matched; the former defaults no longer trigger.
func TestFindDrift_CustomSupersededKeywords(t *testing.T) {
	s := newStore(t)
	if _, err := s.DB().Exec(`INSERT INTO config(key,value) VALUES('drift_superseded_keywords','["veraltet"]')`); err != nil {
		t.Fatalf("set config: %v", err)
	}

	domain := "kw-superseded"
	custom := mustAddNode(t, s, "veraltet auth approach", domain)
	english := mustAddNode(t, s, "old auth approach", domain)

	candidates, err := s.FindDrift(domain, 100, nil, nil, "", 2)
	if err != nil {
		t.Fatalf("FindDrift: %v", err)
	}
	ids := make(map[string]bool)
	for _, c := range candidates {
		ids[c.Node.ID] = true
	}
	if !ids[custom.ID] {
		t.Errorf("node with custom keyword 'veraltet' should be flagged by Rule 3")
	}
	if ids[english.ID] {
		t.Errorf("node with English default 'old' should NOT be flagged when custom keywords are set")
	}
}

// TestFindDrift_DefaultSupersededKeywords_WhenConfigAbsent: without a config
// entry the English defaults must still apply.
func TestFindDrift_DefaultSupersededKeywords_WhenConfigAbsent(t *testing.T) {
	s := newStore(t)
	domain := "kw-superseded-default"
	n := mustAddNode(t, s, "deprecated payment flow", domain)

	candidates, err := s.FindDrift(domain, 100, nil, nil, "", 2)
	if err != nil {
		t.Fatalf("FindDrift: %v", err)
	}
	for _, c := range candidates {
		if c.Node.ID == n.ID {
			return
		}
	}
	t.Errorf("node with default keyword 'deprecated' should be flagged when no config key is set")
}

// TestFindDrift_CustomOpenQuestionKeywords: setting drift_open_question_keywords
// replaces the English defaults for Rule 4 entirely.
func TestFindDrift_CustomOpenQuestionKeywords(t *testing.T) {
	s := newStore(t)
	if _, err := s.DB().Exec(`INSERT INTO config(key,value) VALUES('drift_open_question_keywords','["klären"]')`); err != nil {
		t.Fatalf("set config: %v", err)
	}

	domain := "kw-openq"
	custom, _ := s.AddNode("klären: service mesh approach", "desc", "why", domain, nil, "", "")
	english, _ := s.AddNode("tbd: service mesh approach", "desc", "why", domain, nil, "", "")

	// Backdate both nodes so they exceed the 30-day age filter.
	old := time.Now().UTC().AddDate(0, 0, -31).Format("2006-01-02T15:04:05Z")
	s.DB().Exec(`UPDATE nodes SET created_at = ?, updated_at = ? WHERE id IN (?, ?)`, old, old, custom.ID, english.ID)

	candidates, err := s.FindDrift(domain, 100, nil, nil, "", 2)
	if err != nil {
		t.Fatalf("FindDrift: %v", err)
	}
	ids := make(map[string]bool)
	for _, c := range candidates {
		ids[c.Node.ID] = true
	}
	if !ids[custom.ID] {
		t.Errorf("node with custom keyword 'klären' should be flagged by Rule 4")
	}
	if ids[english.ID] {
		t.Errorf("node with English default 'tbd' should NOT be flagged when custom keywords are set")
	}
}

// TestFindDrift_CustomCompletionKeywords: setting drift_completion_keywords
// replaces the English defaults for Rule 8's completion detection.
func TestFindDrift_CustomCompletionKeywords(t *testing.T) {
	s := newStore(t)
	if _, err := s.DB().Exec(`INSERT INTO config(key,value) VALUES('drift_completion_keywords','["abgeschlossen"]')`); err != nil {
		t.Fatalf("set config: %v", err)
	}

	domain := "kw-completion"
	goal := mustAddNodeWithKind(t, s, "Story needed: gateway work", domain, "goal")
	customTarget := mustAddNode(t, s, "gateway work abgeschlossen", domain)
	if _, err := s.AddEdge(goal.ID, customTarget.ID, "connects_to", "goal to custom"); err != nil {
		t.Fatalf("AddEdge: %v", err)
	}

	goal2 := mustAddNodeWithKind(t, s, "Story needed: other work", domain, "goal")
	englishTarget := mustAddNode(t, s, "other work done", domain)
	if _, err := s.AddEdge(goal2.ID, englishTarget.ID, "connects_to", "goal to english"); err != nil {
		t.Fatalf("AddEdge: %v", err)
	}

	candidates, err := s.FindDrift(domain, 100, nil, nil, "", 2)
	if err != nil {
		t.Fatalf("FindDrift: %v", err)
	}
	ids := make(map[string]bool)
	for _, c := range candidates {
		ids[c.Node.ID] = true
	}
	if !ids[goal.ID] {
		t.Errorf("goal connected to custom-keyword target should be flagged by Rule 8")
	}
	if ids[goal2.ID] {
		t.Errorf("goal connected to English-default 'done' target should NOT be flagged when custom keywords are set")
	}
}

// TestFindPlaceholders_CustomPlaceholderKeywords: setting drift_placeholder_keywords
// replaces the English defaults for FindPlaceholders.
func TestFindPlaceholders_CustomPlaceholderKeywords(t *testing.T) {
	s := newStore(t)
	if _, err := s.DB().Exec(`INSERT INTO config(key,value) VALUES('drift_placeholder_keywords','["zu erledigen"]')`); err != nil {
		t.Fatalf("set config: %v", err)
	}

	domain := "kw-placeholder"
	custom := mustAddNode(t, s, "zu erledigen: auth redesign", domain)
	english := mustAddNode(t, s, "tbd: auth redesign", domain)
	anchor := mustAddNode(t, s, "auth service", domain)
	s.AddEdge(custom.ID, anchor.ID, "connects_to", "")
	s.AddEdge(english.ID, anchor.ID, "connects_to", "")

	got, err := s.FindPlaceholders(domain, 10, 30, 60, nil)
	if err != nil {
		t.Fatalf("FindPlaceholders: %v", err)
	}
	ids := make(map[string]bool)
	for _, c := range got {
		ids[c.Node.ID] = true
	}
	if !ids[custom.ID] {
		t.Errorf("node with custom keyword 'zu erledigen' should appear in placeholders")
	}
	if ids[english.ID] {
		t.Errorf("node with English default 'tbd' should NOT appear when custom keywords are set")
	}
}

// TestFindPlaceholders_DefaultPlaceholderKeywords_WhenConfigAbsent: without
// config the English defaults must still apply.
func TestFindPlaceholders_DefaultPlaceholderKeywords_WhenConfigAbsent(t *testing.T) {
	s := newStore(t)
	domain := "kw-placeholder-default"
	n := mustAddNode(t, s, "fixme: broken retry logic", domain)
	anchor := mustAddNode(t, s, "retry module", domain)
	s.AddEdge(n.ID, anchor.ID, "connects_to", "")

	got, err := s.FindPlaceholders(domain, 10, 30, 60, nil)
	if err != nil {
		t.Fatalf("FindPlaceholders: %v", err)
	}
	for _, c := range got {
		if c.Node.ID == n.ID {
			return
		}
	}
	t.Errorf("node with default keyword 'fixme' should appear in placeholders when no config key is set")
}

// TestLifecycleStates_CustomResolvedPrefix: setting lifecycle_resolved_prefix
// changes what label prefix marks a node as legacy-resolved.
func TestLifecycleStates_CustomResolvedPrefix(t *testing.T) {
	s := newStore(t)
	if _, err := s.DB().Exec(`INSERT INTO config(key,value) VALUES('lifecycle_resolved_prefix','["ERLEDIGT"]')`); err != nil {
		t.Fatalf("set config: %v", err)
	}

	domain := "kw-resolved-prefix"
	custom, _ := s.AddNode("ERLEDIGT: auth migration", "desc", "why", domain, nil, "", "decision")
	english, _ := s.AddNode("RESOLVED: auth migration", "desc", "why", domain, nil, "", "decision")

	states, err := s.LifecycleStates([]string{custom.ID, english.ID})
	if err != nil {
		t.Fatalf("LifecycleStates: %v", err)
	}
	if states[custom.ID] != db.LifecycleResolved {
		t.Errorf("node with custom prefix 'ERLEDIGT' should be LifecycleResolved; got %q", states[custom.ID])
	}
	if states[english.ID] == db.LifecycleResolved {
		t.Errorf("node with English default prefix 'RESOLVED' should NOT be LifecycleResolved when custom prefix is set; got %q", states[english.ID])
	}
}

// TestFindDrift_BlankKeywordListFallsBackToDefaults: a config keyword list
// containing only blank/whitespace entries must fall back to defaults —
// not produce LIKE '%%' which would match every live node.
func TestFindDrift_BlankKeywordListFallsBackToDefaults(t *testing.T) {
	s := newStore(t)
	if _, err := s.DB().Exec(`INSERT INTO config(key,value) VALUES(?,?)`,
		"drift_superseded_keywords", `["", "  "]`); err != nil {
		t.Fatalf("set config: %v", err)
	}
	domain := "kw-blank-fallback"
	deprecated, _ := s.AddNode("deprecated payment flow", "d", "w", domain, nil, "", "decision")
	other, _ := s.AddNode("active checkout flow", "d", "w", domain, nil, "", "decision")

	candidates, err := s.FindDrift(domain, 100, nil, nil, "", 2)
	if err != nil {
		t.Fatalf("FindDrift: %v", err)
	}
	ids := make(map[string]bool)
	for _, c := range candidates {
		ids[c.Node.ID] = true
	}
	if !ids[deprecated.ID] {
		t.Error("node matching default keyword 'deprecated' should be found after blank-only custom list falls back to defaults")
	}
	if ids[other.ID] {
		t.Error("non-matching node must not appear — blank list must not produce LIKE '%%' matching every node")
	}
}

// TestFindDrift_KeywordWithApostropheNoSQLError: a config keyword containing a
// single quote must not cause a SQL parse error in FindDrift or FindPlaceholders.
func TestFindDrift_KeywordWithApostropheNoSQLError(t *testing.T) {
	s := newStore(t)
	if _, err := s.DB().Exec(`INSERT INTO config(key,value) VALUES(?,?)`,
		"drift_superseded_keywords", `["n'est plus valide", "veraltet"]`); err != nil {
		t.Fatalf("set config: %v", err)
	}
	domain := "kw-apostrophe"
	s.AddNode("ce systeme n'est plus valide", "d", "w", domain, nil, "", "decision") //nolint:errcheck

	if _, err := s.FindDrift(domain, 100, nil, nil, "", 2); err != nil {
		t.Fatalf("FindDrift with apostrophe keyword must not return SQL error: %v", err)
	}
	if _, err := s.FindPlaceholders(domain, 100, 30, 60, nil); err != nil {
		t.Fatalf("FindPlaceholders with apostrophe keyword must not return SQL error: %v", err)
	}
}

// TestFindPlaceholders_KeywordCaseInsensitiveReason: an uppercase config keyword
// must appear correctly in the reason string — placeholderReason must lowercase
// the keyword before comparing, matching the SQL path in buildLikeOr.
func TestFindPlaceholders_KeywordCaseInsensitiveReason(t *testing.T) {
	s := newStore(t)
	if _, err := s.DB().Exec(`INSERT INTO config(key,value) VALUES(?,?)`,
		"drift_placeholder_keywords", `["PENDING_REVIEW"]`); err != nil {
		t.Fatalf("set config: %v", err)
	}
	domain := "kw-case-reason"
	n, _ := s.AddNode("pending_review: auth migration", "d", "w", domain, nil, "", "decision")
	other, _ := s.AddNode("storage layer decision", "d", "w", domain, nil, "", "decision")
	if _, err := s.AddEdge(n.ID, other.ID, "connects_to", "links"); err != nil {
		t.Fatalf("AddEdge: %v", err)
	}

	got, err := s.FindPlaceholders(domain, 10, 30, 60, nil)
	if err != nil {
		t.Fatalf("FindPlaceholders: %v", err)
	}
	for _, c := range got {
		if c.Node.ID == n.ID {
			if !strings.Contains(c.Reason, "PENDING_REVIEW") {
				t.Errorf("reason should contain keyword %q; got %q", "PENDING_REVIEW", c.Reason)
			}
			return
		}
	}
	t.Errorf("node with uppercase config keyword should appear in placeholders")
}

func TestFindPlaceholders_Archived(t *testing.T) {
	s := newStore(t)
	n := mustAddNode(t, s, "TODO: archived placeholder", "ph-archived")
	other := mustAddNode(t, s, "other", "ph-archived")
	if _, err := s.AddEdge(n.ID, other.ID, "connects_to", "rel"); err != nil {
		t.Fatalf("AddEdge: %v", err)
	}
	if err := s.ArchiveNode(n.ID, "test"); err != nil {
		t.Fatalf("ArchiveNode: %v", err)
	}
	got, err := s.FindPlaceholders("ph-archived", 10, 30, 60, nil)
	if err != nil {
		t.Fatalf("FindPlaceholders: %v", err)
	}
	for _, c := range got {
		if c.Node.ID == n.ID {
			t.Errorf("archived node must not appear in placeholders")
			return
		}
	}
}

func TestFindPlaceholders_CleanLabel(t *testing.T) {
	s := newStore(t)
	n := mustAddNode(t, s, "use WAL mode for SQLite", "ph-clean")
	other := mustAddNode(t, s, "storage layer", "ph-clean")
	if _, err := s.AddEdge(n.ID, other.ID, "governs", "applies to"); err != nil {
		t.Fatalf("AddEdge: %v", err)
	}
	got, err := s.FindPlaceholders("ph-clean", 10, 30, 60, nil)
	if err != nil {
		t.Fatalf("FindPlaceholders: %v", err)
	}
	for _, c := range got {
		if c.Node.ID == n.ID {
			t.Errorf("node with clean label and normal kind must not appear in placeholders")
			return
		}
	}
}

func TestFindKindCoverage_WhyMattersPattern(t *testing.T) {
	s := newStore(t)
	domain := "kind-cov-why"
	n, err := s.AddNode("plain label", "", "We verified the behaviour in staging", domain, nil, "", "decision")
	if err != nil {
		t.Fatalf("AddNode: %v", err)
	}
	result, err := s.FindKindCoverage(domain, 10, nil, nil)
	if err != nil {
		t.Fatalf("FindKindCoverage: %v", err)
	}
	found := false
	for _, c := range result.MigrationCandidates {
		if c.ID == n.ID {
			found = true
		}
	}
	if !found {
		t.Error("expected migration candidate when why_matters matches finding pattern")
	}
}

func TestFindKindCoverage_LongLabelIncluded(t *testing.T) {
	s := newStore(t)
	domain := "kind-cov-long-label"
	// A finding node (not 'decision') with a label > 120 chars — must appear in
	// migration_candidates because length(label) > 120.
	longLabel := strings.Repeat("a", 121)
	n, err := s.AddNode(longLabel, "", "", domain, nil, "", "finding")
	if err != nil {
		t.Fatalf("AddNode: %v", err)
	}
	result, err := s.FindKindCoverage(domain, 10, nil, nil)
	if err != nil {
		t.Fatalf("FindKindCoverage: %v", err)
	}
	found := false
	for _, c := range result.MigrationCandidates {
		if c.ID == n.ID {
			found = true
		}
	}
	if !found {
		t.Errorf("node with 121-char label must appear in migration_candidates; got %d candidates", len(result.MigrationCandidates))
	}
}

// TestFindDrift_ConnectedStale verifies Rule 9: a live node whose every edge
// endpoint has been archived is surfaced with reason "connected-stale".
func TestFindDrift_ConnectedStale(t *testing.T) {
	s := newStore(t)
	domain := "cs-drift-domain"

	// A is the node under test; B and C are its only neighbours.
	aNode := mustAddNode(t, s, "A connected-stale candidate", domain)
	bNode := mustAddNode(t, s, "B archived neighbour", domain)
	cNode := mustAddNode(t, s, "C archived neighbour", domain)

	if _, err := s.AddEdge(aNode.ID, bNode.ID, "depends_on", "needs B"); err != nil {
		t.Fatalf("AddEdge A->B: %v", err)
	}
	if _, err := s.AddEdge(aNode.ID, cNode.ID, "connects_to", "connects to C"); err != nil {
		t.Fatalf("AddEdge A->C: %v", err)
	}

	// Archive both neighbours.
	if err := s.ArchiveNode(bNode.ID, "test: archive B"); err != nil {
		t.Fatalf("ArchiveNode B: %v", err)
	}
	if err := s.ArchiveNode(cNode.ID, "test: archive C"); err != nil {
		t.Fatalf("ArchiveNode C: %v", err)
	}

	candidates, err := s.FindDrift(domain, 100, nil, nil, "", 2)
	if err != nil {
		t.Fatalf("FindDrift: %v", err)
	}

	var found bool
	for _, c := range candidates {
		if c.Node.ID == aNode.ID {
			found = true
			if c.Reason != "connected-stale: all connected neighbours have been archived" {
				t.Errorf("unexpected reason %q", c.Reason)
			}
		}
	}
	if !found {
		t.Errorf("connected-stale node A (%s) not returned by FindDrift; got %d candidates", aNode.ID, len(candidates))
	}
}

// TestFindDrift_ResolvedPair_NotSurfaced: a contradicts pair whose resolution
// edge was created after both nodes' last update must remain suppressed.
func TestFindDrift_ResolvedPair_NotSurfaced(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	s, err := db.New(dbPath)
	if err != nil {
		t.Fatalf("db.New: %v", err)
	}
	t.Cleanup(func() { s.Close() })

	nA := mustAddNode(t, s, "approach X", "rp-suppressed")
	nB := mustAddNode(t, s, "approach Y", "rp-suppressed")

	if _, err := s.AddEdge(nA.ID, nB.ID, "contradicts", "conflict"); err != nil {
		t.Fatalf("AddEdge contradicts: %v", err)
	}

	// Both nodes last updated at T-10s; resolution edge will be created at T (now).
	rawDB, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	past := time.Now().UTC().Add(-10 * time.Second)
	for _, id := range []string{nA.ID, nB.ID} {
		if _, err := rawDB.Exec(`UPDATE nodes SET updated_at = ? WHERE id = ?`, past, id); err != nil {
			rawDB.Close()
			t.Fatalf("backdate updated_at: %v", err)
		}
	}
	rawDB.Close()

	if _, err := s.AddEdge(nA.ID, nB.ID, "resolved", "agreed on approach X"); err != nil {
		t.Fatalf("AddEdge resolved: %v", err)
	}

	drift, err := s.FindDrift("rp-suppressed", 100, nil, nil, "", 2)
	if err != nil {
		t.Fatalf("FindDrift: %v", err)
	}
	for _, d := range drift {
		if d.ConflictsWith != nil &&
			((d.Node.ID == nA.ID && d.ConflictsWith.ID == nB.ID) ||
				(d.Node.ID == nB.ID && d.ConflictsWith.ID == nA.ID)) {
			t.Errorf("resolved pair should remain suppressed when resolution is newer than both nodes; got: %+v", d)
		}
	}
}

// TestFindDrift_ResolvedPair_RevivedAfterResolution: a contradicts pair where
// one node was revised after the resolution edge was created must be re-surfaced.
func TestFindDrift_ResolvedPair_RevivedAfterResolution(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	s, err := db.New(dbPath)
	if err != nil {
		t.Fatalf("db.New: %v", err)
	}
	t.Cleanup(func() { s.Close() })

	nA := mustAddNode(t, s, "approach P", "rp-revived")
	nB := mustAddNode(t, s, "approach Q", "rp-revived")

	if _, err := s.AddEdge(nA.ID, nB.ID, "contradicts", "conflict"); err != nil {
		t.Fatalf("AddEdge contradicts: %v", err)
	}
	resEdge, err := s.AddEdge(nA.ID, nB.ID, "resolved", "agreed on P")
	if err != nil {
		t.Fatalf("AddEdge resolved: %v", err)
	}

	// Backdate resolution edge and B to T-10s; A's updated_at stays at T (now).
	rawDB, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	past := time.Now().UTC().Add(-10 * time.Second)
	if _, err := rawDB.Exec(`UPDATE edges SET created_at = ? WHERE id = ?`, past, resEdge.ID); err != nil {
		rawDB.Close()
		t.Fatalf("backdate edge created_at: %v", err)
	}
	if _, err := rawDB.Exec(`UPDATE nodes SET updated_at = ? WHERE id = ?`, past, nB.ID); err != nil {
		rawDB.Close()
		t.Fatalf("backdate B updated_at: %v", err)
	}
	rawDB.Close()

	// A's updated_at is "now" (after the resolution edge) — simulates a revision.

	drift, err := s.FindDrift("rp-revived", 100, nil, nil, "", 2)
	if err != nil {
		t.Fatalf("FindDrift: %v", err)
	}
	found := false
	for _, d := range drift {
		if d.ConflictsWith != nil &&
			((d.Node.ID == nA.ID && d.ConflictsWith.ID == nB.ID) ||
				(d.Node.ID == nB.ID && d.ConflictsWith.ID == nA.ID)) {
			found = true
		}
	}
	if !found {
		t.Errorf("contradicts pair must be re-surfaced when node A was revised after the resolution edge")
	}
}

// TestFindDrift_ResolvedPair_BothRevisedAfterResolution: both nodes revised
// after the resolution must also re-surface the pair.
func TestFindDrift_ResolvedPair_BothRevisedAfterResolution(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	s, err := db.New(dbPath)
	if err != nil {
		t.Fatalf("db.New: %v", err)
	}
	t.Cleanup(func() { s.Close() })

	nA := mustAddNode(t, s, "approach R", "rp-both-revised")
	nB := mustAddNode(t, s, "approach S", "rp-both-revised")

	if _, err := s.AddEdge(nA.ID, nB.ID, "contradicts", "conflict"); err != nil {
		t.Fatalf("AddEdge contradicts: %v", err)
	}
	resEdge, err := s.AddEdge(nA.ID, nB.ID, "resolved", "agreed on R")
	if err != nil {
		t.Fatalf("AddEdge resolved: %v", err)
	}

	// Backdate resolution edge to T-10s; both nodes' updated_at remain at T (now).
	rawDB, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	past := time.Now().UTC().Add(-10 * time.Second)
	if _, err := rawDB.Exec(`UPDATE edges SET created_at = ? WHERE id = ?`, past, resEdge.ID); err != nil {
		rawDB.Close()
		t.Fatalf("backdate edge created_at: %v", err)
	}
	rawDB.Close()

	drift, err := s.FindDrift("rp-both-revised", 100, nil, nil, "", 2)
	if err != nil {
		t.Fatalf("FindDrift: %v", err)
	}
	found := false
	for _, d := range drift {
		if d.ConflictsWith != nil &&
			((d.Node.ID == nA.ID && d.ConflictsWith.ID == nB.ID) ||
				(d.Node.ID == nB.ID && d.ConflictsWith.ID == nA.ID)) {
			found = true
		}
	}
	if !found {
		t.Errorf("contradicts pair must be re-surfaced when both nodes were revised after the resolution edge")
	}
}

// TestFindDrift_ResolvedPair_SupersedesRevived: the timestamp guard applies to
// the 'supersedes' relationship too — a pair revived after a supersedes edge
// must be re-surfaced.
func TestFindDrift_ResolvedPair_SupersedesRevived(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	s, err := db.New(dbPath)
	if err != nil {
		t.Fatalf("db.New: %v", err)
	}
	t.Cleanup(func() { s.Close() })

	nA := mustAddNode(t, s, "approach V", "rp-supersedes-revived")
	nB := mustAddNode(t, s, "approach W", "rp-supersedes-revived")

	if _, err := s.AddEdge(nA.ID, nB.ID, "contradicts", "conflict"); err != nil {
		t.Fatalf("AddEdge contradicts: %v", err)
	}
	resEdge, err := s.AddEdge(nB.ID, nA.ID, "supersedes", "B supersedes A")
	if err != nil {
		t.Fatalf("AddEdge supersedes: %v", err)
	}

	// Backdate supersedes edge to T-10s; both nodes' updated_at remain at T (now).
	rawDB, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	past := time.Now().UTC().Add(-10 * time.Second)
	if _, err := rawDB.Exec(`UPDATE edges SET created_at = ? WHERE id = ?`, past, resEdge.ID); err != nil {
		rawDB.Close()
		t.Fatalf("backdate edge created_at: %v", err)
	}
	rawDB.Close()

	drift, err := s.FindDrift("rp-supersedes-revived", 100, nil, nil, "", 2)
	if err != nil {
		t.Fatalf("FindDrift: %v", err)
	}
	found := false
	for _, d := range drift {
		if d.ConflictsWith != nil &&
			((d.Node.ID == nA.ID && d.ConflictsWith.ID == nB.ID) ||
				(d.Node.ID == nB.ID && d.ConflictsWith.ID == nA.ID)) {
			found = true
		}
	}
	if !found {
		t.Errorf("contradicts pair must be re-surfaced when both nodes were revised after the supersedes resolution edge")
	}
}

// ── STORY-012: staleness clock uses updated_at ────────────────────────────────

// TestFindDrift_TransientNode_RevisedWithin7Days_NotFlagged verifies AC-STORY-012-20cd729b:
// a transient node revised within the last 7 days must not appear as stale even
// if it was created more than 7 days ago.
func TestFindDrift_TransientNode_RevisedWithin7Days_NotFlagged(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	s, err := db.New(dbPath)
	if err != nil {
		t.Fatalf("db.New: %v", err)
	}
	t.Cleanup(func() { s.Close() })

	n, err := s.AddNode("sprint ticket revised", "d", "w", "transient-revised", nil, "", "transient")
	if err != nil {
		t.Fatalf("AddNode: %v", err)
	}

	// created_at is 10 days ago; updated_at is 2 days ago — simulates a revision on day 8.
	rawDB, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	oldCreated := time.Now().UTC().AddDate(0, 0, -10).Format("2006-01-02T15:04:05Z")
	recentUpdated := time.Now().UTC().AddDate(0, 0, -2).Format("2006-01-02T15:04:05Z")
	if _, err := rawDB.Exec(`UPDATE nodes SET created_at = ?, updated_at = ? WHERE id = ?`, oldCreated, recentUpdated, n.ID); err != nil {
		rawDB.Close()
		t.Fatalf("set timestamps: %v", err)
	}
	rawDB.Close()

	candidates, err := s.FindDrift("transient-revised", 10, nil, nil, "", 2)
	if err != nil {
		t.Fatalf("FindDrift: %v", err)
	}
	for _, c := range candidates {
		if c.Node.ID == n.ID && strings.Contains(c.Reason, "transient") {
			t.Errorf("transient node revised 2 days ago must not appear as stale (created 10 days ago); got reason: %q", c.Reason)
		}
	}
}

// TestFindDrift_OpenQuestion_RevisedWithin30Days_NotFlagged verifies AC-STORY-012-1b856387:
// an open-question node revised within the last 30 days must not appear as stale
// even if it was created more than 30 days ago.
func TestFindDrift_OpenQuestion_RevisedWithin30Days_NotFlagged(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	s, err := db.New(dbPath)
	if err != nil {
		t.Fatalf("db.New: %v", err)
	}
	t.Cleanup(func() { s.Close() })

	n, err := s.AddNode("open question: should we migrate auth", "d", "w", "oq-revised", nil, "", "")
	if err != nil {
		t.Fatalf("AddNode: %v", err)
	}

	// created_at is 35 days ago; updated_at is 5 days ago — node was revised after the 30-day cutoff.
	rawDB, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	oldCreated := time.Now().UTC().AddDate(0, 0, -35).Format("2006-01-02T15:04:05Z")
	recentUpdated := time.Now().UTC().AddDate(0, 0, -5).Format("2006-01-02T15:04:05Z")
	if _, err := rawDB.Exec(`UPDATE nodes SET created_at = ?, updated_at = ? WHERE id = ?`, oldCreated, recentUpdated, n.ID); err != nil {
		rawDB.Close()
		t.Fatalf("set timestamps: %v", err)
	}
	rawDB.Close()

	candidates, err := s.FindDrift("oq-revised", 10, nil, nil, "", 2)
	if err != nil {
		t.Fatalf("FindDrift: %v", err)
	}
	for _, c := range candidates {
		if c.Node.ID == n.ID && strings.Contains(c.Reason, "open question") {
			t.Errorf("open-question node revised 5 days ago must not appear as stale (created 35 days ago); got reason: %q", c.Reason)
		}
	}
}

// TestFindDrift_TransientNode_NotRevisedFor7Days_StillFlagged verifies AC-STORY-012-2b55f048:
// a transient node whose last update is older than 7 days still appears in stale.
func TestFindDrift_TransientNode_NotRevisedFor7Days_StillFlagged(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	s, err := db.New(dbPath)
	if err != nil {
		t.Fatalf("db.New: %v", err)
	}
	t.Cleanup(func() { s.Close() })

	n, err := s.AddNode("sprint ticket never revised", "d", "w", "transient-unrevised", nil, "", "transient")
	if err != nil {
		t.Fatalf("AddNode: %v", err)
	}

	// Both created_at and updated_at are 8 days ago — node was never revised.
	rawDB, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	past := time.Now().UTC().AddDate(0, 0, -8).Format("2006-01-02T15:04:05Z")
	if _, err := rawDB.Exec(`UPDATE nodes SET created_at = ?, updated_at = ? WHERE id = ?`, past, past, n.ID); err != nil {
		rawDB.Close()
		t.Fatalf("backdate: %v", err)
	}
	rawDB.Close()

	candidates, err := s.FindDrift("transient-unrevised", 10, nil, nil, "", 2)
	if err != nil {
		t.Fatalf("FindDrift: %v", err)
	}
	found := false
	for _, c := range candidates {
		if c.Node.ID == n.ID {
			found = true
		}
	}
	if !found {
		t.Errorf("transient node not revised for 8 days must still appear as stale")
	}
}

// TestFindDrift_OpenQuestion_NotRevisedFor30Days_StillFlagged verifies AC-STORY-012-1717e0df:
// an open-question node whose last update is older than 30 days still appears in stale.
func TestFindDrift_OpenQuestion_NotRevisedFor30Days_StillFlagged(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	s, err := db.New(dbPath)
	if err != nil {
		t.Fatalf("db.New: %v", err)
	}
	t.Cleanup(func() { s.Close() })

	n, err := s.AddNode("open question: unresolved auth migration", "d", "w", "oq-unrevised", nil, "", "")
	if err != nil {
		t.Fatalf("AddNode: %v", err)
	}

	// Both created_at and updated_at are 35 days ago — node was never revised.
	rawDB, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	past := time.Now().UTC().AddDate(0, 0, -35).Format("2006-01-02T15:04:05Z")
	if _, err := rawDB.Exec(`UPDATE nodes SET created_at = ?, updated_at = ? WHERE id = ?`, past, past, n.ID); err != nil {
		rawDB.Close()
		t.Fatalf("backdate: %v", err)
	}
	rawDB.Close()

	candidates, err := s.FindDrift("oq-unrevised", 10, nil, nil, "", 2)
	if err != nil {
		t.Fatalf("FindDrift: %v", err)
	}
	found := false
	for _, c := range candidates {
		if c.Node.ID == n.ID && strings.Contains(c.Reason, "open question") {
			found = true
		}
	}
	if !found {
		t.Errorf("open-question node not revised for 35 days must still appear as stale")
	}
}

// TestFindDrift_ConnectedStale_LiveNeighbourExcluded verifies that a node with
// even one live neighbour is NOT returned as connected-stale.
func TestFindDrift_ConnectedStale_LiveNeighbourExcluded(t *testing.T) {
	s := newStore(t)
	domain := "cs-live-domain"

	aNode := mustAddNode(t, s, "A has live neighbour", domain)
	bNode := mustAddNode(t, s, "B archived", domain)
	cNode := mustAddNode(t, s, "C still live", domain)

	if _, err := s.AddEdge(aNode.ID, bNode.ID, "depends_on", "needs B"); err != nil {
		t.Fatalf("AddEdge A->B: %v", err)
	}
	if _, err := s.AddEdge(aNode.ID, cNode.ID, "connects_to", "connects to C"); err != nil {
		t.Fatalf("AddEdge A->C: %v", err)
	}

	// Only archive B; C remains live.
	if err := s.ArchiveNode(bNode.ID, "test: archive B"); err != nil {
		t.Fatalf("ArchiveNode B: %v", err)
	}

	candidates, err := s.FindDrift(domain, 100, nil, nil, "", 2)
	if err != nil {
		t.Fatalf("FindDrift: %v", err)
	}
	for _, c := range candidates {
		if c.Node.ID == aNode.ID && c.Reason == "connected-stale: all connected neighbours have been archived" {
			t.Errorf("node A must not be connected-stale when it still has a live neighbour C")
		}
	}
}

// setOpenQuestionTimestamps opens the store's file directly and sets the
// occurred_at and updated_at columns of one node. created_at is set to the
// older of the two so the row stays internally consistent.
func setOpenQuestionTimestamps(t *testing.T, dbPath, nodeID string, occurredAt, updatedAt time.Time) {
	t.Helper()
	rawDB, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("open raw db: %v", err)
	}
	defer rawDB.Close()
	createdAt := updatedAt
	if occurredAt.Before(createdAt) {
		createdAt = occurredAt
	}
	const layout = "2006-01-02T15:04:05Z"
	if _, err := rawDB.Exec(`UPDATE nodes SET occurred_at = ?, created_at = ?, updated_at = ? WHERE id = ?`,
		occurredAt.Format(layout), createdAt.Format(layout), updatedAt.Format(layout), nodeID); err != nil {
		t.Fatalf("set timestamps: %v", err)
	}
}

// findDriftHasOpenQuestion reports whether FindDrift flags nodeID as a stale
// open question in the given domain.
func findDriftHasOpenQuestion(t *testing.T, s *db.Store, domain, nodeID string) bool {
	t.Helper()
	candidates, err := s.FindDrift(domain, 50, nil, nil, "", 2)
	if err != nil {
		t.Fatalf("FindDrift: %v", err)
	}
	for _, c := range candidates {
		if c.Node.ID == nodeID && strings.Contains(c.Reason, "open question") {
			return true
		}
	}
	return false
}

// TestFindDrift_OpenQuestion_OldOccurredAt_RevisedToday_NotFlagged closes the
// STORY-012 gap for nodes with occurred_at set (STORY-023, Option A): a revise
// restarts the open-question clock whatever occurred_at says.
func TestFindDrift_OpenQuestion_OldOccurredAt_RevisedToday_NotFlagged(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "test.db")
	s, err := db.New(dbPath)
	if err != nil {
		t.Fatalf("db.New: %v", err)
	}
	t.Cleanup(func() { s.Close() })

	n, err := s.AddNode("open question: which queue to adopt", "d", "w", "oq-occurred-revised", nil, "", "")
	if err != nil {
		t.Fatalf("AddNode: %v", err)
	}
	now := time.Now().UTC()
	setOpenQuestionTimestamps(t, dbPath, n.ID, now.AddDate(0, 0, -60), now)

	if findDriftHasOpenQuestion(t, s, "oq-occurred-revised", n.ID) {
		t.Error("open question with occurred_at 60 days ago but revised today must not be flagged stale")
	}
}

// TestFindDrift_OpenQuestion_OldOccurredAt_NotRevised_Flagged verifies the
// open-question rule still fires when the node has not been revised for more
// than 30 days and occurred_at is also old.
func TestFindDrift_OpenQuestion_OldOccurredAt_NotRevised_Flagged(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "test.db")
	s, err := db.New(dbPath)
	if err != nil {
		t.Fatalf("db.New: %v", err)
	}
	t.Cleanup(func() { s.Close() })

	n, err := s.AddNode("open question: which queue to adopt", "d", "w", "oq-occurred-unrevised", nil, "", "")
	if err != nil {
		t.Fatalf("AddNode: %v", err)
	}
	old := time.Now().UTC().AddDate(0, 0, -60)
	setOpenQuestionTimestamps(t, dbPath, n.ID, old, old)

	if !findDriftHasOpenQuestion(t, s, "oq-occurred-unrevised", n.ID) {
		t.Error("open question not revised for 60 days must be flagged stale")
	}
}

// TestFindDrift_OpenQuestion_RecentOccurredAt_NotRevised_Flagged pins Option A:
// occurred_at plays no part in the open-question rule. A recent occurred_at
// does not keep a node quiet when it has not been revised for 30 days.
func TestFindDrift_OpenQuestion_RecentOccurredAt_NotRevised_Flagged(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "test.db")
	s, err := db.New(dbPath)
	if err != nil {
		t.Fatalf("db.New: %v", err)
	}
	t.Cleanup(func() { s.Close() })

	n, err := s.AddNode("open question: which queue to adopt", "d", "w", "oq-occurred-recent", nil, "", "")
	if err != nil {
		t.Fatalf("AddNode: %v", err)
	}
	now := time.Now().UTC()
	setOpenQuestionTimestamps(t, dbPath, n.ID, now.AddDate(0, 0, 10), now.AddDate(0, 0, -60))

	if !findDriftHasOpenQuestion(t, s, "oq-occurred-recent", n.ID) {
		t.Error("open question not revised for 60 days must be flagged stale even with a future occurred_at")
	}
}
