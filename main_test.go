package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/corbym/memoryweb/db"
)

func newTestStore(t *testing.T) (*db.Store, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	s, err := db.New(path)
	if err != nil {
		t.Fatalf("db.New: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s, path
}

func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	os.Stdout = w
	fn()
	w.Close()
	os.Stdout = old

	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read captured stdout: %v", err)
	}
	return string(out)
}

func TestPrintLiveRemaining_SilentWithoutDomain(t *testing.T) {
	out := captureStdout(t, func() {
		printLiveRemaining(db.PurgeResult{LiveRemaining: 3}, "", false)
	})
	if out != "" {
		t.Errorf("expected no output when domain is unscoped, got %q", out)
	}
}

func TestPrintLiveRemaining_SilentWhenIncludeLiveUsed(t *testing.T) {
	out := captureStdout(t, func() {
		printLiveRemaining(db.PurgeResult{LiveRemaining: 0}, "recordari-commercial", true)
	})
	if out != "" {
		t.Errorf("expected no output when includeLive already swept up live nodes, got %q", out)
	}
}

func TestPrintLiveRemaining_SilentWhenNoneRemain(t *testing.T) {
	out := captureStdout(t, func() {
		printLiveRemaining(db.PurgeResult{LiveRemaining: 0}, "recordari-commercial", false)
	})
	if out != "" {
		t.Errorf("expected no output when LiveRemaining is 0, got %q", out)
	}
}

func TestPrintLiveRemaining_WarnsWhenLiveNodesRemain(t *testing.T) {
	out := captureStdout(t, func() {
		printLiveRemaining(db.PurgeResult{LiveRemaining: 2}, "recordari-commercial", false)
	})
	if !strings.Contains(out, "2 live node(s)") || !strings.Contains(out, "recordari-commercial") {
		t.Errorf("expected a note naming the domain and live count, got %q", out)
	}
	if !strings.Contains(out, "--include-live") {
		t.Errorf("expected the note to mention --include-live as the escape hatch, got %q", out)
	}
}

func TestDrawProgressBar_Format(t *testing.T) {
	var buf bytes.Buffer
	drawProgressBar(&buf, 5, 10)
	got := buf.String()

	if !strings.HasPrefix(got, "\r") {
		t.Errorf("progress bar should start with \\r; got %q", got)
	}
	if !strings.Contains(got, "5/10") {
		t.Errorf("progress bar should contain '5/10'; got %q", got)
	}
	if !strings.Contains(got, "50%") {
		t.Errorf("progress bar should contain '50%%'; got %q", got)
	}
	if !strings.Contains(got, "[") || !strings.Contains(got, "]") {
		t.Errorf("progress bar should contain '[' and ']'; got %q", got)
	}
}

func TestDrawProgressBar_Complete(t *testing.T) {
	var buf bytes.Buffer
	drawProgressBar(&buf, 10, 10)
	got := buf.String()

	if !strings.Contains(got, "10/10") {
		t.Errorf("complete bar should show '10/10'; got %q", got)
	}
	if !strings.Contains(got, "100%") {
		t.Errorf("complete bar should show '100%%'; got %q", got)
	}
	// At 100% the bar should be all '=' with no '>'
	if strings.Contains(got, ">") {
		t.Errorf("complete bar should not contain '>'; got %q", got)
	}
}

func TestDrawProgressBar_First(t *testing.T) {
	var buf bytes.Buffer
	drawProgressBar(&buf, 1, 100)
	got := buf.String()

	if !strings.Contains(got, "1/100") {
		t.Errorf("first step should show '1/100'; got %q", got)
	}
	// Should contain the '>' cursor marker
	if !strings.Contains(got, ">") {
		t.Errorf("in-progress bar should contain '>'; got %q", got)
	}
}

// CR-14: drawProgressBar with total=0 must not divide by zero (NaN %).
func TestDrawProgressBar_ZeroTotal(t *testing.T) {
	var buf bytes.Buffer
	drawProgressBar(&buf, 0, 0)
	got := buf.String()

	if strings.Contains(got, "NaN") {
		t.Errorf("zero-total bar must not emit NaN; got %q", got)
	}
	if !strings.Contains(got, "0/0") {
		t.Errorf("zero-total bar should show '0/0'; got %q", got)
	}
	if !strings.Contains(got, "0%") {
		t.Errorf("zero-total bar should show 0%%; got %q", got)
	}
}

// CR-13: waitForOllamaReady must report ready when the endpoint answers.
func TestWaitForOllamaReady_Reachable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, "ok")
	}))
	defer srv.Close()

	if !waitForOllamaReady(srv.Client(), srv.URL, time.Now().Add(5*time.Second)) {
		t.Error("expected ready=true for a reachable endpoint")
	}
}

// CR-13: waitForOllamaReady must report not-ready without hanging when the
// endpoint never answers and the deadline has already passed.
func TestWaitForOllamaReady_UnreachableExpiredDeadline(t *testing.T) {
	client := &http.Client{Timeout: 500 * time.Millisecond}
	deadline := time.Now().Add(-time.Second)

	start := time.Now()
	ready := waitForOllamaReady(client, "http://127.0.0.1:1/api/tags", deadline)
	if ready {
		t.Error("expected ready=false for an unreachable endpoint")
	}
	if since := time.Since(start); since > 3*time.Second {
		t.Errorf("expired deadline must return immediately; took %v", since)
	}
}

// ── OLLAMA_HOST resolution tests (issue #39) ──────────────────────────────────
//
// These use a real net.Listen on an ephemeral port rather than asserting on
// "already running" / "reachable" text, because this dev environment (and
// many others) has a real Ollama server on the default localhost:11434 — a
// test that only checks the outcome would pass against the old, unfixed code
// too, since the old code would also reach that real server. Asserting that
// OUR listener was actually dialed is the only way to prove OLLAMA_HOST was
// consulted at all.

// TestOllamaDialAddr_StripsScheme verifies ollamaDialAddr strips the scheme
// from db.OllamaHost()'s result, since net.Dial rejects a scheme-prefixed
// address.
func TestOllamaDialAddr_StripsScheme(t *testing.T) {
	t.Setenv("OLLAMA_HOST", "http://example.test:1234")
	if got := ollamaDialAddr(); got != "example.test:1234" {
		t.Errorf("got %q, want %q", got, "example.test:1234")
	}
}

// TestOllamaTCPReachable_UsesOllamaHost proves ollamaTCPReachable dials the
// OLLAMA_HOST-configured address rather than only ever checking the
// compiled-in localhost:11434 default.
func TestOllamaTCPReachable_UsesOllamaHost(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	dialed := make(chan struct{}, 1)
	go func() {
		conn, err := ln.Accept()
		if err == nil {
			conn.Close()
			dialed <- struct{}{}
		}
	}()

	t.Setenv("OLLAMA_HOST", ln.Addr().String())

	if !ollamaTCPReachable(2 * time.Second) {
		t.Error("expected ollamaTCPReachable to report true for the OLLAMA_HOST-configured listener")
	}
	select {
	case <-dialed:
	case <-time.After(2 * time.Second):
		t.Error("ollamaTCPReachable did not actually dial the OLLAMA_HOST-configured address")
	}
}

// TestOllamaTCPReachable_UnreachableWhenOllamaHostDown verifies a closed
// OLLAMA_HOST target is reported unreachable rather than falling back to the
// default address (which may well have a real Ollama instance behind it).
func TestOllamaTCPReachable_UnreachableWhenOllamaHostDown(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	ln.Close() // closed immediately so the port refuses connections

	t.Setenv("OLLAMA_HOST", addr)

	if ollamaTCPReachable(500 * time.Millisecond) {
		t.Error("expected ollamaTCPReachable to report false for a closed OLLAMA_HOST target")
	}
}

// TestSetupStartOllama_AlreadyRunning_UsesOllamaHost verifies setupStartOllama
// checks the OLLAMA_HOST-configured address for "already running" instead of
// only ever checking the compiled-in localhost:11434 default.
func TestSetupStartOllama_AlreadyRunning_UsesOllamaHost(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	dialed := make(chan struct{}, 1)
	go func() {
		conn, err := ln.Accept()
		if err == nil {
			conn.Close()
			dialed <- struct{}{}
		}
	}()

	t.Setenv("OLLAMA_HOST", ln.Addr().String())

	var buf bytes.Buffer
	if err := setupStartOllama(&buf, false); err != nil {
		t.Fatalf("setupStartOllama: %v", err)
	}
	if !strings.Contains(buf.String(), "already running") {
		t.Errorf("expected %q, got: %q", "already running", buf.String())
	}
	select {
	case <-dialed:
	case <-time.After(2 * time.Second):
		t.Error("setupStartOllama did not dial the OLLAMA_HOST-configured address")
	}
}

