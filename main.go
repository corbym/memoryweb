package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/corbym/memoryweb/db"
	"github.com/corbym/memoryweb/stats"
	"github.com/corbym/memoryweb/tools"
)

// Version is the current build version. It is injected at build time via
// -ldflags="-X main.Version=vX.Y.Z" by the release workflow; the default
// value "dev" is used for local / untagged builds.
var Version = "dev"

// JSON-RPC 2.0 types
type Request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      interface{}     `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type Response struct {
	JSONRPC string      `json:"jsonrpc"`
	ID      interface{} `json:"id"`
	Result  interface{} `json:"result,omitempty"`
	Error   *RPCError   `json:"error,omitempty"`
}

type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type Notification struct {
	JSONRPC string      `json:"jsonrpc"`
	Method  string      `json:"method"`
	Params  interface{} `json:"params,omitempty"`
}

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "--help", "-h", "help":
			fmt.Fprintf(os.Stdout, "memoryweb %s\n\n", Version)
			fmt.Fprintln(os.Stdout, "Usage: memoryweb [subcommand] [flags]")
			fmt.Fprintln(os.Stdout, "")
			fmt.Fprintln(os.Stdout, "When run without a subcommand, memoryweb starts as an MCP server (stdin/stdout).")
			fmt.Fprintln(os.Stdout, "")
			fmt.Fprintln(os.Stdout, "Subcommands:")
			fmt.Fprintln(os.Stdout, "  setup          Install Claude Code hooks and configure desktop MCP clients")
			fmt.Fprintln(os.Stdout, "  install-skill  Install the memoryweb agent skill to ~/.claude/skills/memoryweb/SKILL.md")
			fmt.Fprintln(os.Stdout, "  options        View or set hook behaviour options")
			fmt.Fprintln(os.Stdout, "  keywords       View, set or clear the drift and lifecycle keyword lists")
			fmt.Fprintln(os.Stdout, "  doctor         Run diagnostic checks on the installation")
			fmt.Fprintln(os.Stdout, "  dream          Print a digest of recent nodes and drift candidates")
			fmt.Fprintln(os.Stdout, "  search         Search nodes and print lean results (for scripting / hooks)")
			fmt.Fprintln(os.Stdout, "  backfill       Generate embeddings for nodes that are missing one (--force clears all tables and rebuilds)")
			fmt.Fprintln(os.Stdout, "  merge-domains  Merge all nodes from one domain into another")
			fmt.Fprintln(os.Stdout, "  backup         Write a consistent standalone snapshot of the database")
			fmt.Fprintln(os.Stdout, "  import         Merge one database into another (preserves IDs and timestamps)")
			fmt.Fprintln(os.Stdout, "  purge          Hard-delete archived nodes (requires --confirm or --dry-run)")
			fmt.Fprintln(os.Stdout, "  stats          Manage stats files (dedupe)")
			fmt.Fprintln(os.Stdout, "  version        Print the version and exit")
			fmt.Fprintln(os.Stdout, "")
			fmt.Fprintln(os.Stdout, "Run 'memoryweb <subcommand> --help' for subcommand-specific flags.")
			return
		case "--version", "-v", "version":
			fmt.Println(Version)
			return
		case "dream":
			dreamCmd()
			return
		case "search":
			searchCmd()
			return
		case "backfill":
			backfillCmd()
			return
		case "install-skill":
			installSkillCmd()
			return
		case "setup":
			setupCmd()
			return
		case "options":
			optionsCmd()
			return
		case "keywords":
			keywordsCmd()
			return
		case "doctor":
			doctorCmd()
			return
		case "merge-domains":
			mergeDomainsCmd()
			return
		case "backup":
			backupCmd()
			return
		case "import":
			importCmd()
			return
		case "purge":
			purgeCmd()
			return
		case "stats":
			statsCmd()
			return
		default:
			fmt.Fprintf(os.Stderr, "memoryweb: unknown subcommand %q\n\n", os.Args[1])
			fmt.Fprintln(os.Stderr, "Subcommands: setup, install-skill, options, keywords, doctor, dream, search, backfill, merge-domains, backup, import, purge, stats, version")
			fmt.Fprintln(os.Stderr, "Run 'memoryweb --help' for usage.")
			os.Exit(1)
		}
	}

	dbPath := resolveDBPath()

	store, err := db.New(dbPath)
	if err != nil {
		log.Fatalf("failed to open db: %v", err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			log.Printf("[memoryweb] store close: %v", err)
		}
	}()

	handler := tools.New(store, Version)

	// Stats recording — always enabled; files default to the DB folder when
	// MEMORYWEB_STATS_FILE / MEMORYWEB_STATS_JSON_FILE are not set.
	humanPath := os.Getenv("MEMORYWEB_STATS_FILE")
	jsonPath := os.Getenv("MEMORYWEB_STATS_JSON_FILE")
	dbDir := filepath.Dir(dbPath)
	if humanPath == "" {
		humanPath = filepath.Join(dbDir, "memoryweb-stats.log")
	}
	if jsonPath == "" {
		jsonPath = filepath.Join(dbDir, "memoryweb-stats.jsonl")
	}
	rec := stats.New(humanPath, jsonPath)
	flushStats := func() {
		if _, err := rec.Flush(); err != nil {
			log.Printf("[memoryweb] stats flush: %v", err)
		}
	}
	defer flushStats()

	// Flush stats and exit cleanly on SIGTERM / SIGINT. Using os.Exit(0)
	// is the only reliable way to unblock a scanner.Scan call; closing
	// os.Stdin does NOT unblock it on all platforms.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		<-sigCh
		flushStats()
		if err := store.Close(); err != nil {
			log.Printf("[memoryweb] store close on signal: %v", err)
		}
		os.Exit(0)
	}()

	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 1024*1024), 1024*1024)
	encoder := json.NewEncoder(os.Stdout)

	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}

		var req Request
		if err := json.Unmarshal(line, &req); err != nil {
			writeError(encoder, nil, -32700, "parse error")
			continue
		}

		// Notifications have no ID - fire and forget
		if req.ID == nil && req.Method == "notifications/initialized" {
			// Signal the client to refresh its tool list. This ensures that if
			// the server binary was updated between sessions, the agent picks up
			// the current schema rather than relying on a stale cached copy.
			encoder.Encode(map[string]interface{}{ //nolint:errcheck
				"jsonrpc": "2.0",
				"method":  "notifications/tools/list_changed",
			})
			continue
		}

		result, rpcErr := dispatch(req, handler, rec)
		resp := Response{JSONRPC: "2.0", ID: req.ID}
		if rpcErr != nil {
			resp.Error = rpcErr
		} else {
			resp.Result = result
		}
		encoder.Encode(resp)
	}
}

func resolveDBPath() string {
	if dbPath := os.Getenv("MEMORYWEB_DB"); dbPath != "" {
		return dbPath
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".memoryweb", ".memoryweb.db")
}

// dreamCmd implements the "memoryweb dream" subcommand.
func dreamCmd() {
	flags := flag.NewFlagSet("dream", flag.ExitOnError)
	dbFlag := flags.String("db", resolveDBPath(), "path to the SQLite database file")
	flags.Parse(os.Args[2:]) //nolint:errcheck // ExitOnError handles the error

	store, err := db.New(*dbFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: open database: %v\n", err)
		os.Exit(1)
	}
	defer func() {
		if err := store.Close(); err != nil {
			log.Printf("[memoryweb] store close: %v", err)
		}
	}()

	if err := runDream(store, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

// runDream prints a digest of recent nodes and drift candidates to out.
func runDream(store *db.Store, out io.Writer) error {
	fmt.Fprintln(out, "== memoryweb dream ==")
	fmt.Fprintln(out)

	// ── recent nodes ──────────────────────────────────────────────────────────
	recent, err := store.RecentChanges("", 10, nil)
	if err != nil {
		return fmt.Errorf("recent changes: %w", err)
	}

	fmt.Fprintf(out, "Recent nodes (%d):\n", len(recent))
	for _, node := range recent {
		fmt.Fprintf(out, "  [%s] %s\n", node.Domain, node.Label)
	}
	if len(recent) == 0 {
		fmt.Fprintln(out, "  (none)")
	}
	fmt.Fprintln(out)

	// ── drift candidates ──────────────────────────────────────────────────────
	drift, err := store.FindDrift("", 5, nil, nil, "", 2)
	if err != nil {
		return fmt.Errorf("find drift: %w", err)
	}

	fmt.Fprintf(out, "Drift candidates (%d):\n", len(drift))
	for _, drift := range drift {
		fmt.Fprintf(out, "  %s: %s\n", drift.Node.Label, drift.Reason)
	}
	if len(drift) == 0 {
		fmt.Fprintln(out, "  (none)")
	}
	fmt.Fprintln(out)

	// ── disconnected nodes ────────────────────────────────────────────────────
	disconnected, err := store.FindDisconnected("", nil, nil, 50)
	if err != nil {
		return fmt.Errorf("find disconnected: %w", err)
	}

	fmt.Fprintf(out, "Disconnected nodes (%d):\n", len(disconnected))
	for _, node := range disconnected {
		fmt.Fprintf(out, "  [%s] %s\n", node.Domain, node.Label)
	}
	if len(disconnected) == 0 {
		fmt.Fprintln(out, "  (none)")
	}
	fmt.Fprintln(out)

	fmt.Fprintln(out, "== end ==")
	return nil
}

// searchCmd implements the "memoryweb search" subcommand.
func searchCmd() {
	flags := flag.NewFlagSet("search", flag.ExitOnError)
	dbFlag := flags.String("db", "", "database path (default ~/.memoryweb.db)")
	query := flags.String("query", "", "search terms")
	domain := flags.String("domain", "", "restrict to domain")
	limit := flags.Int("limit", 10, "max results")
	lean := flags.Bool("lean", false, "compact one-line output")
	exact := flags.Bool("exact", false, "exact sub-string label match instead of semantic search (for hyphenated IDs)")
	flags.Parse(os.Args[2:]) //nolint:errcheck // ExitOnError handles the error
	if err := runSearchCmd(os.Stdout, *dbFlag, *query, *domain, *limit, *lean, *exact); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

// runSearchCmd opens the DB, runs SearchNodes, and writes results to out.
// With lean=false it prints one JSON object per result; with lean=true it
// prints a compact single-line summary per result.
func runSearchCmd(out io.Writer, dbPath, query, domain string, limit int, lean, exact bool) error {
	if strings.TrimSpace(query) == "" {
		return fmt.Errorf("--query is required")
	}
	if dbPath == "" {
		dbPath = resolveDBPath()
	}
	store, err := db.New(dbPath)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			log.Printf("[memoryweb] store close: %v", err)
		}
	}()

	var result *db.SearchResult
	if exact {
		result, err = store.SearchNodesExact(query, domain, limit, "", nil)
	} else {
		result, err = store.SearchNodes(query, domain, limit, "", nil)
	}
	if err != nil {
		return fmt.Errorf("search: %w", err)
	}
	if len(result.Nodes) == 0 {
		return nil
	}

	for _, nr := range result.Nodes {
		if lean {
			why := searchTruncateWhy(nr.Node.WhyMatters)
			meta := nr.Node.Domain
			if nr.Node.NodeKind != "" {
				meta = nr.Node.Domain + ", " + nr.Node.NodeKind
			}
			dist := ""
			if nr.SemanticDistance != nil && *nr.SemanticDistance != 0 {
				dist = fmt.Sprintf("  %.4f", *nr.SemanticDistance)
			}
			fmt.Fprintf(out, "[%s] %s -- %s (%s)%s\n", nr.Node.ID, nr.Node.Label, why, meta, dist)
		} else {
			b, _ := json.Marshal(nr)
			fmt.Fprintln(out, string(b))
		}
	}
	return nil
}

// searchTruncateWhy truncates a why_matters string to ≤150 chars at a sentence
// boundary where possible, or appends "..." otherwise.
func searchTruncateWhy(s string) string {
	const limit = 150
	if len(s) <= limit {
		return s
	}
	sub := s[:limit]
	lastBoundary := -1
	for i := 0; i < len(sub); i++ {
		if sub[i] == '.' || sub[i] == '!' || sub[i] == '?' {
			next := i + 1
			if next >= len(sub) || sub[next] == ' ' || sub[next] == '\n' || sub[next] == '\t' {
				lastBoundary = i + 1
			}
		}
	}
	if lastBoundary > 0 {
		return strings.TrimRight(s[:lastBoundary], " \t\n")
	}
	return s[:limit] + "..."
}

// backfillCmd implements the "memoryweb backfill" subcommand.
func backfillCmd() {
	flags := flag.NewFlagSet("backfill", flag.ExitOnError)
	dbFlag := flags.String("db", resolveDBPath(), "path to the SQLite database file")
	quiet := flags.Bool("q", false, "suppress progress output")
	force := flags.Bool("force", false, "clear all embedding tables and rebuild from scratch (use after bulk revise or upgrading)")
	flags.Parse(os.Args[2:]) //nolint:errcheck // ExitOnError handles the error

	store, err := db.New(*dbFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: open database: %v\n", err)
		os.Exit(1)
	}
	defer func() {
		if err := store.Close(); err != nil {
			log.Printf("[memoryweb] store close: %v", err)
		}
	}()

	if *force {
		// Probe Ollama before clearing — wiping all embeddings when Ollama is down
		// would leave the deployment with no semantic search until --force succeeds.
		if _, probeErr := db.Embed("probe"); probeErr != nil {
			fmt.Fprintf(os.Stderr, "error: --force requires a running Ollama instance (probe failed: %v)\n", probeErr)
			os.Exit(1)
		}
		if !*quiet {
			fmt.Fprintln(os.Stdout, "Clearing all embedding tables...")
		}
		if err := store.ClearAllEmbeddings(); err != nil {
			fmt.Fprintf(os.Stderr, "error: clear embeddings: %v\n", err)
			os.Exit(1)
		}
	}

	if err := runBackfill(store, os.Stdout, *quiet); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

// drawProgressBar writes a progress bar to out using a carriage return to
// update in place. format: "  [=========>          ] 45/100 (45%)"
func drawProgressBar(out io.Writer, done, total int) {
	const width = 30
	pct := 0.0
	if total > 0 {
		pct = float64(done) / float64(total)
	}
	filled := int(pct * float64(width))
	var bar string
	if filled >= width {
		bar = strings.Repeat("=", width)
	} else {
		bar = strings.Repeat("=", filled) + ">" + strings.Repeat(" ", width-filled-1)
	}
	fmt.Fprintf(out, "\r  [%s] %d/%d (%d%%)", bar, done, total, int(pct*100))
}

// runBackfill generates embeddings for all live nodes that do not yet have one.
// Requires Ollama to be running with the model named by db.EmbeddingModel().
func runBackfill(store *db.Store, out io.Writer, quiet bool) error {
	if !store.VecAvailable() {
		return fmt.Errorf("sqlite-vec extension is not available; cannot generate embeddings\n" +
			"  Ensure memoryweb was built with CGO and sqlite-vec support")
	}

	if !quiet {
		model := db.EmbeddingModel()
		fmt.Fprintln(out, "Backfilling embeddings for nodes without one...")
		fmt.Fprintf(out, "  This requires Ollama to be running with the %s model.\n", model)
		fmt.Fprintf(out, "  Run: ollama pull %s\n", model)
	}

	var progressFired bool
	var progress func(done, total int)
	if !quiet {
		progress = func(done, total int) {
			progressFired = true
			// done=0 is a sentinel from the supplementary pass meaning
			// "Ollama was attempted but nothing was stored" — don't render
			// a 0% bar for a pass that never made progress.
			if done > 0 {
				drawProgressBar(out, done, total)
			}
		}
	}

	n, err := store.BackfillEmbeddings(progress)
	if err != nil {
		return fmt.Errorf("backfill: %w", err)
	}

	// End the progress line before printing the summary.
	if !quiet && progressFired {
		fmt.Fprintln(out)
	}

	if !quiet {
		switch {
		case n > 0:
			fmt.Fprintf(out, "Backfilled %d node(s).\n", n)
		case progressFired:
			// Candidates existed but all embeds failed. Name the resolved
			// endpoint so a remote OLLAMA_HOST setup isn't told to "ollama serve"
			// locally, and distinguish a reachable server (model/auth problem)
			// from an unreachable one.
			if ollamaTCPReachable(2 * time.Second) {
				fmt.Fprintf(out, "No embeddings stored — server reachable on %s; check the embedding model (%s) and gateway auth (MEMORYWEB_OLLAMA_API_KEY / OLLAMA_API_KEY); pull the model with: ollama pull %s\n",
					db.OllamaHost(), db.EmbeddingModel(), db.EmbeddingModel())
			} else {
				fmt.Fprintf(out, "No embeddings stored — Ollama not reachable on %s; check OLLAMA_HOST and the network (local serving: ollama serve)\n",
					db.OllamaHost())
			}
		default:
			fmt.Fprintln(out, "All embeddings are up to date.")
		}
	}
	return nil
}

// ── setup subcommand ──────────────────────────────────────────────────────────

// detectedAgent represents a desktop MCP client found on the system.
type detectedAgent struct {
	Name       string // human-readable name, e.g. "Claude Desktop"
	ConfigPath string // path to the MCP server config JSON file
}

// agentSupportDir returns the OS-specific application-support directory rooted
// at home. macOS: ~/Library/Application Support; Windows: %APPDATA%;
// Linux/other: ~/.config.
func agentSupportDir(home string) string {
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(home, "Library", "Application Support")
	case "windows":
		if appdata := os.Getenv("APPDATA"); appdata != "" {
			return appdata
		}
		return filepath.Join(home, "AppData", "Roaming")
	default:
		return filepath.Join(home, ".config")
	}
}

// detectDesktopAgents returns desktop MCP clients that appear to be installed,
// based on whether the application's data directory already exists.
func detectDesktopAgents(home string) []detectedAgent {
	support := agentSupportDir(home)
	var agents []detectedAgent

	// Claude Desktop — config file is claude_desktop_config.json inside the
	// Claude/ subdirectory of the support dir.
	claudeDir := filepath.Join(support, "Claude")
	if info, err := os.Stat(claudeDir); err == nil && info.IsDir() {
		agents = append(agents, detectedAgent{
			Name:       "Claude Desktop",
			ConfigPath: filepath.Join(claudeDir, "claude_desktop_config.json"),
		})
	}

	// ChatGPT Desktop — not available on Linux.
	if runtime.GOOS != "linux" {
		chatgptDir := filepath.Join(support, "ChatGPT")
		if info, err := os.Stat(chatgptDir); err == nil && info.IsDir() {
			agents = append(agents, detectedAgent{
				Name:       "ChatGPT Desktop",
				ConfigPath: filepath.Join(chatgptDir, "mcp.json"),
			})
		}
	}

	return agents
}

// setupWriteMCPServerConfig reads the MCP server config at configPath (or
// starts with an empty object if the file does not exist), ensures the
// memoryweb entry is present under "mcpServers", and writes it back.
// The operation is idempotent.
func setupWriteMCPServerConfig(configPath, exePath, dbPath string) error {
	var cfg map[string]interface{}
	if data, err := os.ReadFile(configPath); err == nil {
		if err := json.Unmarshal(data, &cfg); err != nil {
			return fmt.Errorf("cannot parse %s: %w", configPath, err)
		}
	}
	if cfg == nil {
		cfg = make(map[string]interface{})
	}

	servers, _ := cfg["mcpServers"].(map[string]interface{})
	if servers == nil {
		servers = make(map[string]interface{})
	}
	servers["memoryweb"] = map[string]interface{}{
		"command": exePath,
		"env": map[string]interface{}{
			"MEMORYWEB_DB": dbPath,
		},
	}
	cfg["mcpServers"] = servers

	output, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(configPath), 0700); err != nil {
		return fmt.Errorf("create config dir: %w", err)
	}
	return os.WriteFile(configPath, output, 0600)
}

// installSkillCmd implements the "memoryweb install-skill" subcommand.
func installSkillCmd() {
	flags := flag.NewFlagSet("install-skill", flag.ExitOnError)
	dryRun := flags.Bool("dry-run", false, "print what would change without writing")
	flags.Parse(os.Args[2:]) //nolint:errcheck // ExitOnError handles the error

	home, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: cannot determine home directory: %v\n", err)
		os.Exit(1)
	}
	if err := runInstallSkill(os.Stdout, home, *dryRun); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

// runInstallSkill writes the embedded memoryweb skill to
// ~/.claude/skills/memoryweb/SKILL.md. It is idempotent: if the file already
// exists and matches the embedded content, it prints "already up to date" and
// returns nil. In dry-run mode it reports what would happen without writing.
func runInstallSkill(out io.Writer, home string, dryRun bool) error {
	skillPath := filepath.Join(home, ".claude", "skills", "memoryweb", "SKILL.md")

	existing, readErr := os.ReadFile(skillPath)
	alreadyCurrent := readErr == nil && string(existing) == skillContent

	if dryRun {
		if alreadyCurrent {
			fmt.Fprintf(out, "[dry-run] memoryweb skill is already up to date at %s\n", skillPath)
		} else if errors.Is(readErr, os.ErrNotExist) {
			fmt.Fprintf(out, "[dry-run] would install memoryweb skill at %s\n", skillPath)
		} else {
			fmt.Fprintf(out, "[dry-run] would update memoryweb skill at %s\n", skillPath)
		}
		return nil
	}

	if alreadyCurrent {
		fmt.Fprintln(out, "memoryweb skill is already up to date")
		return nil
	}

	if err := os.MkdirAll(filepath.Dir(skillPath), 0755); err != nil {
		return fmt.Errorf("create skill dir: %w", err)
	}
	if err := os.WriteFile(skillPath, []byte(skillContent), 0644); err != nil {
		return fmt.Errorf("write skill: %w", err)
	}

	if errors.Is(readErr, os.ErrNotExist) {
		fmt.Fprintf(out, "memoryweb skill installed at %s\n", skillPath)
	} else {
		fmt.Fprintf(out, "memoryweb skill updated at %s\n", skillPath)
	}
	return nil
}

// doctorCheckSkill inspects ~/.claude/skills/memoryweb/SKILL.md and returns
// ok/warn/fail depending on whether it is present, stale, or missing.
func doctorCheckSkill(home string) (message, status string) {
	skillPath := filepath.Join(home, ".claude", "skills", "memoryweb", "SKILL.md")
	data, err := os.ReadFile(skillPath)
	if err != nil {
		return "skill not installed — run: memoryweb install-skill", "fail"
	}
	if string(data) != skillContent {
		return "skill is stale — run: memoryweb install-skill", "warn"
	}
	return "memoryweb skill up to date", "ok"
}

// setupCmd implements the "memoryweb setup" subcommand.
func setupCmd() {
	flags := flag.NewFlagSet("setup", flag.ExitOnError)
	dbFlag := flags.String("db", "", "memoryweb database path (default ~/.memoryweb.db)")
	dryRun := flags.Bool("dry-run", false, "print resulting config without writing; skip Ollama prompts")
	hooksDirFlag := flags.String("hooks-dir", "", "directory containing hook scripts (default: hooks/ next to binary)")
	flags.Parse(os.Args[2:]) //nolint:errcheck // ExitOnError handles the error

	if err := runSetup(os.Stdout, os.Stdin, *dryRun, *dbFlag, *hooksDirFlag, ""); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

// runSetup installs Claude Code hooks into ~/.claude/settings.json,
// detects desktop MCP clients (Claude Desktop, ChatGPT Desktop) and offers to
// configure each one, then optionally sets up Ollama for semantic search.
// Separated from setupCmd so tests can inject writers and readers.
func runSetup(out io.Writer, in io.Reader, dryRun bool, dbPath, hooksDir, homeOverride string) error {
	var home string
	if homeOverride != "" {
		home = homeOverride
	} else {
		var err error
		home, err = os.UserHomeDir()
		if err != nil {
			return fmt.Errorf("cannot determine home directory: %w", err)
		}
	}

	// Wrap in with a bufio.Reader once so that all y/N prompts share the same
	// buffered reader and successive calls do not lose unconsumed bytes.
	reader := bufio.NewReader(in)

	// Locate hooks directory.
	if hooksDir == "" {
		exe, err := os.Executable()
		if err != nil {
			return fmt.Errorf("cannot determine binary path: %w", err)
		}
		binDir := filepath.Dir(exe)
		// Primary: hooks/ next to the binary (dev / tarball install).
		candidate := filepath.Join(binDir, "hooks")
		if _, err := os.Stat(candidate); err != nil {
			// Fallback: <prefix>/share/memoryweb/hooks (Homebrew / FHS install).
			// Binary lives at <prefix>/bin/memoryweb; hooks at <prefix>/share/memoryweb/hooks.
			candidate = filepath.Join(filepath.Dir(binDir), "share", "memoryweb", "hooks")
		}
		hooksDir = candidate
	}

	saveHook := filepath.Join(hooksDir, "memoryweb_save_hook.sh")
	precompactHook := filepath.Join(hooksDir, "memoryweb_precompact_hook.sh")
	userpromptsubmitHook := filepath.Join(hooksDir, "memoryweb_userpromptsubmit_hook.sh")
	subagentStartHook := filepath.Join(hooksDir, "memoryweb_subagent_start_hook.sh")
	subagentStopHook := filepath.Join(hooksDir, "memoryweb_subagent_stop_hook.sh")
	postcompactHook := filepath.Join(hooksDir, "memoryweb_postcompact_hook.sh")

	for _, script := range []string{saveHook, precompactHook, userpromptsubmitHook, subagentStartHook, subagentStopHook, postcompactHook} {
		info, err := os.Stat(script)
		if err != nil {
			return fmt.Errorf("hook script not found: %s (%w)", script, err)
		}
		if info.Mode()&0o111 == 0 && runtime.GOOS != "windows" {
			return fmt.Errorf("hook script is not executable: %s", script)
		}
	}

	if dbPath == "" {
		dbPath = filepath.Join(home, ".memoryweb", ".memoryweb.db")
		// Warn if the legacy path also exists — data may be split across two files.
		legacyPath := filepath.Join(home, ".memoryweb.db")
		if _, err := os.Stat(legacyPath); err == nil {
			if _, err2 := os.Stat(dbPath); err2 == nil {
				fmt.Fprintf(out, "warning: both %s and %s exist — you may have data in both locations.\n"+
					"         Consider migrating: cp %s %s\n", legacyPath, dbPath, legacyPath, dbPath)
			}
		}
	} else if abs, err := filepath.Abs(dbPath); err == nil {
		// Resolve relative paths (e.g. --db ./x.db) against the current
		// working directory so the value embedded in hook and MCP client
		// configs is stable regardless of the client's runtime CWD.
		dbPath = abs
	}

	// ── Claude Code hooks ─────────────────────────────────────────────────────

	// Read or start with an empty settings object.
	settingsPath := filepath.Join(home, ".claude", "settings.json")
	var settings map[string]interface{}
	if data, err := os.ReadFile(settingsPath); err == nil {
		if err := json.Unmarshal(data, &settings); err != nil {
			return fmt.Errorf("cannot parse %s: %w", settingsPath, err)
		}
	}
	if settings == nil {
		settings = make(map[string]interface{})
	}

	hooks, _ := settings["hooks"].(map[string]interface{})
	if hooks == nil {
		hooks = make(map[string]interface{})
	}

	makeEntry := func(command string) map[string]interface{} {
		return map[string]interface{}{
			"hooks": []interface{}{
				map[string]interface{}{
					"type":    "command",
					"command": command,
					"env": map[string]interface{}{
						"MEMORYWEB_DB": dbPath,
					},
				},
			},
		}
	}

	hooks["Stop"] = setupUpsertCommand(setupToSlice(hooks["Stop"]), saveHook, makeEntry(saveHook))
	hooks["PreCompact"] = setupUpsertCommand(setupToSlice(hooks["PreCompact"]), precompactHook, makeEntry(precompactHook))
	hooks["UserPromptSubmit"] = setupUpsertCommand(setupToSlice(hooks["UserPromptSubmit"]), userpromptsubmitHook, makeEntry(userpromptsubmitHook))
	hooks["SubagentStart"] = setupUpsertCommand(setupToSlice(hooks["SubagentStart"]), subagentStartHook, makeEntry(subagentStartHook))
	hooks["SubagentStop"] = setupUpsertCommand(setupToSlice(hooks["SubagentStop"]), subagentStopHook, makeEntry(subagentStopHook))
	hooks["PostCompact"] = setupUpsertCommand(setupToSlice(hooks["PostCompact"]), postcompactHook, makeEntry(postcompactHook))

	settings["hooks"] = hooks

	claudeOutput, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal settings: %w", err)
	}

	if dryRun {
		fmt.Fprintln(out, string(claudeOutput))
	} else {
		stateDir := filepath.Join(home, ".memoryweb", "hook_state")
		if err := os.MkdirAll(stateDir, 0700); err != nil {
			return fmt.Errorf("create state dir: %w", err)
		}
		if err := os.MkdirAll(filepath.Join(home, ".claude"), 0700); err != nil {
			return fmt.Errorf("create .claude dir: %w", err)
		}
		if err := os.WriteFile(settingsPath, claudeOutput, 0600); err != nil {
			return fmt.Errorf("write settings: %w", err)
		}
		fmt.Fprintln(out, "memoryweb hooks installed. Restart Claude Code to activate.")
	}

	// ── Agent skill ──────────────────────────────────────────────────────────
	if err := runInstallSkill(out, home, dryRun); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: could not install skill: %v\n", err)
	}

	// ── Desktop agent detection ───────────────────────────────────────────────

	exePath, exeErr := os.Executable()
	if exeErr != nil {
		fmt.Fprintf(out, "Warning: cannot determine binary path — skipping desktop agent configuration: %v\n", exeErr)
	} else {
		desktopAgents := detectDesktopAgents(home)
		for _, agent := range desktopAgents {
			if dryRun {
				preview := map[string]interface{}{
					"mcpServers": map[string]interface{}{
						"memoryweb": map[string]interface{}{
							"command": exePath,
							"env":     map[string]interface{}{"MEMORYWEB_DB": dbPath},
						},
					},
				}
				previewJSON, _ := json.MarshalIndent(preview, "", "  ")
				fmt.Fprintf(out, "[dry-run] %s detected — would write to %s:\n%s\n",
					agent.Name, agent.ConfigPath, previewJSON)
				continue
			}

			fmt.Fprintf(out, "Detected %s. Configure it? [y/N] ", agent.Name)
			if setupReadYN(reader) {
				if err := setupWriteMCPServerConfig(agent.ConfigPath, exePath, dbPath); err != nil {
					fmt.Fprintf(out, "Warning: could not configure %s: %v\n", agent.Name, err)
				} else {
					fmt.Fprintf(out, "%s configured. Restart %s to activate memoryweb.\n",
						agent.Name, agent.Name)
				}
			}
		}
	}

	// ── Ollama ────────────────────────────────────────────────────────────────

	if err := setupOllama(out, reader, dryRun); err != nil {
		return err
	}
	return nil
}

// setupOllama checks whether Ollama is installed and whether the configured
// embedding model is pulled, prompting the user to install/pull as needed.
// In dry-run mode it reports what would happen without prompting. Returns an
// error when the server could not be started.
func setupOllama(out io.Writer, in *bufio.Reader, dryRun bool) error {
	_, err := exec.LookPath("ollama")
	if err != nil {
		// Ollama not installed.
		if dryRun {
			fmt.Fprintln(out, "[dry-run] Ollama not found — would prompt to install via https://ollama.com/install.sh")
			return nil
		}
		fmt.Fprint(out, "Semantic search requires Ollama. Install it? [y/N] ")
		if setupReadYN(in) {
			cmd := exec.Command("sh", "-c", "curl -fsSL https://ollama.com/install.sh | sh")
			cmd.Stdout = out
			cmd.Stderr = out
			if err := cmd.Run(); err != nil {
				fmt.Fprintf(out, "Ollama install failed: %v\n", err)
			}
		} else {
			fmt.Fprintln(out, "Advisory: Install Ollama from https://ollama.com/download to enable semantic search.")
		}
		return nil
	}

	// Ollama is installed; ensure the server is running.
	if err := setupStartOllama(out, dryRun); err != nil {
		fmt.Fprintf(out, "error: %v\n", err)
		return err
	}

	// Check if the model is pulled. Reuse the HTTP model list doctor uses so
	// both commands apply the same match rule (db.OllamaModelInstalled).
	model := db.EmbeddingModel()
	names, err := ollamaModelNames(5 * time.Second)
	if err != nil || !db.OllamaModelInstalled(names, model) {
		if dryRun {
			fmt.Fprintf(out, "[dry-run] %s not found — would pull automatically\n", model)
			return nil
		}
		fmt.Fprintf(out, "Pulling %s model for semantic search...\n", model)
		cmd := exec.Command("ollama", "pull", model)
		cmd.Stdout = out
		cmd.Stderr = out
		if err := cmd.Run(); err != nil {
			fmt.Fprintf(out, "Pull failed: %v\n", err)
		}
		return nil
	}

	fmt.Fprintf(out, "Ollama: %s is ready.\n", model)
	return nil
}

// setupStartOllama ensures the Ollama server is running. It checks whether
// the resolved Ollama address (db.OllamaHost — localhost:11434 unless
// OLLAMA_HOST says otherwise) is already accepting connections; if not, it
// starts "ollama serve" as a detached background process and polls until
// ready. Returns a non-nil error if the server never becomes ready.
func setupStartOllama(out io.Writer, dryRun bool) error {
	if ollamaTCPReachable(time.Second) {
		fmt.Fprintln(out, "Ollama: server already running.")
		return nil
	}

	// A configured, unreachable OLLAMA_HOST (e.g. a container or remote host
	// that isn't up yet) can never be satisfied by spawning a local "ollama
	// serve" — that starts a different server than the one configured, and
	// the user's own target is still down. Fail fast instead of leaving an
	// orphaned/misleading local process behind. No OLLAMA_HOST set means the
	// default local target, which the fallback below is meant to start.
	if os.Getenv("OLLAMA_HOST") != "" {
		addr := db.OllamaHost()
		if dryRun {
			fmt.Fprintf(out, "[dry-run] OLLAMA_HOST is set to %s, which is not reachable — would not spawn a local server for a configured target; start Ollama there.\n", addr)
			return nil
		}
		return fmt.Errorf("OLLAMA_HOST is set to %s, which is not reachable — start Ollama there; memoryweb will not spawn a local server for a configured target", addr)
	}

	if dryRun {
		fmt.Fprintln(out, "[dry-run] Ollama server not running — would start via 'ollama serve'")
		return nil
	}

	fmt.Fprint(out, "Starting Ollama server... ")
	cmd := exec.Command("ollama", "serve")
	cmd.Stdout = nil
	cmd.Stderr = nil
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(out, "failed: %v\n", err)
		return err
	}

	// Poll until the HTTP API responds, up to 30 seconds.
	client := &http.Client{Timeout: 2 * time.Second}
	if waitForOllamaReady(client, db.OllamaHost()+"/api/tags", time.Now().Add(30*time.Second)) {
		fmt.Fprintln(out, "started.")
		return nil
	}
	fmt.Fprintf(out, "failed: Ollama server did not become ready within 30s; check 'ollama serve'.\n")
	return fmt.Errorf("Ollama server did not become ready within 30s")
}

// waitForOllamaReady polls url until it returns any HTTP response or deadline
// passes. Returns true only when the endpoint answered.
func waitForOllamaReady(client *http.Client, url string, deadline time.Time) bool {
	for time.Now().Before(deadline) {
		resp, err := client.Get(url)
		if err == nil {
			resp.Body.Close()
			return true
		}
		time.Sleep(500 * time.Millisecond)
	}
	return false
}

// ollamaDialAddr returns host:port suitable for net.Dial, derived from
// db.OllamaHost() with any scheme stripped.
func ollamaDialAddr() string {
	addr := db.OllamaHost()
	addr = strings.TrimPrefix(addr, "https://")
	addr = strings.TrimPrefix(addr, "http://")
	return addr
}

// ollamaTCPReachable reports whether the resolved Ollama address (see
// db.OllamaHost, which honours OLLAMA_HOST) accepts a TCP connection within
// timeout. Shared by setupStartOllama and runDoctor's "Ollama server" check
// so both resolve the address the same way the embedding client does.
func ollamaTCPReachable(timeout time.Duration) bool {
	conn, err := net.DialTimeout("tcp", ollamaDialAddr(), timeout)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

// errOllamaUnauthorized classifies 401 responses from Ollama so doctor can
// surface a credential failure instead of the (misleading, in that case)
// model-not-found guidance — the model is usually present server-side when
// the gateway just refuses the key.
var errOllamaUnauthorized = errors.New("ollama: unauthorized")

// ollamaModelNames fetches the model list over HTTP (GET /api/tags) with the
// configured Bearer key when one is set (db.OllamaAPIKey), the same way the
// embedding client reaches a remote or gateway-fronted OLLAMA_HOST. It replaces
// shelling out to a local `ollama list` — which cannot exist when Ollama runs
// on another host — so doctor's model check works for remote servers.
func ollamaModelNames(timeout time.Duration) ([]string, error) {
	client := &http.Client{Timeout: timeout}
	req, err := http.NewRequest(http.MethodGet, db.OllamaHost()+"/api/tags", nil)
	if err != nil {
		return nil, err
	}
	if key := db.OllamaAPIKey(); key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, fmt.Errorf("%w: /api/tags returned 401 Unauthorized — set MEMORYWEB_OLLAMA_API_KEY or OLLAMA_API_KEY", errOllamaUnauthorized)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("ollama /api/tags: status %s", resp.Status)
	}
	var payload struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(payload.Models))
	for _, m := range payload.Models {
		names = append(names, m.Name)
	}
	return names, nil
}

// setupReadYN reads one line from in and returns true if the answer is "y".
// Returns false on EOF or any other input.
func setupReadYN(in *bufio.Reader) bool {
	line, err := in.ReadString('\n')
	if err != nil && len(line) == 0 {
		return false
	}
	return strings.ToLower(strings.TrimSpace(line)) == "y"
}

// setupToSlice safely converts an interface{} to []interface{}.
func setupToSlice(v interface{}) []interface{} {
	if v == nil {
		return nil
	}
	s, _ := v.([]interface{})
	return s
}

// setupUpsertCommand ensures exactly one entry for cmd exists in entries. If
// an entry whose nested command matches by basename already exists, it is
// replaced (handles install-path changes across releases). Otherwise appended.
func setupUpsertCommand(entries []interface{}, cmd string, newEntry interface{}) []interface{} {
	base := filepath.Base(cmd)
	out := make([]interface{}, 0, len(entries)+1)
	replaced := false
	for _, entry := range entries {
		entryMap, ok := entry.(map[string]interface{})
		if !ok {
			out = append(out, entry)
			continue
		}
		hookEntries, _ := entryMap["hooks"].([]interface{})
		match := false
		for _, hookEntry := range hookEntries {
			hookMap, ok := hookEntry.(map[string]interface{})
			if !ok {
				continue
			}
			existing, _ := hookMap["command"].(string)
			if filepath.Base(existing) == base {
				match = true
				break
			}
		}
		if match {
			// Collapses every stale entry for this hook (old install paths or
			// a previous --db) into a single fresh entry carrying the current
			// env — so re-running setup never leaves old hooks firing with a
			// stale MEMORYWEB_DB. Only the fields setup owns (type, command,
			// env) are refreshed; any user-added keys on the kept entry survive.
			if !replaced {
				if fresh, ok := newEntry.(map[string]interface{}); ok {
					merged := make(map[string]interface{}, len(entryMap)+len(fresh))
					for k, v := range entryMap {
						merged[k] = v
					}
					for k, v := range fresh {
						merged[k] = v
					}
					out = append(out, merged)
				} else {
					out = append(out, newEntry)
				}
				replaced = true
			}
			continue
		}
		out = append(out, entry)
	}
	if !replaced {
		out = append(out, newEntry)
	}
	return out
}

// setupContainsCommand reports whether any entry in the slice contains the
// given command path in its nested "hooks" array.
func setupContainsCommand(entries []interface{}, cmd string) bool {
	for _, entry := range entries {
		entryMap, ok := entry.(map[string]interface{})
		if !ok {
			continue
		}
		hookEntries, _ := entryMap["hooks"].([]interface{})
		for _, hookEntry := range hookEntries {
			hookMap, ok := hookEntry.(map[string]interface{})
			if ok && hookMap["command"] == cmd {
				return true
			}
		}
	}
	return false
}

// ── options subcommand ────────────────────────────────────────────────────────

type optionSpec struct {
	key    string
	defVal interface{} // bool or int
	desc   string
}

var optionSpecs = []optionSpec{
	{"session_orient_enabled", false, "orient() nudge when orient not yet called (UserPromptSubmit hook)"},
	{"auto_recall", false, "inject relevant memories on each prompt (UserPromptSubmit hook)"},
	{"pre_compact_enabled", false, "file before compaction (PreCompact hook)"},
	{"reinject_on_compact", false, "reinject orient (domain+topic) after compaction (PostCompact hook)"},
	{"sweep_interval_turns", 15, "turns between filing prompts; 0 disables (Stop hook)"},
	{"dream_injection", true, "include dream digest in filing prompt; false skips it (Stop hook and PreCompact hook)"},
	{"subagent_orient_enabled", false, "orient sub-agents into parent scope + inject digest (SubagentStart hook)"},
	{"subagent_audit_enabled", false, "orphan audit on sub-agent stop (SubagentStop hook)"},
}

func optionsCmd() {
	home, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: cannot determine home directory: %v\n", err)
		os.Exit(1)
	}
	cfgPath := filepath.Join(home, ".memoryweb", "config.json")
	if err := runOptionsCmd(os.Stdout, cfgPath, os.Args[2:]); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func runOptionsCmd(out io.Writer, cfgPath string, args []string) error {
	flags := flag.NewFlagSet("options", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.String("db", "", "database path (ignored; options are stored in config.json, not the database)")
	if err := flags.Parse(args); err != nil {
		return fmt.Errorf("usage: memoryweb options [set <key> <value>]")
	}
	args = flags.Args()

	if len(args) == 0 {
		return optionsPrint(cfgPath, out)
	}
	if args[0] == "set" {
		if len(args) < 3 {
			return fmt.Errorf("'options set' requires a key and value\nUsage: memoryweb options set <key> <value>")
		}
		return optionsSet(cfgPath, args[1], args[2], out)
	}
	return fmt.Errorf("unknown options subcommand %q\nUsage: memoryweb options [set <key> <value>]", args[0])
}

func optionsPrint(cfgPath string, out io.Writer) error {
	cfg := readConfig(cfgPath)
	for _, spec := range optionSpecs {
		fmt.Fprintf(out, "%-30s %-5v  %s\n", spec.key, cfg[spec.key], spec.desc)
	}
	return nil
}

// readConfig reads ~/.memoryweb/config.json, applying defaults for missing keys.
func readConfig(cfgPath string) map[string]interface{} {
	result := make(map[string]interface{})
	for _, spec := range optionSpecs {
		result[spec.key] = spec.defVal
	}
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		return result
	}
	var raw map[string]interface{}
	if json.Unmarshal(data, &raw) == nil {
		for k, v := range raw {
			result[k] = v
		}
	}
	return result
}

func optionsSet(cfgPath, key, value string, out io.Writer) error {
	var spec *optionSpec
	for i := range optionSpecs {
		if optionSpecs[i].key == key {
			spec = &optionSpecs[i]
			break
		}
	}
	if spec == nil {
		keys := make([]string, len(optionSpecs))
		for i, spec := range optionSpecs {
			keys[i] = spec.key
		}
		sort.Strings(keys)
		return fmt.Errorf("unknown option %q; valid keys: %s", key, strings.Join(keys, ", "))
	}

	var parsed interface{}
	switch spec.defVal.(type) {
	case bool:
		switch strings.ToLower(value) {
		case "true", "1", "on":
			parsed = true
		case "false", "0", "off":
			parsed = false
		default:
			return fmt.Errorf("invalid value %q for %s: expected true/false/on/off/1/0", value, key)
		}
	case int:
		n, err := strconv.Atoi(value)
		if err != nil || n < 0 {
			return fmt.Errorf("invalid value %q for %s: expected a non-negative integer", value, key)
		}
		parsed = n
	default:
		return fmt.Errorf("unsupported option type for %s", key)
	}

	cfg := readConfig(cfgPath)
	cfg[key] = parsed

	if err := os.MkdirAll(filepath.Dir(cfgPath), 0700); err != nil {
		return fmt.Errorf("create config dir: %w", err)
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}
	if err := os.WriteFile(cfgPath, append(data, '\n'), 0600); err != nil {
		return fmt.Errorf("write config: %w", err)
	}
	fmt.Fprintf(out, "set %s = %v\n", key, parsed)
	return nil
}

// ── doctor subcommand ─────────────────────────────────────────────────────────

// DoctorCheck is a single diagnostic result produced by runDoctor.
type DoctorCheck struct {
	Name    string `json:"name"`
	Status  string `json:"status"` // "ok", "fail", "warn", "info"
	Message string `json:"message"`
}

// DoctorReport is the full structured output of the doctor command when
// the --json flag is used.
type DoctorReport struct {
	Passed bool          `json:"passed"`
	Checks []DoctorCheck `json:"checks"`
}

// doctorCmd implements the "memoryweb doctor" subcommand.
func doctorCmd() {
	flags := flag.NewFlagSet("doctor", flag.ExitOnError)
	dbFlag := flags.String("db", resolveDBPath(), "path to the SQLite database file")
	jsonFlag := flags.Bool("json", false, "output results as machine-readable JSON")
	flags.Parse(os.Args[2:]) //nolint:errcheck // ExitOnError handles the error

	store, err := db.New(*dbFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: open database: %v\n", err)
		os.Exit(1)
	}
	defer func() {
		if err := store.Close(); err != nil {
			log.Printf("[memoryweb] store close: %v", err)
		}
	}()

	home, _ := os.UserHomeDir()
	if !runDoctor(store, os.Stdout, *dbFlag, home, *jsonFlag) {
		os.Exit(1)
	}
}

// runDoctor runs all diagnostic checks, writes output to out, and returns true
// if all checks pass (i.e. no "fail" results). Informational ("info") and warning
// ("warn") results do not affect the return value.
func runDoctor(store *db.Store, out io.Writer, dbPath, home string, jsonMode bool) bool {
	var checks []DoctorCheck

	add := func(name, status, message string) {
		checks = append(checks, DoctorCheck{Name: name, Status: status, Message: message})
	}

	// ── 1. Database ───────────────────────────────────────────────────────────
	applied, expected, schemaErr := store.SchemaVersion()
	switch {
	case schemaErr != nil:
		add("Database", "fail", fmt.Sprintf("%s — could not read schema version: %v", dbPath, schemaErr))
	case applied < expected:
		add("Database", "fail", fmt.Sprintf("%s (WAL, schema v%d — expected v%d; run the binary to migrate)", dbPath, applied, expected))
	default:
		add("Database", "ok", fmt.Sprintf("%s (WAL, schema v%d)", dbPath, applied))
	}

	// ── 2. sqlite-vec / semantic search ───────────────────────────────────────
	vecVer := store.VecVersion()
	live, covered, embErr := store.EmbeddingCoverage()
	switch {
	case embErr != nil:
		add("sqlite-vec", "warn", fmt.Sprintf("error checking coverage: %v", embErr))
	case vecVer == "":
		add("sqlite-vec", "warn", "not available (text search fallback active)")
	case live == 0:
		add("sqlite-vec", "ok", fmt.Sprintf("%s — no nodes to embed", vecVer))
	case covered < live:
		pct := int(float64(covered) * 100 / float64(live))
		add("sqlite-vec", "warn", fmt.Sprintf("%s — %d/%d nodes embedded (%d%%) — run: memoryweb backfill", vecVer, covered, live, pct))
	default:
		add("sqlite-vec", "ok", fmt.Sprintf("%s — %d/%d nodes embedded (100%%)", vecVer, covered, live))
	}

	// ── 3–5. Ollama ───────────────────────────────────────────────────────────
	// Probe the server FIRST over the network (db.OllamaHost honours OLLAMA_HOST):
	// a remote or gateway-fronted Ollama needs no local binary, and gating the
	// server check on the binary hid reachable remote servers behind
	// "not found in PATH". The model check goes over HTTP /api/tags with the
	// Bearer key when one is configured, so auth-fronted gateways work too.
	remoteConfigured := os.Getenv("OLLAMA_HOST") != ""
	_, binErr := exec.LookPath("ollama")
	ollamaBinOK := binErr == nil

	ollamaServerOK := ollamaTCPReachable(2 * time.Second)
	if ollamaServerOK {
		add("Ollama server", "ok", fmt.Sprintf("reachable on %s", db.OllamaHost()))
	} else {
		hint := "run: ollama serve"
		if remoteConfigured {
			hint = fmt.Sprintf("check OLLAMA_HOST (%s) and the network", db.OllamaHost())
		}
		add("Ollama server", "fail", fmt.Sprintf("not reachable on %s — %s", db.OllamaHost(), hint))
	}

	switch {
	case ollamaBinOK:
		add("Ollama binary", "ok", "found")
	case remoteConfigured && ollamaServerOK:
		add("Ollama binary", "ok", fmt.Sprintf("not needed (remote OLLAMA_HOST %s)", db.OllamaHost()))
	case remoteConfigured:
		add("Ollama binary", "warn", "not found in PATH (only needed to serve locally) — https://ollama.com/download")
	default:
		add("Ollama binary", "warn", "not found in PATH — install from https://ollama.com/download")
	}

	if key := db.OllamaAPIKey(); key != "" {
		add("Ollama auth", "ok", "API key set (Bearer token will be sent)")
	} else {
		add("Ollama auth", "ok", "no API key (unauthenticated — set MEMORYWEB_OLLAMA_API_KEY or OLLAMA_API_KEY for gateway auth)")
	}

	if ollamaServerOK {
		model := db.EmbeddingModel()
		if names, err := ollamaModelNames(2 * time.Second); err == nil && db.OllamaModelInstalled(names, model) {
			add("Ollama model", "ok", model+" ready")
		} else if errors.Is(err, errOllamaUnauthorized) {
			add("Ollama model", "fail", "authentication failed (401) — set MEMORYWEB_OLLAMA_API_KEY or OLLAMA_API_KEY")
		} else {
			add("Ollama model", "fail", model+" not found — run: ollama pull "+model)
		}
	} else {
		add("Ollama model", "warn", "skipped (Ollama server not available)")
	}

	// ── 6. Claude Code hooks ──────────────────────────────────────────────────
	hooksMsg, hooksStatus := doctorCheckHooks(home)
	add("Claude hooks", hooksStatus, hooksMsg)

	// ── 6a. Agent skill ───────────────────────────────────────────────────────
	skillMsg, skillStatus := doctorCheckSkill(home)
	add("Agent skill", skillStatus, skillMsg)

	// ── 7. Graph stats (informational) ────────────────────────────────────────
	liveNodes, archivedNodes, nodeErr := store.NodeCounts()
	edges, edgeErr := store.EdgeCount()
	domains, domErr := store.ListDomains()
	aliases, aliasErr := store.ListAliases()

	if nodeErr != nil || edgeErr != nil || domErr != nil || aliasErr != nil {
		add("Graph", "info", "error reading graph stats")
	} else {
		domainStr := fmt.Sprintf("%d domain(s)", len(domains))
		if len(domains) > 0 {
			domainStr = fmt.Sprintf("%d domain(s) (%s)", len(domains), strings.Join(domains, ", "))
		}
		add("Graph", "info", fmt.Sprintf("%d live nodes, %d archived, %d edges, %s, %d alias(es)",
			liveNodes, archivedNodes, edges, domainStr, len(aliases)))
	}

	// ── 8. Drift snapshot (informational) ─────────────────────────────────────
	drift, driftErr := store.FindDrift("", 100, nil, nil, "", 2)
	if driftErr != nil {
		add("Drift", "info", fmt.Sprintf("error reading drift candidates: %v", driftErr))
	} else if len(drift) == 0 {
		add("Drift", "info", "no candidates")
	} else {
		cats := map[string]int{}
		for _, drift := range drift {
			switch {
			case strings.HasPrefix(drift.Reason, "explicitly marked"):
				cats["contradicts"]++
			case strings.HasPrefix(drift.Reason, "label suggests"):
				cats["stale labels"]++
			case strings.HasPrefix(drift.Reason, "open question"):
				cats["old open questions"]++
			case strings.HasPrefix(drift.Reason, "possible duplicate"):
				cats["duplicates"]++
			case strings.HasPrefix(drift.Reason, "standing rule"):
				cats["low-connection standing rules"]++
			case strings.HasPrefix(drift.Reason, "connected placeholder"):
				cats["resolved placeholders"]++
			default:
				cats["transient"]++
			}
		}
		var parts []string
		for _, key := range []string{"contradicts", "stale labels", "old open questions", "duplicates", "low-connection standing rules", "resolved placeholders", "transient"} {
			if count := cats[key]; count > 0 {
				parts = append(parts, fmt.Sprintf("%d %s", count, key))
			}
		}
		add("Drift", "info", fmt.Sprintf("%d candidate(s): %s", len(drift), strings.Join(parts, ", ")))
	}

	// ── 9. Audit log recency (informational) ──────────────────────────────────
	entry, ok, auditErr := store.LastAuditEntry()
	if auditErr != nil {
		add("Last activity", "info", fmt.Sprintf("error reading audit log: %v", auditErr))
	} else if !ok {
		add("Last activity", "info", "(no activity recorded)")
	} else {
		add("Last activity", "info", fmt.Sprintf("%s %s (node %q)",
			entry.ActionedAt.Format("2006-01-02"), entry.Action, entry.NodeLabel))
	}

	// ── 10. Update check ──────────────────────────────────────────────────────
	if Version == "dev" {
		add("Update", "info", "running dev build — skipping update check")
	} else {
		latest, updateErr := checkLatestRelease()
		switch {
		case updateErr != nil:
			add("Update", "info", "could not check (offline or rate-limited)")
		case latest == Version:
			add("Update", "ok", fmt.Sprintf("up to date (%s)", Version))
		default:
			add("Update", "warn", fmt.Sprintf("%s available — download from https://github.com/corbym/memoryweb/releases/latest", latest))
		}
	}

	// ── determine overall pass/fail ───────────────────────────────────────────
	passed := true
	for _, c := range checks {
		if c.Status == "fail" {
			passed = false
			break
		}
	}

	// ── emit output ───────────────────────────────────────────────────────────
	if jsonMode {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(DoctorReport{Passed: passed, Checks: checks}); err != nil {
			fmt.Fprintf(os.Stderr, "error: encode JSON: %v\n", err)
		}
		return passed
	}

	for _, c := range checks {
		sym := map[string]string{
			"ok":   "✓",
			"fail": "✗",
			"warn": "!",
			"info": "i",
		}[c.Status]
		fmt.Fprintf(out, "[%s] %-16s %s\n", sym, c.Name+":", c.Message)
	}
	return passed
}

// doctorCheckHooks inspects ~/.claude/settings.json and returns a
// human-readable message and status about the memoryweb hook configuration.
// It validates every hook `setup` installs (Stop/save, PreCompact,
// UserPromptSubmit, SubagentStart, SubagentStop, PostCompact).
func doctorCheckHooks(home string) (message, status string) {
	settingsPath := filepath.Join(home, ".claude", "settings.json")

	data, err := os.ReadFile(settingsPath)
	if err != nil {
		return "settings.json not found — run: memoryweb setup", "fail"
	}

	var settings map[string]interface{}
	if err := json.Unmarshal(data, &settings); err != nil {
		return fmt.Sprintf("settings.json is not valid JSON: %v", err), "fail"
	}

	hooks, _ := settings["hooks"].(map[string]interface{})

	type hookCheck struct {
		event  string // Claude Code hook event key
		name   string // human-readable name for reports
		script string // hook script filename
	}
	checks := []hookCheck{
		{"Stop", "Stop", "memoryweb_save_hook.sh"},
		{"PreCompact", "PreCompact", "memoryweb_precompact_hook.sh"},
		{"UserPromptSubmit", "UserPromptSubmit", "memoryweb_userpromptsubmit_hook.sh"},
		{"SubagentStart", "SubagentStart", "memoryweb_subagent_start_hook.sh"},
		{"SubagentStop", "SubagentStop", "memoryweb_subagent_stop_hook.sh"},
		{"PostCompact", "PostCompact", "memoryweb_postcompact_hook.sh"},
	}

	var issues []string
	installed := 0
	for _, c := range checks {
		cmd := doctorFindHookCommand(setupToSlice(hooks[c.event]), c.script)
		if cmd == "" {
			issues = append(issues, c.name+" hook missing")
			continue
		}
		installed++
		info, err := os.Stat(cmd)
		if err != nil {
			issues = append(issues, fmt.Sprintf("%s hook script missing: %s", c.name, cmd))
		} else if runtime.GOOS != "windows" && info.Mode()&0o111 == 0 {
			issues = append(issues, fmt.Sprintf("%s hook not executable: %s", c.name, cmd))
		}
	}

	if len(issues) == 0 {
		return "All hooks installed", "ok"
	}
	if installed == 0 {
		return strings.Join(issues, "; ") + " — run: memoryweb setup", "fail"
	}
	return strings.Join(issues, "; "), "warn"
}

// doctorFindHookCommand scans a hooks slice for the first command path that
// ends with the given suffix (e.g. "memoryweb_save_hook.sh").
func doctorFindHookCommand(entries []interface{}, suffix string) string {
	for _, entry := range entries {
		entryMap, ok := entry.(map[string]interface{})
		if !ok {
			continue
		}
		hookEntries, _ := entryMap["hooks"].([]interface{})
		for _, hookEntry := range hookEntries {
			hookMap, ok := hookEntry.(map[string]interface{})
			if !ok {
				continue
			}
			cmd, _ := hookMap["command"].(string)
			if strings.HasSuffix(cmd, suffix) {
				return cmd
			}
		}
	}
	return ""
}

// checkLatestRelease fetches the latest release tag from GitHub and returns it.
// It returns an error on network failure, non-200 response, or malformed JSON.
func checkLatestRelease() (string, error) {
	client := &http.Client{Timeout: 3 * time.Second}
	req, err := http.NewRequest("GET", "https://api.github.com/repos/corbym/memoryweb/releases/latest", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "memoryweb")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GitHub API returned %d", resp.StatusCode)
	}
	var body struct {
		TagName string `json:"tag_name"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return "", fmt.Errorf("decode response: %w", err)
	}
	if body.TagName == "" {
		return "", fmt.Errorf("empty tag_name in response")
	}
	return body.TagName, nil
}

