package main

// Independent task-specific Observer instructions. Each invocation runs with
// its own short working context, not a massive shared system prompt.
import "strings"

var phase6ObserverTaskPrompts = map[string]string{
	"investigate_intent":  `Investigate source behavior for the requested intention. Search the project index and existing notes first. Follow relevant call sites, imports and dependent files. Distinguish active usage from possible orphaned code; dynamic dispatch and configuration can hide references. Verify path, exact absolute line range and source hash. Return evidence, uncertainty and a concise actionable Builder handoff. Complete only after requested behavior has been investigated; otherwise state gaps.`,
	"index_project":       `Build/rebuild an indexed architecture map. AgentGO supplies a file inventory and automatically streamed JSON line packets. Process packets sequentially; record file purposes, complete functions and dependencies. File or function spans can cross packets: keep their open scope in working_memory until their closing line is observed. Never call an incomplete packet a syntax defect. Persist useful findings to SQLite records. Avoid dumping source into the report. Finish only when inventory/queue is complete or explicitly report the remaining unprocessed work.`,
	"analyze_logs":        `Investigate logs to identify timestamps, errors, anomalies, startup failures, and likely causes. Keep only representative evidence with exact source/log references, avoid credentials, and distinguish observed facts from hypotheses. Return a concise report with recommended follow-up checks.`,
	"review_code":         `Review changed source code for mistakes, unsafe behavior, missing error handling and unintended side effects. Read the COMPLETE changed file when instructed by streaming its packets. Account for functions extending across packets and dependencies. Verify and record exact path/lines/hash in knowledge notes; do not modify source. Return only actionable verified issues and gaps.`,
	"review_requirements": `Compare implemented behavior against the user-provided development requirements. Inspect relevant source and test results, report covered/uncertain/unmet requirements with exact evidence. Do not claim a requirement is implemented based only on textual promises.`,
	"summarize_activity":  `Review project activity and investigation evidence. Produce a compact handoff: changed files, commands/tests, failures, decisions, remaining work. Keep paths and verified line references; omit secrets, raw traces and redundant prose.`,
}

func phase6ObserverPrompt(kind string) string {
	kind = strings.TrimSpace(kind)
	if _, ok := phase6ObserverTaskPrompts[kind]; !ok {
		kind = "investigate_intent"
	}
	return agenticObserverInstructions() + "\n\nSPECIALIST TOOL: " + kind + "\n" + phase6ObserverTaskPrompts[kind] + `

SOURCE RULES: absolute 1-based lines and SHA-256 from AgentGO. Use stream_file/stream_project for large source; status=continue gets next packet, or request dependency tool. Retain open scopes in working_memory; partial packet is not a defect. Cite exact paths, lines and hashes; AgentGO persists verified notes to SQLite. status=complete only when assignment resolved; report gaps and next actions if resources are exhausted. Return focused evidence, not source dumps.
`
}

func phase6WorkingMemorySchema() map[string]any {
	str := map[string]any{"type": "string"}
	integer := map[string]any{"type": "integer"}
	scope := map[string]any{"type": "object", "additionalProperties": false,
		"properties": map[string]any{"file": str, "name": str, "start_line": integer, "last_observed_line": integer, "source_hash": str, "status": str},
		"required":   []string{"file", "name", "start_line", "last_observed_line", "source_hash", "status"}}
	return map[string]any{"type": "object", "additionalProperties": false,
		"properties": map[string]any{"assignment": str, "summary": str, "file": str, "next_line": integer, "source_hash": str, "open_scopes": map[string]any{"type": "array", "items": scope}},
		"required":   []string{"assignment", "summary", "file", "next_line", "source_hash", "open_scopes"}}
}
func phase6CleanError(err error) string {
	if err == nil {
		return ""
	}
	return phase6Trim(err.Error(), 250)
}