// TestSetupStartOllama_OllamaHostSetButUnreachable_DoesNotSpawnLocal verifies
// that when OLLAMA_HOST is explicitly set to an unreachable address,
// setupStartOllama fails fast with an error instead of falling through to
// spawn a local "ollama serve" — which could never satisfy a configured
// remote/container target, and would leave an orphaned or failing local
// process behind. Code-review regression test for issue #39.
func TestSetupStartOllama_OllamaHostSetButUnreachable_DoesNotSpawnLocal(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	ln.Close() // closed immediately so it refuses connections

	t.Setenv("OLLAMA_HOST", addr)

	var buf bytes.Buffer
	start := time.Now()
	err = setupStartOllama(&buf, false)
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("expected an error when OLLAMA_HOST is set but unreachable")
	}
	if !strings.Contains(err.Error(), "OLLAMA_HOST") {
		t.Errorf("expected error to mention OLLAMA_HOST; got: %v", err)
	}
	if elapsed > 5*time.Second {
		t.Errorf("expected setupStartOllama to fail fast instead of spawning+polling a local server; took %v", elapsed)
	}
}

// ── runDoctor tests ───────────────────────────────────────────────────────────

// TestRunBackfill_SupplementaryOnlyOllamaDown_PrintsWarning verifies that when
// all nodes already have a legacy embedding (pre-v16 install) but lack per-field
// embeddings, and Ollama is unavailable, runBackfill prints the Ollama-unavailable
// warning rather than the false "All embeddings are up to date." message.
func TestRunBackfill_SupplementaryOnlyOllamaDown_PrintsWarning(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		embedding := make([]float32, 1024)
		resp := map[string]any{"embeddings": []any{embedding}}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()
	t.Setenv("MEMORYWEB_OLLAMA_ENDPOINT", srv.URL)

	store, _ := newTestStore(t)
	if !store.VecFieldsAvailable() {
		t.Skip("per-field embedding tables not available")
	}
	if _, err := store.AddNode("test node", "desc", "why", "proj", nil, "", "decision"); err != nil {
		t.Fatalf("AddNode: %v", err)
	}
	// Simulate pre-v16 state: clear field embeddings, keep legacy embedding.
	if err := store.ClearFieldEmbeddings(); err != nil {
		t.Fatalf("ClearFieldEmbeddings: %v", err)
	}

	// Disable Ollama so the supplementary pass cannot write field embeddings.
	t.Setenv("MEMORYWEB_OLLAMA_ENDPOINT", "disabled")

	var buf bytes.Buffer
	if err := runBackfill(store, &buf, false); err != nil {
		t.Fatalf("runBackfill: %v", err)
	}
	out := buf.String()
	if strings.Contains(out, "All embeddings are up to date") {
		t.Errorf("expected Ollama warning, not false 'up to date' message; got: %q", out)
	}
	if !strings.Contains(out, "No embeddings stored") {
		t.Errorf("expected 'No embeddings stored' Ollama warning; got: %q", out)
	}
}

func TestRunDoctor_TextOutput_ContainsSections(t *testing.T) {
	store, dbPath := newTestStore(t)
	home := t.TempDir() // no hooks configured

	var buf bytes.Buffer
	runDoctor(store, &buf, dbPath, home, false)
	out := buf.String()

	for _, want := range []string{
		"Database:", "sqlite-vec:", "Ollama binary:", "Ollama server:", "Ollama model:",
		"Claude hooks:", "Graph:", "Drift:", "Last activity:", "Update:",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("expected section %q in output; got:\n%s", want, out)
		}
	}
}

func TestRunDoctor_DatabaseCheck_PassesOnFreshDB(t *testing.T) {
	store, dbPath := newTestStore(t)
	home := t.TempDir()

	var buf bytes.Buffer
	runDoctor(store, &buf, dbPath, home, false)
	out := buf.String()

	// The fresh DB should report a passing database check.
	if !strings.Contains(out, "[✓] Database:") {
		t.Errorf("fresh DB should produce [✓] Database; got:\n%s", out)
	}
	// The DB path should appear in the output.
	if !strings.Contains(out, dbPath) {
		t.Errorf("DB path should appear in output; got:\n%s", out)
	}
}

func TestRunDoctor_HooksCheck_FailsWhenNoSettings(t *testing.T) {
	store, dbPath := newTestStore(t)
	home := t.TempDir() // no .claude/settings.json

	var buf bytes.Buffer
	runDoctor(store, &buf, dbPath, home, false)
	out := buf.String()

	if !strings.Contains(out, "[✗] Claude hooks:") {
		t.Errorf("missing hooks should produce [✗] Claude hooks; got:\n%s", out)
	}
}

func TestRunDoctor_ReturnsFalse_WhenHooksMissing(t *testing.T) {
	store, dbPath := newTestStore(t)
	home := t.TempDir() // no hooks → "fail"

	var buf bytes.Buffer
	passed := runDoctor(store, &buf, dbPath, home, false)

	// Hooks fail means overall result is false.
	if passed {
		t.Errorf("runDoctor should return false when hooks are missing; output:\n%s", buf.String())
	}
}

func TestRunDoctor_JSONOutput_ValidSchema(t *testing.T) {
	store, dbPath := newTestStore(t)
	home := t.TempDir()

	var buf bytes.Buffer
	runDoctor(store, &buf, dbPath, home, true)

	var report DoctorReport
	if err := json.Unmarshal(buf.Bytes(), &report); err != nil {
		t.Fatalf("JSON output is not valid: %v\nraw: %s", err, buf.String())
	}
	if len(report.Checks) == 0 {
		t.Error("JSON report should contain at least one check")
	}
	for _, c := range report.Checks {
		if c.Name == "" {
			t.Error("every check should have a non-empty Name")
		}
		switch c.Status {
		case "ok", "fail", "warn", "info":
			// valid
		default:
			t.Errorf("unexpected status %q in check %q", c.Status, c.Name)
		}
	}
}

func TestRunDoctor_GraphStats_ReflectAddedNode(t *testing.T) {
	store, dbPath := newTestStore(t)
	home := t.TempDir()

	// Add a node so the graph stats show something meaningful.
	if _, err := store.AddNode("test node", "desc", "why", "test-domain", nil, "", ""); err != nil {
		t.Fatalf("AddNode: %v", err)
	}

	var buf bytes.Buffer
	runDoctor(store, &buf, dbPath, home, false)
	out := buf.String()

	if !strings.Contains(out, "1 live") {
		t.Errorf("expected '1 live' in graph stats; got:\n%s", out)
	}
	if !strings.Contains(out, "test-domain") {
		t.Errorf("expected domain 'test-domain' in graph stats; got:\n%s", out)
	}
}

func TestRunDoctor_DriftSnapshot_ShowsCandidate(t *testing.T) {
	store, dbPath := newTestStore(t)
	home := t.TempDir()

	// Add a node whose label contains "deprecated" so drift detects it.
	if _, err := store.AddNode("deprecated old feature", "d", "w", "test-domain", nil, "", ""); err != nil {
		t.Fatalf("AddNode: %v", err)
	}

	var buf bytes.Buffer
	runDoctor(store, &buf, dbPath, home, false)
	out := buf.String()

	if !strings.Contains(out, "1 candidate") {
		t.Errorf("expected '1 candidate' in drift line; got:\n%s", out)
	}
}

func TestRunDoctor_DriftSnapshot_CategorisesResolvedPlaceholder(t *testing.T) {
	store, dbPath := newTestStore(t)
	home := t.TempDir()

	placeholder, err := store.AddNode("Story needed: api/openapi/admin.yaml", "", "", "test-domain", nil, "", "goal")
	if err != nil {
		t.Fatalf("AddNode placeholder: %v", err)
	}
	done, err := store.AddNode("STORY-139 complete", "shipped 2026-06-28", "", "test-domain", nil, "", "")
	if err != nil {
		t.Fatalf("AddNode done: %v", err)
	}
	if _, err := store.AddEdge(placeholder.ID, done.ID, "connects_to", "closes this placeholder"); err != nil {
		t.Fatalf("AddEdge: %v", err)
	}

	var buf bytes.Buffer
	runDoctor(store, &buf, dbPath, home, false)
	out := buf.String()

	if !strings.Contains(out, "resolved placeholders") {
		t.Errorf("expected the resolved-placeholder drift candidate to be categorised as 'resolved placeholders', not folded into 'transient'; got:\n%s", out)
	}
}

func TestRunDoctor_AuditLog_ShowsLastActivity(t *testing.T) {
	store, dbPath := newTestStore(t)
	home := t.TempDir()

	n, err := store.AddNode("audit target", "d", "w", "proj", nil, "", "")
	if err != nil {
		t.Fatalf("AddNode: %v", err)
	}
	if err := store.ArchiveNode(n.ID, "test"); err != nil {
		t.Fatalf("ArchiveNode: %v", err)
	}

	var buf bytes.Buffer
	runDoctor(store, &buf, dbPath, home, false)
	out := buf.String()

	if strings.Contains(out, "(no activity recorded)") {
		t.Errorf("expected last activity to be populated; got:\n%s", out)
	}
	if !strings.Contains(out, "archive") {
		t.Errorf("expected 'archive' in last activity; got:\n%s", out)
	}
}