// mergeDomainsCmd implements the "memoryweb merge-domains" subcommand.
const keywordsUsage = `Usage: memoryweb keywords [--db <path>] [list | get <key> | set <key> <json-array> | clear <key>]`

// keywordsCmd implements "memoryweb keywords": read, set and clear the
// drift/lifecycle keyword lists stored in the database's config table
// (STORY-025). Unlike "options", these live in the database, because they
// change what audit(mode=stale) reports for that database.
func keywordsCmd() {
	flags := flag.NewFlagSet("keywords", flag.ExitOnError)
	dbFlag := flags.String("db", resolveDBPath(), "path to the SQLite database file")
	flags.Usage = func() {
		fmt.Fprintln(os.Stderr, keywordsUsage)
		fmt.Fprintln(os.Stderr, "")
		fmt.Fprintln(os.Stderr, "Each value is a JSON array of strings. Matching is case-insensitive substring")
		fmt.Fprintln(os.Stderr, "matching. Clearing a key restores the built-in defaults.")
		fmt.Fprintln(os.Stderr, "")
		flags.PrintDefaults()
	}
	flags.Parse(os.Args[2:]) //nolint:errcheck // ExitOnError handles the error

	store, err := db.New(*dbFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: open database: %v\n", err)
		os.Exit(1)
	}
	runErr := runKeywordsCmd(store, os.Stdout, flags.Args())
	if err := store.Close(); err != nil {
		log.Printf("[memoryweb] store close: %v", err)
	}
	if runErr != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", runErr)
		os.Exit(1)
	}
}

