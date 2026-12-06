# STORY-014: orient(topic=X) without domain runs workspace-wide semantic search

**Type:** feature

## Goal

When orient is called with a topic but no domain and no domains array, instead of returning an error (STORY-010 Option A), run a workspace-wide semantic search for the topic across all domains and return a relevant section unscoped to any single domain.

This requires Ollama embeddings to be running. When embeddings are unavailable, fall back to the STORY-010 error ("topic requires a domain — pass domain=X or call domains() first") so behaviour degrades gracefully.

Option A (STORY-010) ships first as the safe baseline. This story replaces the error with the cross-domain relevant section once embeddings are confirmed available.

Refs: tools/orient.go orientCrossDomain (~line 62), orientWithTopic (~line 167), summariseDomain (~line 441).

## Acceptance criteria

- [ ] AC-STORY-014-5c538f4d: orient(topic=X) with no domain and no domains array returns {mode: "cross_domain_topic", relevant: [...], results_truncated: bool, server_version: "..."} — not a tool error
- [ ] AC-STORY-014-d49b479a: Each entry in relevant is a lean node entry that includes a domain field so callers know which domain to pass for a follow-up orient(domain=X) or search
- [ ] AC-STORY-014-a84ee57c: results_truncated: true when matching results exceed the cap; false otherwise
- [ ] AC-STORY-014-65bd700a: orient(topic=X) with no matches returns {mode: "cross_domain_topic", relevant: [], results_truncated: false} — not an error
- [ ] AC-STORY-014-55db2e09: orient() with no topic and no domain still returns the unchanged cross-domain snapshot (mode: "cross_domain_snapshot") — existing behaviour not affected
- [ ] AC-STORY-014-44f6a24a: orient(topic=X, domain=Y) still returns the full domain-scoped orient with relevant section — existing behaviour not affected
- [ ] AC-STORY-014-d916097a: orient(topic=X, domains=[...]) still applies per-domain topic weighting — existing behaviour not affected
- [ ] AC-STORY-014-2befd37c: TestOrient_TopicWithoutDomain_ReturnsError is removed (the behaviour it guards is superseded by this story); its removal is recorded in removedTools or a test-removal comment so the intent is clear
- [ ] AC-STORY-014-827f6eef: TestOrient_TopicWithoutDomain_ReturnsCrossDomainRelevant passes: nodes in multiple domains with a shared keyword return a relevant section whose entries span more than one domain and each entry carries a domain field
- [ ] AC-STORY-014-2de9648c: TestOrient_TopicWithoutDomain_EmptyRelevant passes: no nodes match the topic → relevant=[], results_truncated=false
- [ ] AC-STORY-014-4e91d2fb: TestOrient_TopicWithoutDomain_ResultsTruncated passes: more nodes match than the cap → results_truncated=true
- [ ] AC-STORY-014-2ce7b430: orient tool description updated to document the cross-domain topic path and state that each relevant entry includes domain
- [ ] AC-STORY-014-e69adb16: docs/memoryweb-skill.md Last verified line matches the release tag
- [ ] AC-STORY-014-2eeb485d: go test ./... is green