func TestRunDoctor_UpdateCheck_DevBuild(t *testing.T) {
	store, dbPath := newTestStore(t)
	home := t.TempDir()

	// Version is "dev" in tests (the zero value of the package variable),
	// so the update check should report the dev-build info message.
	var buf bytes.Buffer
	runDoctor(store, &buf, dbPath, home, false)
	out := buf.String()

	if !strings.Contains(out, "dev build") {
		t.Errorf("expected 'dev build' in update check line; got:\n%s", out)
	}
}

// TestRunDoctor_OllamaServerCheck_UsesOllamaHost verifies the doctor "Ollama
// server" check reports reachability against OLLAMA_HOST rather than only
// ever checking localhost:11434. Regression test for issue #39.
func TestRunDoctor_OllamaServerCheck_UsesOllamaHost(t *testing.T) {
	if _, err := exec.LookPath("ollama"); err != nil {
		t.Skip("ollama binary not on PATH; doctor skips the server check without it")
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			conn.Close()
		}
	}()

	t.Setenv("OLLAMA_HOST", ln.Addr().String())

	store, dbPath := newTestStore(t)
	home := t.TempDir()

	var buf bytes.Buffer
	runDoctor(store, &buf, dbPath, home, false)
	out := buf.String()

	if !strings.Contains(out, "[✓] Ollama server:") {
		t.Errorf("expected Ollama server check to pass via OLLAMA_HOST; got:\n%s", out)
	}
	if !strings.Contains(out, ln.Addr().String()) {
		t.Errorf("expected doctor output to mention the resolved OLLAMA_HOST address %q; got:\n%s", ln.Addr().String(), out)
	}
}

// ── setupUpsertCommand unit tests (setup-idempotency story) ──────────────────

func makeTestEntry(cmd string) map[string]interface{} {
	return map[string]interface{}{
		"hooks": []interface{}{
			map[string]interface{}{
				"type":    "command",
				"command": cmd,
			},
		},
	}
}

func TestSetupUpsertCommand_AppendsWhenEmpty(t *testing.T) {
	cmd := "/hooks/memoryweb_save_hook.sh"
	result := setupUpsertCommand(nil, cmd, makeTestEntry(cmd))
	if len(result) != 1 {
		t.Fatalf("want 1 entry, got %d", len(result))
	}
}

func TestSetupUpsertCommand_IdempotentSamePath(t *testing.T) {
	cmd := "/hooks/memoryweb_save_hook.sh"
	entry := makeTestEntry(cmd)
	first := setupUpsertCommand(nil, cmd, entry)
	second := setupUpsertCommand(first, cmd, makeTestEntry(cmd))
	if len(second) != 1 {
		t.Fatalf("want 1 entry after second call, got %d", len(second))
	}
}

func TestSetupUpsertCommand_ReplacesOnPathChange(t *testing.T) {
	oldCmd := "/old/path/memoryweb_save_hook.sh"
	newCmd := "/new/path/memoryweb_save_hook.sh"
	entries := setupUpsertCommand(nil, oldCmd, makeTestEntry(oldCmd))
	result := setupUpsertCommand(entries, newCmd, makeTestEntry(newCmd))
	if len(result) != 1 {
		t.Fatalf("want 1 entry after path change, got %d", len(result))
	}
	entry, _ := result[0].(map[string]interface{})
	hs, _ := entry["hooks"].([]interface{})
	h, _ := hs[0].(map[string]interface{})
	if h["command"] != newCmd {
		t.Errorf("want command %q, got %q", newCmd, h["command"])
	}
}

func TestSetupUpsertCommand_DoesNotTouchOtherEntries(t *testing.T) {
	cmd1 := "/hooks/memoryweb_save_hook.sh"
	cmd2 := "/hooks/memoryweb_precompact_hook.sh"
	entries := setupUpsertCommand(nil, cmd1, makeTestEntry(cmd1))
	entries = append(entries, makeTestEntry(cmd2))
	result := setupUpsertCommand(entries, cmd1, makeTestEntry(cmd1))
	if len(result) != 2 {
		t.Fatalf("want 2 entries, got %d", len(result))
	}
}

// makeTestEntryWithEnv returns a hook entry carrying the given MEMORYWEB_DB env.
func makeTestEntryWithEnv(cmd, db string) map[string]interface{} {
	return map[string]interface{}{
		"hooks": []interface{}{
			map[string]interface{}{
				"type":    "command",
				"command": cmd,
				"env":     map[string]interface{}{"MEMORYWEB_DB": db},
			},
		},
	}
}

// testEntryEnv extracts the MEMORYWEB_DB env value from a hook entry.
func testEntryEnv(t *testing.T, e interface{}) string {
	t.Helper()
	entry, ok := e.(map[string]interface{})
	if !ok {
		t.Fatalf("entry is %T, want map", e)
	}
	hs, ok := entry["hooks"].([]interface{})
	if !ok || len(hs) == 0 {
		t.Fatalf("hooks array missing: %v", entry)
	}
	h, ok := hs[0].(map[string]interface{})
	if !ok {
		t.Fatalf("hook is %T, want map", hs[0])
	}
	env, _ := h["env"].(map[string]interface{})
	db, _ := env["MEMORYWEB_DB"].(string)
	return db
}

// TestSetupUpsertCommand_RefreshesEnvOnSamePath: re-running setup with the same
// hook command path but a new DB path must update the existing entry's env —
// otherwise a stale relative --db survives forever in settings.json.
func TestSetupUpsertCommand_RefreshesEnvOnSamePath(t *testing.T) {
	cmd := "/hooks/memoryweb_save_hook.sh"
	staleDB := "./.memoryweb.db"
	absDB := "/Users/x/.memoryweb/.memoryweb.db"

	first := setupUpsertCommand(nil, cmd, makeTestEntryWithEnv(cmd, staleDB))
	result := setupUpsertCommand(first, cmd, makeTestEntryWithEnv(cmd, absDB))
	if len(result) != 1 {
		t.Fatalf("want 1 entry, got %d", len(result))
	}
	if got := testEntryEnv(t, result[0]); got != absDB {
		t.Errorf("env MEMORYWEB_DB = %q, want refreshed %q", got, absDB)
	}
}

// TestSetupUpsertCommand_PreservesExtraFieldsOnRefresh: refreshing the env on
// a same-path entry must not strip user-added keys (e.g. timeout, matcher).
func TestSetupUpsertCommand_PreservesExtraFieldsOnRefresh(t *testing.T) {
	cmd := "/hooks/memoryweb_save_hook.sh"
	customized := makeTestEntryWithEnv(cmd, "./.memoryweb.db")
	customized["timeout"] = float64(40)
	customized["stops"] = []interface{}{"idle"}

	first := setupUpsertCommand(nil, cmd, customized)
	result := setupUpsertCommand(first, cmd, makeTestEntryWithEnv(cmd, "/abs/x.db"))
	if len(result) != 1 {
		t.Fatalf("want 1 entry, got %d", len(result))
	}
	entry := result[0].(map[string]interface{})
	if _, ok := entry["timeout"]; !ok {
		t.Errorf("user-added timeout key was stripped: %v", entry)
	}
	if _, ok := entry["stops"]; !ok {
		t.Errorf("user-added stops key was stripped: %v", entry)
	}
	if got := testEntryEnv(t, result[0]); got != "/abs/x.db" {
		t.Errorf("env MEMORYWEB_DB = %q, want refreshed %q", got, "/abs/x.db")
	}
}

// TestSetupUpsertCommand_DedupesOldSameNameEntries: entries from previous
// installs at different paths but the same hook basename must be replaced, not
// left alongside the new entry — otherwise old Stop/PreCompact hooks keep firing.
func TestSetupUpsertCommand_DedupesOldSameNameEntries(t *testing.T) {
	oldA := "/old/install/hooks/memoryweb_save_hook.sh"
	oldB := "/older/install/hooks/memoryweb_save_hook.sh"
	newCmd := "/hooks/memoryweb_save_hook.sh"
	precompact := "/hooks/memoryweb_precompact_hook.sh"

	entries := []interface{}{
		makeTestEntry(oldA),
		makeTestEntry(oldB),
		makeTestEntry(precompact),
	}
	result := setupUpsertCommand(entries, newCmd, makeTestEntry(newCmd))
	if len(result) != 2 {
		t.Fatalf("want 2 entries (fresh save + untouched precompact), got %d", len(result))
	}
	count := 0
	var got string
	for _, e := range result {
		if _, ok := e.(map[string]interface{}); !ok {
			continue
		}
		hs := e.(map[string]interface{})["hooks"].([]interface{})
		if len(hs) == 0 {
			continue
		}
		h := hs[0].(map[string]interface{})
		existing, _ := h["command"].(string)
		if filepath.Base(existing) == "memoryweb_save_hook.sh" {
			count++
			got = existing
		}
	}
	if count != 1 || got != newCmd {
		t.Errorf("want exactly one new save entry %q, got count=%d command=%q", newCmd, count, got)
	}
}