// runKeywordsCmd runs one keywords action against store and writes the result to out.
func runKeywordsCmd(store *db.Store, out io.Writer, args []string) error {
	action := "list"
	if len(args) > 0 {
		action = args[0]
	}
	switch action {
	case "list":
		if len(args) > 1 {
			return fmt.Errorf("'keywords list' takes no arguments\n%s", keywordsUsage)
		}
		for _, setting := range db.KeywordSettings() {
			line, err := keywordValueLine(store, setting.Key)
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "%s\n  %s\n  %s\n", setting.Key, setting.Description, line)
		}
		return nil
	case "get":
		if len(args) != 2 {
			return fmt.Errorf("'keywords get' requires a key\n%s", keywordsUsage)
		}
		line, err := keywordValueLine(store, args[1])
		if err != nil {
			return err
		}
		fmt.Fprintln(out, line)
		return nil
	case "set":
		if len(args) != 3 {
			return fmt.Errorf("'keywords set' requires a key and a JSON array value\n%s", keywordsUsage)
		}
		if err := store.SetKeywordList(args[1], args[2]); err != nil {
			return err
		}
		line, err := keywordValueLine(store, args[1])
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "%s set to %s\n", args[1], line)
		return nil
	case "clear":
		if len(args) != 2 {
			return fmt.Errorf("'keywords clear' requires a key\n%s", keywordsUsage)
		}
		if err := store.ClearKeywordList(args[1]); err != nil {
			return err
		}
		fmt.Fprintf(out, "%s cleared; defaults apply\n", args[1])
		return nil
	default:
		return fmt.Errorf("unknown keywords action %q\n%s", action, keywordsUsage)
	}
}

