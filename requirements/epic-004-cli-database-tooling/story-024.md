# STORY-024: Embedding model check: a longer-named model with the same prefix must not count as installed

**Type:** bug

## Goal

The v1.67.5 tag message says the false-positive model match is fixed. It was not. Found in the v1.67.5–v1.67.7 release check.

- `doctor` (main.go) used `strings.HasPrefix(name, model)` over the names from `GET /api/tags`. With model `snowflake-arctic-embed` and only `snowflake-arctic-embed-large:latest` installed, doctor reported `ok, ready`, and every embedding call then failed.
- `setup` used `strings.Contains(ollama list output, model)`, so it skipped the pull in the same state.
- `tools/tools_test.go` used the same `HasPrefix` pattern in its Ollama-availability helper.

Fix: one helper, `db.OllamaModelInstalled(names, model)`, used by doctor, setup and the tools test helper. Rule: compare after tag normalisation. A model reference with no tag means `name:latest`, which is how Ollama itself resolves it. The tag is the part after a colon in the final path segment, so a registry `host:port/` is not read as a tag.

This is slightly stricter than the handover's proposed rule ("no tag matches any `model:` prefix"). A bare name does not match `name:335m` only, because Ollama would not serve that model for the bare name either. `setup` now reuses `ollamaModelNames` (HTTP) instead of parsing `ollama list`, so both commands see the same list.

## Acceptance criteria

- [x] AC-STORY-024-f4d1f01f: doctor reports fail with the "not found — run: ollama pull" message when only a longer-named model is installed
- [x] AC-STORY-024-075f39db: doctor still reports ok for name:latest and for an exact name:tag
- [x] AC-STORY-024-2a1e6758: setup pulls the model when only a longer-named model is installed, and does not pull when name:latest is installed
- [x] AC-STORY-024-80ba9273: No strings.Contains or bare strings.HasPrefix model match remains in main.go or tools/tools_test.go
- [x] AC-STORY-024-271d01a2: Table test for the helper covers the five handover cases plus bare-name vs non-latest tag, untagged installed name, several names, namespaced model, empty list
- [x] AC-STORY-024-df2fa3d1: go test ./... green

## Notes

<!-- 2026-12-07 -->
Release notes must say plainly that this corrects the v1.67.5 model-name claim. Tests: db TestOllamaModelInstalled; main TestRunDoctor_OnlyLongerNamedModelInstalled_FailsModelCheck, TestRunDoctor_LatestTagInstalled_PassesModelCheck, TestSetupOllama_OnlyLongerNamedModelInstalled_PullsModel, TestSetupOllama_ModelInstalled_DoesNotPull (fake `ollama` binary on PATH records pulls). Recorded by hand: backlog-mcp tools were not available in this session.