func TestRunSetup_IdempotentHookEntries(t *testing.T) {
	home := t.TempDir()
	hooksDir := t.TempDir()
	// On Windows the executable-bit check is skipped, so empty files are fine.
	for _, name := range []string{
		"memoryweb_save_hook.sh",
		"memoryweb_precompact_hook.sh",
		"memoryweb_userpromptsubmit_hook.sh",
		"memoryweb_subagent_start_hook.sh",
		"memoryweb_subagent_stop_hook.sh",
		"memoryweb_postcompact_hook.sh",
	} {
		p := filepath.Join(hooksDir, name)
		if err := os.WriteFile(p, []byte("#!/usr/bin/env bash\n"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	// Redirect APPDATA so detectDesktopAgents finds nothing on Windows.
	t.Setenv("APPDATA", home)

	// Run setup twice; answer every interactive prompt with "n".
	for i := 0; i < 2; i++ {
		var buf bytes.Buffer
		if err := runSetup(&buf, strings.NewReader("n\nn\nn\nn\n"), false, "", hooksDir, home); err != nil {
			t.Fatalf("runSetup run %d: %v", i+1, err)
		}
	}

	settingsPath := filepath.Join(home, ".claude", "settings.json")
	data, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatalf("read settings: %v", err)
	}
	var settings map[string]interface{}
	if err := json.Unmarshal(data, &settings); err != nil {
		t.Fatalf("parse settings: %v", err)
	}
	hooks, _ := settings["hooks"].(map[string]interface{})
	for _, hookName := range []string{"Stop", "PreCompact", "UserPromptSubmit", "SubagentStart", "SubagentStop", "PostCompact"} {
		entries := setupToSlice(hooks[hookName])
		if len(entries) != 1 {
			t.Errorf("%s: want 1 entry after two setup runs, got %d", hookName, len(entries))
		}
	}
}

// ── search subcommand tests (hooks-userpromptsubmit story) ───────────────────

func TestSearchCmd_LeanOutput(t *testing.T) {
	store, dbPath := newTestStore(t)
	if _, err := store.AddNode("WebGL Renderer Architecture", "desc", "Sets the rendering budget and browser support matrix.", "deep-game", nil, "", "decision"); err != nil {
		t.Fatalf("AddNode: %v", err)
	}
	if _, err := store.AddNode("CSS Animation Approach", "desc2", "Alternative CSS-based card flip; rejected due to performance on low-end Android.", "deep-game", nil, "", "decision"); err != nil {
		t.Fatalf("AddNode: %v", err)
	}
	store.Close()

	var buf bytes.Buffer
	if err := runSearchCmd(&buf, dbPath, "WebGL Renderer", "", 10, true, false); err != nil {
		t.Fatalf("runSearchCmd: %v", err)
	}
	out := buf.String()
	if out == "" {
		t.Fatal("expected non-empty output")
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) < 1 {
		t.Fatalf("expected at least 1 line; got %d", len(lines))
	}
	if !strings.HasPrefix(lines[0], "[") {
		t.Errorf("lean line should start with '['; got: %q", lines[0])
	}
	if !strings.Contains(out, "WebGL Renderer Architecture") {
		t.Errorf("expected node label in output; got: %q", out)
	}
	if !strings.Contains(out, "deep-game") {
		t.Errorf("expected domain in output; got: %q", out)
	}
}

func TestSearchCmd_ExactMode(t *testing.T) {
	store, dbPath := newTestStore(t)
	if _, err := store.AddNode("STORY-123 done: exact label match", "desc", "An exact identifier lookup.", "deep-game", nil, "", "decision"); err != nil {
		t.Fatalf("AddNode: %v", err)
	}
	if _, err := store.AddNode("CSS Animation Approach", "desc2", "Unrelated node that should not match.", "deep-game", nil, "", "decision"); err != nil {
		t.Fatalf("AddNode: %v", err)
	}
	store.Close()

	var buf bytes.Buffer
	if err := runSearchCmd(&buf, dbPath, "STORY-123", "", 10, true, true); err != nil {
		t.Fatalf("runSearchCmd exact: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "STORY-123 done") {
		t.Errorf("exact mode should substring-match the query; got: %q", out)
	}
	if strings.Contains(out, "CSS Animation") {
		t.Errorf("exact mode must not return unrelated nodes; got: %q", out)
	}
}

func TestSearchCmd_NoResults(t *testing.T) {
	_, dbPath := newTestStore(t)
	var buf bytes.Buffer
	if err := runSearchCmd(&buf, dbPath, "nonexistent query xyz123", "", 10, true, false); err != nil {
		t.Fatalf("runSearchCmd should not error on empty results: %v", err)
	}
	if buf.String() != "" {
		t.Errorf("expected empty output for no results; got: %q", buf.String())
	}
}

func TestSearchCmd_MissingQuery(t *testing.T) {
	_, dbPath := newTestStore(t)
	err := runSearchCmd(io.Discard, dbPath, "", "", 10, false, false)
	if err == nil {
		t.Fatal("expected error for empty query")
	}
	if !strings.Contains(err.Error(), "--query") {
		t.Errorf("expected '--query' in error message; got: %v", err)
	}
}

// ── options subcommand tests (hooks-options-cli story) ────────────────────────

func TestOptionsCmd_PrintDefaults(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "config.json")
	var buf bytes.Buffer
	if err := runOptionsCmd(&buf, cfg, nil); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	out := buf.String()
	for _, key := range []string{
		"session_orient_enabled", "auto_recall", "pre_compact_enabled",
		"reinject_on_compact", "sweep_interval_turns", "dream_injection",
		"subagent_orient_enabled", "subagent_audit_enabled",
	} {
		if !strings.Contains(out, key) {
			t.Errorf("expected key %q in output; got:\n%s", key, out)
		}
	}
	if !strings.Contains(out, "false") {
		t.Errorf("expected 'false' for bool defaults in output; got:\n%s", out)
	}
	if !strings.Contains(out, "15") {
		t.Errorf("expected '15' for sweep_interval_turns default; got:\n%s", out)
	}
	if !strings.Contains(out, "true") {
		t.Errorf("expected 'true' for dream_injection default; got:\n%s", out)
	}
}

func TestOptionsCmd_DBFlagAccepted(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "config.json")
	if err := runOptionsCmd(io.Discard, cfg, []string{"set", "auto_recall", "true"}); err != nil {
		t.Fatalf("set: %v", err)
	}
	var buf bytes.Buffer
	if err := runOptionsCmd(&buf, cfg, []string{"--db", filepath.Join(t.TempDir(), "custom.db")}); err != nil {
		t.Fatalf("print with --db: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "auto_recall") || !strings.Contains(out, "true") {
		t.Errorf("expected auto_recall=true in output; got:\n%s", out)
	}
}

func TestOptionsCmd_DBFlagBeforeSet(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "config.json")
	var buf bytes.Buffer
	if err := runOptionsCmd(&buf, cfg, []string{"--db", filepath.Join(t.TempDir(), "custom.db"), "set", "sweep_interval_turns", "20"}); err != nil {
		t.Fatalf("set after --db: %v", err)
	}
	data, _ := os.ReadFile(cfg)
	if !strings.Contains(string(data), `"sweep_interval_turns": 20`) {
		t.Errorf("expected sweep_interval_turns 20 in file; got: %s", data)
	}
}

func TestOptionsCmd_SetBool(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.json")
	var buf bytes.Buffer
	if err := runOptionsCmd(&buf, cfg, []string{"set", "session_orient_enabled", "true"}); err != nil {
		t.Fatalf("set: %v", err)
	}
	// Print and verify
	buf.Reset()
	if err := runOptionsCmd(&buf, cfg, nil); err != nil {
		t.Fatalf("print: %v", err)
	}
	if !strings.Contains(buf.String(), "session_orient_enabled") {
		t.Error("key missing from output after set")
	}
	// Read the file directly to confirm the stored value
	data, _ := os.ReadFile(cfg)
	if !strings.Contains(string(data), `"session_orient_enabled": true`) {
		t.Errorf("config file should contain true; got: %s", data)
	}
}

func TestOptionsCmd_SetDreamInjectionFalse(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "config.json")
	var buf bytes.Buffer
	if err := runOptionsCmd(&buf, cfg, []string{"set", "dream_injection", "false"}); err != nil {
		t.Fatalf("set dream_injection false: %v", err)
	}
	data, _ := os.ReadFile(cfg)
	if !strings.Contains(string(data), `"dream_injection": false`) {
		t.Errorf("expected dream_injection false in config; got: %s", data)
	}
}

func TestOptionsCmd_SetInt(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "config.json")
	var buf bytes.Buffer
	if err := runOptionsCmd(&buf, cfg, []string{"set", "sweep_interval_turns", "30"}); err != nil {
		t.Fatalf("set: %v", err)
	}
	data, _ := os.ReadFile(cfg)
	if !strings.Contains(string(data), `"sweep_interval_turns": 30`) {
		t.Errorf("expected sweep_interval_turns 30 in file; got: %s", data)
	}
}