// keywordValueLine renders a key's effective value as a JSON array, prefixed
// with "(default) " when no value is stored, or with the invalid stored value
// when one is stored but cannot be used.
func keywordValueLine(store *db.Store, key string) (string, error) {
	values, isDefault, err := store.GetKeywordList(key)
	var invalid *db.InvalidKeywordValueError
	if err != nil && !errors.As(err, &invalid) {
		return "", err
	}
	encoded, marshalErr := json.Marshal(values)
	if marshalErr != nil {
		return "", marshalErr
	}
	switch {
	case invalid != nil:
		return fmt.Sprintf("(invalid stored value %s, defaults apply) %s", invalid.Raw, encoded), nil
	case isDefault:
		return "(default) " + string(encoded), nil
	default:
		return string(encoded), nil
	}
}

func mergeDomainsCmd() {
	flags := flag.NewFlagSet("merge-domains", flag.ExitOnError)
	dbFlag := flags.String("db", resolveDBPath(), "path to the SQLite database file")
	source := flags.String("source", "", "source domain to merge from (required)")
	target := flags.String("target", "", "target domain to merge into (required)")
	dryRun := flags.Bool("dry-run", false, "print what would happen without making changes")
	flags.Parse(os.Args[2:]) //nolint:errcheck // ExitOnError handles the error

	if *source == "" || *target == "" {
		fmt.Fprintln(os.Stderr, "error: --source and --target are required")
		flags.Usage()
		os.Exit(1)
	}

	store, err := db.New(*dbFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: open database: %v\n", err)
		os.Exit(1)
	}
	defer func() {
		if err := store.Close(); err != nil {
			log.Printf("[memoryweb] store close: %v", err)
		}
	}()

	if err := runMergeDomains(store, os.Stdout, *source, *target, *dryRun); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func backupCmd() {
	flags := flag.NewFlagSet("backup", flag.ExitOnError)
	dbFlag := flags.String("db", resolveDBPath(), "path to the SQLite database file")
	flags.Usage = func() {
		fmt.Fprintln(os.Stderr, "Usage: memoryweb backup [--db <path>] <destination>")
		fmt.Fprintln(os.Stderr, "")
		fmt.Fprintln(os.Stderr, "Writes a consistent standalone snapshot (single file, no -wal/-shm sidecars)")
		fmt.Fprintln(os.Stderr, "that is safe to copy or sync even while memoryweb is running. Never copy the")
		fmt.Fprintln(os.Stderr, "live .db folder directly — the .db and -wal can desync and corrupt.")
		fmt.Fprintln(os.Stderr, "")
		flags.PrintDefaults()
	}
	flags.Parse(os.Args[2:]) //nolint:errcheck // ExitOnError handles the error

	rest := flags.Args()
	if len(rest) != 1 {
		fmt.Fprintln(os.Stderr, "error: exactly one destination path is required")
		flags.Usage()
		os.Exit(1)
	}

	if err := db.Backup(*dbFlag, rest[0]); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("backup written to %s\n", rest[0])
}

// importCmd implements the "memoryweb import" subcommand.
func importCmd() {
	flags := flag.NewFlagSet("import", flag.ExitOnError)
	flags.Usage = func() {
		fmt.Fprintln(os.Stderr, "Usage: memoryweb import --src <source.db> --dst <target.db> [flags]")
		fmt.Fprintln(os.Stderr, "")
		fmt.Fprintln(os.Stderr, "Merges the source database into the target, preserving all node IDs,")
		fmt.Fprintln(os.Stderr, "timestamps, and relationship types. Target content is never overwritten.")
		fmt.Fprintln(os.Stderr, "Re-running the same import is safe (idempotent).")
		fmt.Fprintln(os.Stderr, "")
		fmt.Fprintln(os.Stderr, "After import, regenerate embeddings with:")
		fmt.Fprintln(os.Stderr, "  memoryweb backfill --db <target.db>")
		fmt.Fprintln(os.Stderr, "")
		flags.PrintDefaults()
	}
	srcFlag := flags.String("src", "", "source database path (required)")
	dstFlag := flags.String("dst", "", "destination database path (required)")
	dryRun := flags.Bool("dry-run", false, "report what would be imported without writing")
	reportPath := flags.String("report", "", "write a JSON summary to this file")
	skipArchived := flags.Bool("skip-archived", false, "exclude archived nodes (and their edges)")
	includeAuditLog := flags.Bool("include-audit-log", false, "import audit_log rows for imported nodes")
	onConflict := flags.String("on-conflict", "error", `how to handle ID conflicts: "error" (default) or "skip"`)
	batchSize := flags.Int("batch-size", 500, "nodes/edges per transaction")
	flags.Parse(os.Args[2:]) //nolint:errcheck // ExitOnError handles the error

	if *srcFlag == "" || *dstFlag == "" {
		fmt.Fprintln(os.Stderr, "error: --src and --dst are required")
		flags.Usage()
		os.Exit(1)
	}
	if *onConflict != "error" && *onConflict != "skip" {
		fmt.Fprintf(os.Stderr, "error: --on-conflict must be \"error\" or \"skip\", got %q\n", *onConflict)
		os.Exit(1)
	}

	opts := db.ImportOptions{
		SkipArchived:    *skipArchived,
		IncludeAuditLog: *includeAuditLog,
		OnConflict:      *onConflict,
		BatchSize:       *batchSize,
		DryRun:          *dryRun,
	}

	report, err := db.ImportDB(*srcFlag, *dstFlag, opts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}

	if *dryRun {
		fmt.Println("[dry-run] no changes written")
	}
	fmt.Printf("nodes: %d imported, %d skipped, %d conflicts\n",
		report.ImportedNodes, len(report.SkippedNodes), len(report.ConflictNodes))
	fmt.Printf("edges: %d imported, %d skipped\n",
		report.ImportedEdges, len(report.SkippedEdges))
	if report.HasSourceEmbeddings {
		fmt.Printf("note: source had embeddings — run to regenerate: memoryweb backfill --db %s\n", *dstFlag)
	}

	if *reportPath != "" {
		if err := writeImportReport(report, *reportPath); err != nil {
			fmt.Fprintf(os.Stderr, "error writing report: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("report written to %s\n", *reportPath)
	}
}

// writeImportReport marshals report as indented JSON and writes it to path.
func writeImportReport(report *db.ImportReport, path string) error {
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal report: %w", err)
	}
	return os.WriteFile(path, append(data, '\n'), 0600)
}

// runMergeDomains performs or previews the domain merge. Separated from
// mergeDomainsCmd so tests can inject a writer.
func runMergeDomains(store *db.Store, out io.Writer, source, target string, dryRun bool) error {
	result, err := store.MergeDomains(source, target, dryRun)
	if err != nil {
		return err
	}

	if dryRun {
		fmt.Fprintf(out, "Would move %d node(s) from %q to %q.", result.NodesMoved, source, target)
		if len(result.LabelCollisions) == 0 {
			fmt.Fprintln(out, " No label collisions detected.")
		} else {
			fmt.Fprintf(out, " %d label collision(s) detected: %s\n",
				len(result.LabelCollisions), strings.Join(result.LabelCollisions, ", "))
		}
		return nil
	}

	fmt.Fprintf(out, "Moved %d node(s) from %q to %q. Alias %q → %q created.",
		result.NodesMoved, source, target, source, target)
	if len(result.LabelCollisions) == 0 {
		fmt.Fprintln(out, "")
	} else {
		fmt.Fprintf(out, " %d label collision(s): %s\n",
			len(result.LabelCollisions), strings.Join(result.LabelCollisions, ", "))
	}
	return nil
}

// statsCmd implements the "memoryweb stats" subcommand group.
func statsCmd() {
	if len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, "Usage: memoryweb stats <subcommand>")
		fmt.Fprintln(os.Stderr, "Subcommands:")
		fmt.Fprintln(os.Stderr, "  dedupe  <jsonl-path>             Deduplicate a stats JSONL file by session_id")
		fmt.Fprintln(os.Stderr, "  rebuild --since <date> <path>    Back-fill v1.59 fields in a stats JSONL file")
		os.Exit(1)
	}
	switch os.Args[2] {
	case "dedupe":
		statsDedupeCmd()
	case "rebuild":
		statsRebuildCmd()
	default:
		fmt.Fprintf(os.Stderr, "memoryweb stats: unknown subcommand %q\n", os.Args[2])
		os.Exit(1)
	}
}