func TestOptionsCmd_SetInt_Zero(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "config.json")
	var buf bytes.Buffer
	if err := runOptionsCmd(&buf, cfg, []string{"set", "sweep_interval_turns", "0"}); err != nil {
		t.Fatalf("set zero: %v", err)
	}
	data, _ := os.ReadFile(cfg)
	if !strings.Contains(string(data), `"sweep_interval_turns": 0`) {
		t.Errorf("expected sweep_interval_turns 0 in file; got: %s", data)
	}
}

func TestOptionsCmd_UnknownKey(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "config.json")
	err := runOptionsCmd(io.Discard, cfg, []string{"set", "no_such_option", "true"})
	if err == nil {
		t.Fatal("expected error for unknown key")
	}
	if !strings.Contains(err.Error(), "unknown option") {
		t.Errorf("expected 'unknown option' in error; got: %v", err)
	}
}

func TestOptionsCmd_BadBool(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "config.json")
	err := runOptionsCmd(io.Discard, cfg, []string{"set", "auto_recall", "maybe"})
	if err == nil {
		t.Fatal("expected error for bad bool value")
	}
}

func TestOptionsCmd_BadInt(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "config.json")
	err := runOptionsCmd(io.Discard, cfg, []string{"set", "sweep_interval_turns", "-5"})
	if err == nil {
		t.Fatal("expected error for negative integer")
	}
}

func TestOptionsCmd_Idempotent(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "config.json")
	// Set one key.
	if err := runOptionsCmd(io.Discard, cfg, []string{"set", "auto_recall", "true"}); err != nil {
		t.Fatalf("first set: %v", err)
	}
	// Set a different key; auto_recall should be unchanged.
	if err := runOptionsCmd(io.Discard, cfg, []string{"set", "sweep_interval_turns", "20"}); err != nil {
		t.Fatalf("second set: %v", err)
	}
	data, _ := os.ReadFile(cfg)
	s := string(data)
	if !strings.Contains(s, `"auto_recall": true`) {
		t.Errorf("auto_recall should still be true; got: %s", s)
	}
	if !strings.Contains(s, `"sweep_interval_turns": 20`) {
		t.Errorf("sweep_interval_turns should be 20; got: %s", s)
	}
}

// ── doctorCheckHooks tests ────────────────────────────────────────────────────

// writeHookSettings writes ~/.claude/settings.json containing the given
// event→script mapping, mirroring the shape `memoryweb setup` produces.
func writeHookSettings(t *testing.T, home string, hookScripts map[string]string) {
	t.Helper()
	hooks := make(map[string]interface{})
	for event, script := range hookScripts {
		hooks[event] = []interface{}{
			map[string]interface{}{
				"hooks": []interface{}{
					map[string]interface{}{
						"type":    "command",
						"command": script,
					},
				},
			},
		}
	}
	settings := map[string]interface{}{"hooks": hooks}
	data, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		t.Fatalf("marshal settings: %v", err)
	}
	dir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatalf("mkdir .claude: %v", err)
	}
	settingsPath := filepath.Join(dir, "settings.json")
	if err := os.WriteFile(settingsPath, data, 0600); err != nil {
		t.Fatalf("write settings: %v", err)
	}
}

// writeHookSettingsWith writes a settings.json given a raw event→entries
// map, mirroring whatever polluted state an install may have left behind.
func writeHookSettingsWith(t *testing.T, home string, eventEntries map[string]interface{}) {
	t.Helper()
	settings := map[string]interface{}{"hooks": eventEntries}
	data, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		t.Fatalf("marshal settings: %v", err)
	}
	dir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatalf("mkdir .claude: %v", err)
	}
	settingsPath := filepath.Join(dir, "settings.json")
	if err := os.WriteFile(settingsPath, data, 0600); err != nil {
		t.Fatalf("write settings: %v", err)
	}
}

// writeHookScript creates the named hook script in dir with the given mode.
func writeHookScript(t *testing.T, dir, name string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/usr/bin/env bash\n"), mode); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
	return p
}

// allHookScripts returns the six hook event→script names supported by setup.
var allHookScripts = []struct {
	event  string
	name   string
	script string
}{
	{"Stop", "Stop", "memoryweb_save_hook.sh"},
	{"PreCompact", "PreCompact", "memoryweb_precompact_hook.sh"},
	{"UserPromptSubmit", "UserPromptSubmit", "memoryweb_userpromptsubmit_hook.sh"},
	{"SubagentStart", "SubagentStart", "memoryweb_subagent_start_hook.sh"},
	{"SubagentStop", "SubagentStop", "memoryweb_subagent_stop_hook.sh"},
	{"PostCompact", "PostCompact", "memoryweb_postcompact_hook.sh"},
}

func TestDoctorCheckHooks_AllInstalled(t *testing.T) {
	home := t.TempDir()
	scriptsDir := t.TempDir()
	hookScripts := make(map[string]string)
	for _, h := range allHookScripts {
		hookScripts[h.event] = writeHookScript(t, scriptsDir, h.script, 0755)
	}
	writeHookSettings(t, home, hookScripts)

	message, status := doctorCheckHooks(home)
	if status != "ok" {
		t.Fatalf("expected status ok, got %q (message: %s)", status, message)
	}
	if message != "All hooks installed" {
		t.Errorf("expected 'All hooks installed', got %q", message)
	}
}

func TestDoctorCheckHooks_ReportsEachMissingHook(t *testing.T) {
	home := t.TempDir()
	scriptsDir := t.TempDir()
	// Only Stop + PreCompact installed — the pre-v1.54.0 surface.
	writeHookSettings(t, home, map[string]string{
		"Stop":       writeHookScript(t, scriptsDir, "memoryweb_save_hook.sh", 0755),
		"PreCompact": writeHookScript(t, scriptsDir, "memoryweb_precompact_hook.sh", 0755),
	})

	message, status := doctorCheckHooks(home)
	if status != "warn" {
		t.Fatalf("expected status warn for partial install, got %q (message: %s)", status, message)
	}
	for _, h := range allHookScripts {
		switch h.event {
		case "Stop", "PreCompact":
			continue
		default:
			if !strings.Contains(message, h.name+" hook missing") {
				t.Errorf("expected message to report missing %q hook; got: %s", h.name, message)
			}
		}
	}
}

func TestDoctorCheckHooks_NoHooksConfigured(t *testing.T) {
	home := t.TempDir()
	// settings.json exists but has no memoryweb hooks.
	writeHookSettings(t, home, map[string]string{})

	message, status := doctorCheckHooks(home)
	if status != "fail" {
		t.Fatalf("expected status fail for no hooks, got %q (message: %s)", status, message)
	}
	if !strings.Contains(message, "run: memoryweb setup") {
		t.Errorf("expected setup hint in message; got: %s", message)
	}
	if !strings.Contains(message, "Stop hook missing") {
		t.Errorf("expected Stop hook to be reported missing; got: %s", message)
	}
}

func TestDoctorCheckHooks_NoSettingsFile(t *testing.T) {
	home := t.TempDir()
	message, status := doctorCheckHooks(home)
	if status != "fail" {
		t.Fatalf("expected status fail when settings file missing, got %q", status)
	}
	if !strings.Contains(message, "run: memoryweb setup") {
		t.Errorf("expected setup hint when settings file missing; got: %s", message)
	}
}

func TestDoctorCheckHooks_ScriptMissing(t *testing.T) {
	home := t.TempDir()
	// Config points at a script that does not exist.
	phantomDir := t.TempDir()
	writeHookSettings(t, home, map[string]string{
		"Stop": filepath.Join(phantomDir, "memoryweb_save_hook.sh"),
	})
	message, status := doctorCheckHooks(home)
	if status != "warn" {
		t.Fatalf("expected status warn for missing script file, got %q (message: %s)", status, message)
	}
	if !strings.Contains(message, "Stop hook script missing") {
		t.Errorf("expected script-missing report for Stop; got: %s", message)
	}
}

func TestDoctorCheckHooks_NotExecutable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("executable bit is not tracked on Windows")
	}
	home := t.TempDir()
	scriptsDir := t.TempDir()
	writeHookSettings(t, home, map[string]string{
		"Stop": writeHookScript(t, scriptsDir, "memoryweb_save_hook.sh", 0644),
	})
	message, status := doctorCheckHooks(home)
	if status != "warn" {
		t.Fatalf("expected status warn for non-executable script, got %q (message: %s)", status, message)
	}
	if !strings.Contains(message, "Stop hook not executable") {
		t.Errorf("expected not-executable report for Stop; got: %s", message)
	}
}