// statsDedupeCmd implements "memoryweb stats dedupe <path>".
func statsDedupeCmd() {
	flags := flag.NewFlagSet("stats dedupe", flag.ExitOnError)
	flags.Usage = func() {
		fmt.Fprintln(os.Stderr, "Usage: memoryweb stats dedupe <jsonl-path>")
		fmt.Fprintln(os.Stderr, "")
		fmt.Fprintln(os.Stderr, "Rewrites a stats JSONL file in place, collapsing duplicate rows for the same")
		fmt.Fprintln(os.Stderr, "session into one (key: session_id; legacy rows: start_ts). A backup is saved")
		fmt.Fprintln(os.Stderr, "to <path>.bak before any changes are made.")
		flags.PrintDefaults()
	}
	flags.Parse(os.Args[3:]) //nolint:errcheck // ExitOnError handles the error
	args := flags.Args()
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "error: exactly one JSONL file path is required")
		flags.Usage()
		os.Exit(1)
	}
	path := args[0]
	orig, deduped, err := stats.Dedupe(path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	removed := orig - deduped
	fmt.Printf("dedupe: %d → %d rows (%d duplicate(s) removed); backup at %s.bak\n",
		orig, deduped, removed, path)
	fmt.Fprintln(os.Stderr, "note: rows written before v1.59.0 have incorrect node/orphan/edge counts — treat as estimates.")
	fmt.Fprintln(os.Stderr, "      Run 'memoryweb stats rebuild --since <date> <path>' to back-fill corrected counts.")
}

// statsRebuildCmd implements "memoryweb stats rebuild --since <date> <path>".
// It reads the JSONL, ensures v1.59 fields exist (defaulting to zero for old rows
// within the --since window), and rewrites the file in place.
func statsRebuildCmd() {
	flags := flag.NewFlagSet("stats rebuild", flag.ExitOnError)
	since := flags.String("since", "", "Only process rows on or after this date (YYYY-MM-DD)")
	flags.Usage = func() {
		fmt.Fprintln(os.Stderr, "Usage: memoryweb stats rebuild --since <date> <jsonl-path>")
		fmt.Fprintln(os.Stderr, "")
		fmt.Fprintln(os.Stderr, "Back-fills v1.59 fields (edges_inline, edges_connect, inline_share, edges_per_node)")
		fmt.Fprintln(os.Stderr, "for sessions in the file that are missing them. Rows before --since are left unchanged.")
		fmt.Fprintln(os.Stderr, "A backup is saved to <path>.bak before any changes are made.")
		flags.PrintDefaults()
	}
	flags.Parse(os.Args[3:]) //nolint:errcheck
	args := flags.Args()
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "error: exactly one JSONL file path is required")
		flags.Usage()
		os.Exit(1)
	}
	path := args[0]

	var sinceTime time.Time
	if *since != "" {
		var err error
		sinceTime, err = time.Parse("2006-01-02", *since)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: invalid --since date %q (want YYYY-MM-DD): %v\n", *since, err)
			os.Exit(1)
		}
	}

	data, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	// Write backup first.
	if err := os.WriteFile(path+".bak", data, 0600); err != nil {
		fmt.Fprintf(os.Stderr, "error writing backup: %v\n", err)
		os.Exit(1)
	}

	type row map[string]any
	var rows []row
	var modified int
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var r row
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			fmt.Fprintf(os.Stderr, "error parsing row: %v\n", err)
			os.Exit(1)
		}
		// Apply only if row is within --since window.
		if !sinceTime.IsZero() {
			if ts, ok := r["start_ts"].(string); ok {
				t, _ := time.Parse(time.RFC3339, ts)
				if t.Before(sinceTime) {
					rows = append(rows, r)
					continue
				}
			}
		}
		changed := false
		for _, field := range []string{"edges_inline", "edges_connect"} {
			if _, ok := r[field]; !ok {
				r[field] = 0
				changed = true
			}
		}
		for _, field := range []string{"inline_share", "edges_per_node"} {
			if _, ok := r[field]; !ok {
				r[field] = 0.0
				changed = true
			}
		}
		if changed {
			modified++
		}
		rows = append(rows, r)
	}

	var sb strings.Builder
	for _, r := range rows {
		b, _ := json.Marshal(r)
		sb.Write(b)
		sb.WriteByte('\n')
	}
	if err := os.WriteFile(path, []byte(sb.String()), 0600); err != nil {
		fmt.Fprintf(os.Stderr, "error writing output: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("rebuild: %d rows processed, %d updated; backup at %s.bak\n", len(rows), modified, path)
}

func purgeCmd() {
	flags := flag.NewFlagSet("purge", flag.ExitOnError)
	dbFlag := flags.String("db", resolveDBPath(), "path to the SQLite database file")
	domainFlag := flags.String("domain", "", "scope purge to this domain only")
	beforeFlag := flags.String("before", "", "purge only nodes archived before this ISO8601 date (e.g. 2026-01-01)")
	dryRun := flags.Bool("dry-run", false, "print what would be purged without deleting anything")
	confirm := flags.Bool("confirm", false, "required to actually execute; without it nothing is deleted")
	includeLive := flags.Bool("include-live", false, "also hard-delete live (non-archived) nodes matching --domain — irreversible, requires --domain")
	flags.Parse(os.Args[2:]) //nolint:errcheck // ExitOnError handles the error

	if !*dryRun && !*confirm {
		fmt.Fprintln(os.Stderr, "warning: no action taken. Use --confirm to purge archived nodes, or --dry-run to preview.")
		os.Exit(1)
	}

	if *includeLive && *domainFlag == "" {
		fmt.Fprintln(os.Stderr, "error: --include-live requires --domain (refusing to hard-delete every live node in the database)")
		os.Exit(1)
	}

	var beforeTime *time.Time
	if *beforeFlag != "" {
		t, err := time.Parse(time.RFC3339, *beforeFlag)
		if err != nil {
			t, err = time.Parse("2006-01-02", *beforeFlag)
			if err != nil {
				fmt.Fprintf(os.Stderr, "error: invalid --before value (use ISO8601 date or datetime): %s\n", *beforeFlag)
				os.Exit(1)
			}
		}
		beforeTime = &t
	}

	store, err := db.New(*dbFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: open database: %v\n", err)
		os.Exit(1)
	}
	defer func() {
		if err := store.Close(); err != nil {
			log.Printf("[memoryweb] store close: %v", err)
		}
	}()

	result, err := store.Purge(*domainFlag, beforeTime, *dryRun, *includeLive)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}

	if *dryRun {
		fmt.Printf("DRY RUN — no changes will be made.\n")
		fmt.Printf("%d node(s) would be purged:\n", len(result.Nodes))
		for _, node := range result.Nodes {
			archived := "live"
			if node.ArchivedAt != nil {
				archived = node.ArchivedAt.UTC().Format(time.RFC3339)
			}
			fmt.Printf("  - %s (id: %s, archived: %s)\n", node.Label, node.ID, archived)
		}
		printLiveRemaining(result, *domainFlag, *includeLive)
		return
	}

	fmt.Printf("%d node(s) purged, %d edge(s) removed\n", len(result.Nodes), result.TotalEdges)
	printLiveRemaining(result, *domainFlag, *includeLive)
}