// TestSetupResolvesRelativeDBPath: `memoryweb setup --db ./x.db` must store the
// resolved absolute path in the hook env (and desktop MCP configs), not the
// raw relative string — otherwise the DB resolves against the client's CWD.
func TestSetupResolvesRelativeDBPath(t *testing.T) {
	home := t.TempDir()
	hooks := t.TempDir()
	dbPath := filepath.Join("..", "relative", "x.db")
	want, err := filepath.Abs(dbPath)
	if err != nil {
		t.Fatalf("filepath.Abs: %v", err)
	}

	for _, script := range [6]string{
		"memoryweb_save_hook.sh",
		"memoryweb_precompact_hook.sh",
		"memoryweb_userpromptsubmit_hook.sh",
		"memoryweb_subagent_start_hook.sh",
		"memoryweb_subagent_stop_hook.sh",
		"memoryweb_postcompact_hook.sh",
	} {
		writeHookScript(t, hooks, script, 0755)
	}

	var out bytes.Buffer
	if err := runSetup(&out, strings.NewReader("n\n"), false, dbPath, hooks, home); err != nil {
		t.Fatalf("runSetup: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
	if err != nil {
		t.Fatalf("settings.json not written: %v", err)
	}
	var settings struct {
		Hooks map[string]interface{} `json:"hooks"`
	}
	if err := json.Unmarshal(data, &settings); err != nil {
		t.Fatalf("settings.json invalid JSON: %v\n%s", err, data)
	}
	stopEntry, ok := settings.Hooks["Stop"].([]interface{})
	if !ok || len(stopEntry) == 0 {
		t.Fatalf("Stop hook entry missing: %s", data)
	}
	env, ok := stopEntry[0].(map[string]interface{})["hooks"].([]interface{})[0].(map[string]interface{})["env"].(map[string]interface{})
	if !ok {
		t.Fatalf("Stop hook env missing: %s", data)
	}
	got := env["MEMORYWEB_DB"]
	if got != want {
		t.Errorf("MEMORYWEB_DB = %v, want resolved absolute path %v", got, want)
	}
}

// TestSetupRunRemovesStaleHookEntries: re-running setup over a settings file
// polluted by earlier installs (stale hook paths + stale relative env) must
// yield exactly one fresh entry per hook — old Stop/PreCompact entries are
// removed and the env carries the resolved absolute DB path.
func TestSetupRunRemovesStaleHookEntries(t *testing.T) {
	home := t.TempDir()
	hooks := t.TempDir()
	for _, script := range [6]string{
		"memoryweb_save_hook.sh",
		"memoryweb_precompact_hook.sh",
		"memoryweb_userpromptsubmit_hook.sh",
		"memoryweb_subagent_start_hook.sh",
		"memoryweb_subagent_stop_hook.sh",
		"memoryweb_postcompact_hook.sh",
	} {
		writeHookScript(t, hooks, script, 0755)
	}

	// Simulate the pre-fix state: two old Stop installs at different paths each
	// carrying a stale relative --db, plus an old PreCompact entry.
	stale := []interface{}{
		makeTestEntryWithEnv("/oldA/hooks/memoryweb_save_hook.sh", "./.memoryweb.db"),
		makeTestEntryWithEnv("/oldB/hooks/memoryweb_save_hook.sh", "~/stale/other.db"),
		makeTestEntryWithEnv("/oldA/hooks/memoryweb_precompact_hook.sh", "./.memoryweb.db"),
	}
	writeHookSettingsWith(t, home, map[string]interface{}{
		"Stop":       stale[:2],
		"PreCompact": stale[2:],
	})

	dbPath := "nested/custom.db"
	want, err := filepath.Abs(dbPath)
	if err != nil {
		t.Fatalf("filepath.Abs: %v", err)
	}

	var out bytes.Buffer
	if err := runSetup(&out, strings.NewReader("n\n"), false, dbPath, hooks, home); err != nil {
		t.Fatalf("runSetup: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
	if err != nil {
		t.Fatalf("settings.json not written: %v", err)
	}
	var settings struct {
		Hooks map[string]interface{} `json:"hooks"`
	}
	if err := json.Unmarshal(data, &settings); err != nil {
		t.Fatalf("settings.json invalid JSON: %v\n%s", err, data)
	}

	assertHookEntries := func(event, scriptName string) {
		t.Helper()
		entries, _ := settings.Hooks[event].([]interface{})
		if len(entries) != 1 {
			t.Fatalf("%s: want 1 entry, got %d; settings:\n%s", event, len(entries), data)
		}
		h := entries[0].(map[string]interface{})["hooks"].([]interface{})[0].(map[string]interface{})
		cmd, _ := h["command"].(string)
		if wantCmd := filepath.Join(hooks, scriptName); cmd != wantCmd {
			t.Errorf("%s: command = %q, want %q", event, cmd, wantCmd)
		}
		envEnv, _ := h["env"].(map[string]interface{})
		if db, _ := envEnv["MEMORYWEB_DB"].(string); db != want {
			t.Errorf("%s: MEMORYWEB_DB = %q, want resolved %q", event, db, want)
		}
	}
	assertHookEntries("Stop", "memoryweb_save_hook.sh")
	assertHookEntries("PreCompact", "memoryweb_precompact_hook.sh")
}

func TestCIWorkflowTestCommand_HasRaceTimeoutAndCountOne(t *testing.T) {
	path := filepath.Join(".github", "workflows", "ci.yml")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	yml := string(raw)
	step := "      - name: Test"
	idx := strings.Index(yml, step)
	if idx < 0 {
		t.Fatalf("%s has no Test step", path)
	}
	cmd := yml[idx:]
	for _, flag := range []string{"-race", "-timeout 120s", "-count=1"} {
		if !strings.Contains(cmd, flag) {
			t.Errorf("Test step in %s must contain %q", path, flag)
		}
	}
}

// ── install-skill tests ──────────────────────────────────────────────────────

// TestInstallSkill_EmbedMatchesFile verifies skillContent matches the source file at test time.
func TestInstallSkill_EmbedMatchesFile(t *testing.T) {
	data, err := os.ReadFile("docs/memoryweb-skill.md")
	if err != nil {
		t.Fatalf("read docs/memoryweb-skill.md: %v", err)
	}
	if string(data) != skillContent {
		t.Error("embedded skillContent does not match docs/memoryweb-skill.md")
	}
}

func TestInstallSkill_Write(t *testing.T) {
	home := t.TempDir()
	var buf bytes.Buffer
	if err := runInstallSkill(&buf, home, false); err != nil {
		t.Fatalf("runInstallSkill: %v", err)
	}
	skillPath := filepath.Join(home, ".claude", "skills", "memoryweb", "SKILL.md")
	data, err := os.ReadFile(skillPath)
	if err != nil {
		t.Fatalf("skill file not written: %v", err)
	}
	if string(data) != skillContent {
		t.Error("written content does not match embedded skill")
	}
	if !strings.Contains(buf.String(), "installed") {
		t.Errorf("expected 'installed' in output; got %q", buf.String())
	}
}

func TestInstallSkill_Idempotent(t *testing.T) {
	home := t.TempDir()
	var buf bytes.Buffer
	if err := runInstallSkill(&buf, home, false); err != nil {
		t.Fatalf("first run: %v", err)
	}
	buf.Reset()
	if err := runInstallSkill(&buf, home, false); err != nil {
		t.Fatalf("second run: %v", err)
	}
	if !strings.Contains(buf.String(), "up to date") {
		t.Errorf("expected 'up to date' on second run; got %q", buf.String())
	}
}

func TestInstallSkill_Stale(t *testing.T) {
	home := t.TempDir()
	skillDir := filepath.Join(home, ".claude", "skills", "memoryweb")
	if err := os.MkdirAll(skillDir, 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("old content"), 0644); err != nil {
		t.Fatalf("write stale file: %v", err)
	}
	var buf bytes.Buffer
	if err := runInstallSkill(&buf, home, false); err != nil {
		t.Fatalf("runInstallSkill: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(skillDir, "SKILL.md"))
	if err != nil {
		t.Fatalf("read skill file: %v", err)
	}
	if string(data) != skillContent {
		t.Error("stale skill not overwritten with embedded content")
	}
	if !strings.Contains(buf.String(), "updated") {
		t.Errorf("expected 'updated' in output; got %q", buf.String())
	}
}

func TestInstallSkill_DryRun(t *testing.T) {
	home := t.TempDir()
	var buf bytes.Buffer
	if err := runInstallSkill(&buf, home, true); err != nil {
		t.Fatalf("runInstallSkill dry-run: %v", err)
	}
	skillPath := filepath.Join(home, ".claude", "skills", "memoryweb", "SKILL.md")
	if _, err := os.Stat(skillPath); err == nil {
		t.Error("dry-run must not write the skill file")
	}
	if !strings.Contains(buf.String(), "dry-run") {
		t.Errorf("expected 'dry-run' in output; got %q", buf.String())
	}
}

func TestDoctorCheckSkill_Missing(t *testing.T) {
	home := t.TempDir()
	msg, status := doctorCheckSkill(home)
	if status != "fail" {
		t.Errorf("expected fail for missing skill; got status=%q msg=%q", status, msg)
	}
	if !strings.Contains(msg, "install-skill") {
		t.Errorf("expected 'install-skill' in message; got %q", msg)
	}
}

func TestDoctorCheckSkill_Present(t *testing.T) {
	home := t.TempDir()
	var buf bytes.Buffer
	if err := runInstallSkill(&buf, home, false); err != nil {
		t.Fatalf("install skill: %v", err)
	}
	_, status := doctorCheckSkill(home)
	if status != "ok" {
		t.Errorf("expected ok for installed skill; got %q", status)
	}
}

func TestDoctorCheckSkill_Stale(t *testing.T) {
	home := t.TempDir()
	skillDir := filepath.Join(home, ".claude", "skills", "memoryweb")
	if err := os.MkdirAll(skillDir, 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("old content"), 0644); err != nil {
		t.Fatalf("write stale file: %v", err)
	}
	msg, status := doctorCheckSkill(home)
	if status != "warn" {
		t.Errorf("expected warn for stale skill; got status=%q msg=%q", status, msg)
	}
	if !strings.Contains(msg, "stale") {
		t.Errorf("expected 'stale' in message; got %q", msg)
	}
}

func TestRunDoctor_SkillCheck_FailsWhenMissing(t *testing.T) {
	store, dbPath := newTestStore(t)
	home := t.TempDir() // no skill installed

	var buf bytes.Buffer
	passed := runDoctor(store, &buf, dbPath, home, false)
	out := buf.String()

	if !strings.Contains(out, "[✗] Agent skill:") {
		t.Errorf("missing skill should produce [✗] Agent skill; got:\n%s", out)
	}
	if passed {
		t.Errorf("runDoctor should return false when skill is missing; output:\n%s", out)
	}
}

func TestGomodGoDirectiveMatchesToolchain(t *testing.T) {
	raw, err := os.ReadFile("go.mod")
	if err != nil {
		t.Fatalf("read go.mod: %v", err)
	}
	mod := string(raw)
	goLine := regexp.MustCompile(`(?m)^go (\d+)\.(\d+)(?:\.\d+)?$`).FindStringSubmatch(mod)
	if goLine == nil {
		t.Fatal("go.mod has no 'go' directive")
	}
	toolLine := regexp.MustCompile(`(?m)^toolchain go(\d+)\.(\d+)(?:\.\d+)?$`).FindStringSubmatch(mod)
	if toolLine != nil && (toolLine[1] > goLine[1] || (toolLine[1] == goLine[1] && toolLine[2] > goLine[2])) {
		t.Errorf("go directive (%s.%s) must not lag the toolchain major.minor (%s.%s)",
			goLine[1], goLine[2], toolLine[1], toolLine[2])
	}
}

func TestRunDoctor_RemoteOllamaHost(t *testing.T) {
	store, dbPath := newTestStore(t)
	home := t.TempDir()

	model := db.EmbeddingModel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/tags" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"models": []map[string]string{{"name": model}},
		})
	}))
	defer srv.Close()
	t.Setenv("OLLAMA_HOST", srv.URL)

	var buf bytes.Buffer
	runDoctor(store, &buf, dbPath, home, false)
	out := buf.String()

	for _, want := range []string{
		"[✓] Ollama server:", "reachable on " + srv.URL,
		model + " ready",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q in doctor output; got:\n%s", want, out)
		}
	}
	if strings.Contains(out, "[✗] Ollama binary:") {
		t.Errorf("a reachable remote OLLAMA_HOST must not hard-fail on a missing local binary; got:\n%s", out)
	}
}