// printLiveRemaining tells the operator when a domain-scoped purge left live
// (non-archived) nodes untouched — otherwise "0 archived candidates" reads as
// "domain is empty" when it may still hold live nodes that were never
// archived. Silent when there's no domain filter, includeLive was used (there
// is nothing left to report), or the domain genuinely has no live nodes.
func printLiveRemaining(result db.PurgeResult, domain string, includeLive bool) {
	if domain == "" || includeLive || result.LiveRemaining == 0 {
		return
	}
	fmt.Printf("note: %d live node(s) still exist in domain %q — archive them first (forget), "+
		"then re-run purge, or use --include-live to remove them directly\n", result.LiveRemaining, domain)
}

func dispatch(req Request, h *tools.Handler, rec *stats.Recorder) (interface{}, *RPCError) {
	switch req.Method {
	case "initialize":
		// A new initialize marks the start of a fresh MCP client session. Flush
		// and reset the stats recorder so a long-lived process does not carry
		// one session's totals into the next.
		if rec != nil {
			if _, err := rec.FlushAndReset(); err != nil {
				log.Printf("[memoryweb] stats flush on initialize: %v", err)
			}
			// Stamp the session with an ID from the client if available.
			if id := extractClientSessionID(req.Params); id != "" {
				rec.SetSessionID(id)
			}
		}
		return handleInitialize(req.Params)
	case "tools/list":
		result, err := h.ListTools()
		if err != nil {
			return nil, &RPCError{Code: -32603, Message: err.Error()}
		}
		return result, nil
	case "tools/call":
		result, err := h.CallTool(req.Params)
		if err != nil {
			return nil, &RPCError{Code: -32603, Message: err.Error()}
		}
		// Record the call for stats if enabled.
		if rec != nil {
			if toolResult, ok := result.(*tools.ToolResult); ok {
				text := ""
				if len(toolResult.Content) > 0 {
					text = toolResult.Content[0].Text
				}
				var callReq struct {
					Name      string          `json:"name"`
					Arguments json.RawMessage `json:"arguments"`
				}
				if err := json.Unmarshal(req.Params, &callReq); err != nil {
					log.Printf("[memoryweb] stats: failed to parse tool call params: %v", err)
				}
				rec.Record(callReq.Name, callReq.Arguments, text, toolResult.IsError)
			}
		}
		return result, nil
	default:
		return nil, &RPCError{Code: -32601, Message: fmt.Sprintf("method not found: %s", req.Method)}
	}
}

func handleInitialize(params json.RawMessage) (interface{}, *RPCError) {
	return map[string]interface{}{
		"protocolVersion": "2024-11-05",
		"serverInfo": map[string]interface{}{
			"name":    "memoryweb",
			"version": Version,
		},
		"capabilities": map[string]interface{}{
			"tools": map[string]interface{}{},
		},
		"instructions": tools.Instructions,
	}, nil
}

// extractClientSessionID tries to extract a session identifier from the MCP
// initialize params. Claude Code may embed it in clientInfo.sessionId.
func extractClientSessionID(params json.RawMessage) string {
	var p struct {
		ClientInfo struct {
			SessionID string `json:"sessionId"`
		} `json:"clientInfo"`
	}
	if json.Unmarshal(params, &p) == nil && p.ClientInfo.SessionID != "" {
		return p.ClientInfo.SessionID
	}
	// Also check environment variable set by some MCP hosts.
	if id := os.Getenv("CLAUDE_SESSION_ID"); id != "" {
		return id
	}
	return ""
}

func writeError(enc *json.Encoder, id interface{}, code int, msg string) {
	enc.Encode(Response{
		JSONRPC: "2.0",
		ID:      id,
		Error:   &RPCError{Code: code, Message: msg},
	})
}