// TestRunDoctor_OnlyLongerNamedModelInstalled_FailsModelCheck verifies that
// doctor does not report the configured embedding model as ready when Ollama
// only has a different model whose name starts with the configured name
// (snowflake-arctic-embed-large for snowflake-arctic-embed). Embedding calls
// fail in that state, so doctor must say so.
func TestRunDoctor_OnlyLongerNamedModelInstalled_FailsModelCheck(t *testing.T) {
	store, dbPath := newTestStore(t)
	home := t.TempDir()

	t.Setenv("MEMORYWEB_EMBED_MODEL", "snowflake-arctic-embed")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/tags" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"models": []map[string]string{{"name": "snowflake-arctic-embed-large:latest"}},
		})
	}))
	defer srv.Close()
	t.Setenv("OLLAMA_HOST", srv.URL)

	var buf bytes.Buffer
	runDoctor(store, &buf, dbPath, home, false)
	out := buf.String()

	if !regexp.MustCompile(`\[✗\] Ollama model:\s+snowflake-arctic-embed not found — run: ollama pull snowflake-arctic-embed`).MatchString(out) {
		t.Errorf("expected the model check to fail with pull guidance; got:\n%s", out)
	}
	if strings.Contains(out, "snowflake-arctic-embed ready") {
		t.Errorf("a longer-named model must not satisfy the check; got:\n%s", out)
	}
}

// TestRunDoctor_LatestTagInstalled_PassesModelCheck verifies the bare
// configured name is satisfied by the name:latest entry Ollama reports.
func TestRunDoctor_LatestTagInstalled_PassesModelCheck(t *testing.T) {
	store, dbPath := newTestStore(t)
	home := t.TempDir()

	t.Setenv("MEMORYWEB_EMBED_MODEL", "snowflake-arctic-embed")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"models": []map[string]string{{"name": "snowflake-arctic-embed:latest"}},
		})
	}))
	defer srv.Close()
	t.Setenv("OLLAMA_HOST", srv.URL)

	var buf bytes.Buffer
	runDoctor(store, &buf, dbPath, home, false)
	if out := buf.String(); !regexp.MustCompile(`\[✓\] Ollama model:\s+snowflake-arctic-embed ready`).MatchString(out) {
		t.Errorf("expected the model check to pass for name:latest; got:\n%s", out)
	}
}

// TestSetupOllama_OnlyLongerNamedModelInstalled_PullsModel verifies setup
// pulls the configured model when Ollama only has a longer-named model that
// shares its prefix. A fake ollama binary on PATH records the pull.
func TestSetupOllama_OnlyLongerNamedModelInstalled_PullsModel(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a #!/bin/sh fake ollama binary, which exec.LookPath cannot find on Windows")
	}
	binDir := t.TempDir()
	pullLog := filepath.Join(binDir, "pull.log")
	script := "#!/bin/sh\nif [ \"$1\" = pull ]; then echo \"$2\" >> " + pullLog + "; fi\n"
	if err := os.WriteFile(filepath.Join(binDir, "ollama"), []byte(script), 0o755); err != nil {
		t.Fatalf("write fake ollama: %v", err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	t.Setenv("MEMORYWEB_EMBED_MODEL", "snowflake-arctic-embed")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"models": []map[string]string{{"name": "snowflake-arctic-embed-large:latest"}},
		})
	}))
	defer srv.Close()
	t.Setenv("OLLAMA_HOST", srv.URL)

	var buf bytes.Buffer
	if err := setupOllama(&buf, bufio.NewReader(strings.NewReader("")), false); err != nil {
		t.Fatalf("setupOllama: %v", err)
	}
	pulled, _ := os.ReadFile(pullLog)
	if strings.TrimSpace(string(pulled)) != "snowflake-arctic-embed" {
		t.Errorf("expected setup to pull snowflake-arctic-embed; pull log %q; output:\n%s", pulled, buf.String())
	}
}

// TestSetupOllama_ModelInstalled_DoesNotPull verifies setup reports the model
// ready, and runs no pull, when name:latest is already installed.
func TestSetupOllama_ModelInstalled_DoesNotPull(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a #!/bin/sh fake ollama binary, which exec.LookPath cannot find on Windows")
	}
	binDir := t.TempDir()
	pullLog := filepath.Join(binDir, "pull.log")
	script := "#!/bin/sh\nif [ \"$1\" = pull ]; then echo \"$2\" >> " + pullLog + "; fi\n"
	if err := os.WriteFile(filepath.Join(binDir, "ollama"), []byte(script), 0o755); err != nil {
		t.Fatalf("write fake ollama: %v", err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	t.Setenv("MEMORYWEB_EMBED_MODEL", "snowflake-arctic-embed")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"models": []map[string]string{{"name": "snowflake-arctic-embed:latest"}},
		})
	}))
	defer srv.Close()
	t.Setenv("OLLAMA_HOST", srv.URL)

	var buf bytes.Buffer
	if err := setupOllama(&buf, bufio.NewReader(strings.NewReader("")), false); err != nil {
		t.Fatalf("setupOllama: %v", err)
	}
	if _, err := os.Stat(pullLog); err == nil {
		t.Errorf("setup must not pull an installed model; output:\n%s", buf.String())
	}
	if !strings.Contains(buf.String(), "snowflake-arctic-embed is ready") {
		t.Errorf("expected ready message; got:\n%s", buf.String())
	}
}

func TestRunDoctor_AuthGatewayOllama(t *testing.T) {
	store, dbPath := newTestStore(t)
	home := t.TempDir()

	const token = "sekrit-gateway-key"
	gotAuth := ""
	model := db.EmbeddingModel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"models": []map[string]string{{"name": model}},
		})
	}))
	defer srv.Close()

	// Seal the ambient environment: db.OllamaAPIKey gives an exported
	// MEMORYWEB_OLLAMA_API_KEY precedence over OLLAMA_API_KEY, and LookupEnv
	// treats an explicit empty string as set — so this suppresses any
	// developer-machine key from leaking into the test (review note 2).
	t.Setenv("MEMORYWEB_OLLAMA_API_KEY", "")
	t.Setenv("OLLAMA_HOST", srv.URL)

	// Without the key the gateway 401s and the model check must fail loudly
	// (not "skipped"): the server IS reachable, the credential is missing.
	// The 401 must surface as a credential failure — not as model-not-found
	// guidance telling the user to pull a model that is present (review note 1).
	t.Setenv("OLLAMA_API_KEY", "")
	var buf bytes.Buffer
	runDoctor(store, &buf, dbPath, home, false)
	out := buf.String()
	if !strings.Contains(out, "[✓] Ollama server:") {
		t.Errorf("server should be reachable without auth; got:\n%s", out)
	}
	if !strings.Contains(out, "[✗] Ollama model:") {
		t.Errorf("model check must fail on 401 without a key; got:\n%s", out)
	}
	if !strings.Contains(out, "authentication failed (401) — set MEMORYWEB_OLLAMA_API_KEY or OLLAMA_API_KEY") {
		t.Errorf("401 must surface as a credential failure; got:\n%s", out)
	}
	if strings.Contains(out, "ollama pull") {
		t.Errorf("401 must not fall through to the pull guidance (the model is present server-side); got:\n%s", out)
	}

	// A wrong key fails the same way: the gateway refuses the credential,
	// the model list is never reached. Carried via the override so the
	// empty-string seal from the first phase stays in force.
	t.Setenv("MEMORYWEB_OLLAMA_API_KEY", "definitely-not-"+token)
	buf.Reset()
	runDoctor(store, &buf, dbPath, home, false)
	out = buf.String()
	if !strings.Contains(out, "authentication failed (401)") {
		t.Errorf("a wrong key must surface the credential failure; got:\n%s", out)
	}
	if strings.Contains(out, "ollama pull") {
		t.Errorf("a wrong key must not fall through to the pull guidance; got:\n%s", out)
	}

	// With the key the same gateway answers and the model reads ready (the
	// override carries it; OLLAMA_API_KEY stays sealed empty throughout).
	t.Setenv("MEMORYWEB_OLLAMA_API_KEY", token)
	buf.Reset()
	runDoctor(store, &buf, dbPath, home, false)
	out = buf.String()
	if !strings.Contains(out, model+" ready") {
		t.Errorf("model should be ready with the key; got:\n%s", out)
	}
	if gotAuth != "Bearer "+token {
		t.Errorf("gateway did not receive the Bearer token (got %q)", gotAuth)
	}
}

// TestRunBackfill_FailureMessages verifies the two failure-message branches when
// progressFired is true (candidates existed but all embeds failed): one for a
// reachable server and one for an unreachable server.
func TestRunBackfill_FailureMessages(t *testing.T) {
	store, _ := newTestStore(t)
	if !store.VecAvailable() {
		t.Skip("sqlite-vec not available")
	}

	// Disable Ollama so AddNode stores the node without an embedding, leaving
	// it as a backfill candidate, and so BackfillEmbeddings' embed calls all fail.
	t.Setenv("MEMORYWEB_OLLAMA_ENDPOINT", "disabled")
	if _, err := store.AddNode("backfill-test", "desc", "why", "test", nil, "", "decision"); err != nil {
		t.Fatalf("AddNode: %v", err)
	}

	t.Run("reachable", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		defer ln.Close()
		t.Setenv("OLLAMA_HOST", ln.Addr().String())

		var buf bytes.Buffer
		if err := runBackfill(store, &buf, false); err != nil {
			t.Fatalf("runBackfill: %v", err)
		}
		out := buf.String()
		if !strings.Contains(out, "server reachable on") {
			t.Errorf("expected reachable message; got:\n%s", out)
		}
		if strings.Contains(out, "ollama serve") {
			t.Errorf("reachable path must not tell user to run ollama serve; got:\n%s", out)
		}
	})

	t.Run("unreachable", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		addr := ln.Addr().String()
		ln.Close()
		t.Setenv("OLLAMA_HOST", addr)

		var buf bytes.Buffer
		if err := runBackfill(store, &buf, false); err != nil {
			t.Fatalf("runBackfill: %v", err)
		}
		out := buf.String()
		if !strings.Contains(out, "not reachable on") {
			t.Errorf("expected unreachable message; got:\n%s", out)
		}
	})
}

// ── keywords subcommand ──────────────────────────────────────────────────────

func TestRunKeywordsCmd_ListShowsEveryKeyWithDefaults(t *testing.T) {
	store, _ := newTestStore(t)
	var buf bytes.Buffer
	if err := runKeywordsCmd(store, &buf, nil); err != nil {
		t.Fatalf("runKeywordsCmd: %v", err)
	}
	out := buf.String()
	for _, setting := range db.KeywordSettings() {
		if !strings.Contains(out, setting.Key) {
			t.Errorf("list output missing %s:\n%s", setting.Key, out)
		}
	}
	if !strings.Contains(out, `(default) ["tbd","todo","fixme","open question","pending","placeholder","decide"]`) {
		t.Errorf("list output should show the default placeholder keywords:\n%s", out)
	}
}

func TestRunKeywordsCmd_SetGetClear_RoundTrip(t *testing.T) {
	store, _ := newTestStore(t)
	var buf bytes.Buffer
	if err := runKeywordsCmd(store, &buf, []string{"set", "drift_placeholder_keywords", `["wip", "zu erledigen"]`}); err != nil {
		t.Fatalf("set: %v", err)
	}

	buf.Reset()
	if err := runKeywordsCmd(store, &buf, []string{"get", "drift_placeholder_keywords"}); err != nil {
		t.Fatalf("get: %v", err)
	}
	if got := strings.TrimSpace(buf.String()); got != `["wip","zu erledigen"]` {
		t.Errorf("get after set = %q", got)
	}

	values, isDefault, err := store.GetKeywordList("drift_placeholder_keywords")
	if err != nil || isDefault || len(values) != 2 {
		t.Errorf("store value after set = %q (isDefault=%v, err=%v)", values, isDefault, err)
	}

	buf.Reset()
	if err := runKeywordsCmd(store, &buf, []string{"clear", "drift_placeholder_keywords"}); err != nil {
		t.Fatalf("clear: %v", err)
	}
	buf.Reset()
	if err := runKeywordsCmd(store, &buf, []string{"get", "drift_placeholder_keywords"}); err != nil {
		t.Fatalf("get: %v", err)
	}
	if got := strings.TrimSpace(buf.String()); !strings.HasPrefix(got, `(default) ["tbd"`) {
		t.Errorf("get after clear = %q, want defaults", got)
	}
}

func TestRunKeywordsCmd_SetInvalidValue_ErrorsAndKeepsValue(t *testing.T) {
	store, _ := newTestStore(t)
	var buf bytes.Buffer
	if err := runKeywordsCmd(store, &buf, []string{"set", "drift_superseded_keywords", `["veraltet"]`}); err != nil {
		t.Fatalf("seed set: %v", err)
	}
	err := runKeywordsCmd(store, &buf, []string{"set", "drift_superseded_keywords", "veraltet"})
	if err == nil || !strings.Contains(err.Error(), "JSON array of strings") {
		t.Fatalf("expected a JSON array error, got %v", err)
	}
	values, _, _ := store.GetKeywordList("drift_superseded_keywords")
	if len(values) != 1 || values[0] != "veraltet" {
		t.Errorf("rejected set must keep the stored value; got %q", values)
	}
}

func TestRunKeywordsCmd_UsageErrors(t *testing.T) {
	store, _ := newTestStore(t)
	for _, args := range [][]string{
		{"set", "drift_superseded_keywords"},
		{"get"},
		{"clear"},
		{"frobnicate"},
		{"get", "drift_typo_keywords"},
	} {
		var buf bytes.Buffer
		if err := runKeywordsCmd(store, &buf, args); err == nil {
			t.Errorf("expected an error for args %q", args)
		}
	}
}

func TestRunKeywordsCmd_InvalidStoredValue_ShownAsInvalid(t *testing.T) {
	store, _ := newTestStore(t)
	if _, err := store.DB().Exec(`INSERT INTO config(key,value) VALUES('drift_placeholder_keywords','["wip"')`); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	for _, args := range [][]string{{"get", "drift_placeholder_keywords"}, nil} {
		var buf bytes.Buffer
		if err := runKeywordsCmd(store, &buf, args); err != nil {
			t.Fatalf("runKeywordsCmd(%q): %v", args, err)
		}
		if !strings.Contains(buf.String(), `(invalid stored value ["wip", defaults apply) ["tbd"`) {
			t.Errorf("args %q: expected the invalid stored value to be shown; got:\n%s", args, buf.String())
		}
	}
}
