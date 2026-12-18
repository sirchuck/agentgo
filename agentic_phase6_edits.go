package main

// Phase 6: Builder-only source edits. Review/preview and application use the
// same precondition validation, and edits are committed only to the staged
// Agentic workspace. Canonical projectwork still requires user merge.
import (
	"context"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

var phase6EditMu sync.Mutex

type phase6LineEdit struct {
	File             string   `json:"file"`
	StartLine        int      `json:"start_line"`
	EndLine          int      `json:"end_line"` // inclusive; insertion: end_line == start_line-1
	SourceHash       string   `json:"source_hash"`
	ExpectedLines    []string `json:"expected_lines"`
	ReplacementLines []string `json:"replacement_lines"`
}
type phase6EditResult struct {
	File      string `json:"file"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
	OldHash   string `json:"old_hash"`
	NewHash   string `json:"new_hash"`
	Applied   bool   `json:"applied"`
	Diff      string `json:"diff"`
	Message   string `json:"message"`
}

func phase6LineEditSchema() map[string]any {
	str := map[string]any{"type": "string"}
	intVal := map[string]any{"type": "integer"}
	lines := map[string]any{"type": "array", "items": str}
	return map[string]any{"type": "object", "additionalProperties": false,
		"properties": map[string]any{"file": str, "start_line": intVal, "end_line": intVal, "source_hash": str, "expected_lines": lines, "replacement_lines": lines},
		"required":   []string{"file", "start_line", "end_line", "source_hash", "expected_lines", "replacement_lines"}}
}
func phase6LineEditEmpty(e phase6LineEdit) bool {
	return e.File == "" && e.StartLine == 0 && e.EndLine == 0 && e.SourceHash == "" && len(e.ExpectedLines) == 0 && len(e.ReplacementLines) == 0
}
func phase6LineEditValidateRaw(edit phase6LineEdit, orig []string, hash string) error {
	if !phase6AllowedPath(edit.File) {
		return errors.New("invalid or excluded source path")
	}
	if len(edit.SourceHash) != 64 || !strings.EqualFold(edit.SourceHash, hash) {
		return errors.New("source hash mismatch; read current source before editing")
	}
	if edit.StartLine < 1 || edit.StartLine > len(orig)+1 || edit.EndLine < edit.StartLine-1 || edit.EndLine > len(orig) {
		return errors.New("edit line range is outside the file")
	}
	count := edit.EndLine - edit.StartLine + 1
	if count != len(edit.ExpectedLines) {
		return errors.New("expected_lines must enumerate exactly the lines to be replaced")
	}
	for i, expected := range edit.ExpectedLines {
		if strings.ContainsAny(expected, "\r\n") || expected != orig[edit.StartLine-1+i] {
			return fmt.Errorf("original source does not match at line %d", edit.StartLine+i)
		}
	}
	if len(edit.ReplacementLines) > 2500 {
		return errors.New("too many replacement lines; split into smaller edits")
	}
	n := 0
	for _, line := range edit.ReplacementLines {
		if strings.ContainsAny(line, "\r\n") {
			return errors.New("replacement_lines must contain one source line each, without newline characters")
		}
		n += len(line)
		if n > 200<<10 {
			return errors.New("replacement exceeds 200KB; split into smaller edits")
		}
	}
	return nil
}
func phase6EditDiff(edit phase6LineEdit) string {
	var b strings.Builder
	fmt.Fprintf(&b, "--- %s (expected lines %d-%d)\n+++ %s\n", edit.File, edit.StartLine, edit.EndLine, edit.File)
	for i, line := range edit.ExpectedLines {
		fmt.Fprintf(&b, "- %d | %s\n", edit.StartLine+i, line)
	}
	for i, line := range edit.ReplacementLines {
		fmt.Fprintf(&b, "+ %d | %s\n", edit.StartLine+i, line)
	}
	out := b.String()
	if len(out) > 26000 {
		return out[:26000] + "\n...preview truncated; source edit still requires verification..."
	}
	return out
}
func (a *App) phase6ExecuteEdit(ctx context.Context, project, taskID string, edit phase6LineEdit, apply bool) (phase6EditResult, error) {
	if taskID == "" {
		return phase6EditResult{}, errors.New("Builder source edits require a staged Agentic task")
	}
	if ctx.Err() != nil {
		return phase6EditResult{}, ctx.Err()
	}
	phase6EditMu.Lock()
	defer phase6EditMu.Unlock()
	root, err := a.phase6Root(project, taskID)
	if err != nil {
		return phase6EditResult{}, err
	}
	target, info, err := phase6SecureFile(root, edit.File)
	if err != nil {
		return phase6EditResult{}, err
	}
	data, err := os.ReadFile(target)
	if err != nil {
		return phase6EditResult{}, err
	}
	rows, ending, err := phase6SourceLines(data)
	if err != nil {
		return phase6EditResult{}, err
	}
	if ending == "mixed" {
		return phase6EditResult{}, errors.New("mixed line endings; an exact line edit would normalize unrelated lines")
	}
	hash := phase6FileHash(data)
	if err = phase6LineEditValidateRaw(edit, rows, hash); err != nil {
		return phase6EditResult{}, err
	}
	next := make([]string, 0, len(rows)-len(edit.ExpectedLines)+len(edit.ReplacementLines))
	next = append(next, rows[:edit.StartLine-1]...)
	next = append(next, edit.ReplacementLines...)
	next = append(next, rows[edit.EndLine:]...)
	sep := "\n"
	if ending == "CRLF" {
		sep = "\r\n"
	}
	rebuilt := strings.Join(next, sep)
	if len(next) > 0 && strings.HasSuffix(string(data), "\n") {
		rebuilt += sep
	}
	newHash := phase6FileHash([]byte(rebuilt))
	res := phase6EditResult{File: edit.File, StartLine: edit.StartLine, EndLine: edit.EndLine, OldHash: hash, NewHash: newHash, Applied: false, Diff: phase6EditDiff(edit), Message: "Preview only. Source remains unchanged."}
	if !apply {
		return res, nil
	}
	if err = atomicWriteFile(target, []byte(rebuilt), info.Mode().Perm()); err != nil {
		return res, err
	}
	if err = ctx.Err(); err != nil {
		return res, fmt.Errorf("file updated but task was cancelled before knowledge sync: %w", err)
	}
	if err = a.phase6MarkFileChanged(ctx, project, taskID, edit.File); err != nil {
		return res, fmt.Errorf("file updated but knowledge update failed: %w", err)
	}
	res.Applied = true
	res.Message = "Builder edit applied to staged workspace; knowledge marked stale pending Observer review."
	return res, nil
}
func (a *App) phase6ValidateChangedSource(ctx context.Context, project, taskID, rel string) (string, error) {
	root, err := a.phase6Root(project, taskID)
	if err != nil {
		return "", err
	}
	data, hash, err := phase6ReadFile(root, rel)
	if err != nil {
		return "", err
	}
	if strings.EqualFold(filepath.Ext(rel), ".go") {
		if _, err = parser.ParseFile(token.NewFileSet(), rel, data, parser.AllErrors); err != nil {
			return "", fmt.Errorf("Go syntax check failed: %w", err)
		}
		return "Go syntax valid; hash " + hash + " (not a build/test result)", nil
	}
	return "Source remains readable, hash " + hash + ". Use an authorized project build/test to validate behavior.", nil
}
func (a *App) phase6GetStagedDiff(project, taskID, rel string) (string, error) {
	if taskID == "" {
		return "", errors.New("staged Agentic task required")
	}
	stage, err := a.phase6Root(project, taskID)
	if err != nil {
		return "", err
	}
	canonical, err := a.projectWorkRoot(project)
	if err != nil {
		return "", err
	}
	current, newHash, err := phase6ReadFile(stage, rel)
	if err != nil {
		return "", err
	}
	original, oldHash, err := phase6ReadFile(canonical, rel)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Sprintf("NEW FILE %s\nCurrent hash: %s\n%d bytes", rel, newHash, len(current)), nil
	}
	if err != nil {
		return "", err
	}
	if oldHash == newHash {
		return "Staged source matches canonical source: " + rel, nil
	}
	before, _, _ := phase6SourceLines(original)
	after, _, _ := phase6SourceLines(current)
	// Show a bounded exact changed region, not merely hash/line counts.
	// The shared prefix/suffix avoids dumping megabytes of unchanged source.
	prefix := 0
	for prefix < len(before) && prefix < len(after) && before[prefix] == after[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(before)-prefix && suffix < len(after)-prefix && before[len(before)-1-suffix] == after[len(after)-1-suffix] {
		suffix++
	}
	oldEnd, newEnd := len(before)-suffix, len(after)-suffix
	var b strings.Builder
	fmt.Fprintf(&b, "STAGED DIFF %s\nCanonical hash: %s (%d lines)\nStaged hash: %s (%d lines)\n", rel, oldHash, len(before), newHash, len(after))
	fmt.Fprintf(&b, "Changed canonical lines %d-%d; staged lines %d-%d.\n", prefix+1, oldEnd, prefix+1, newEnd)
	const maxLines = 120
	const maxBytes = 26000
	count := 0
	for i := prefix; i < oldEnd && count < maxLines && b.Len() < maxBytes; i++ {
		fmt.Fprintf(&b, "- %d | %s\n", i+1, before[i])
		count++
	}
	for i := prefix; i < newEnd && count < maxLines && b.Len() < maxBytes; i++ {
		fmt.Fprintf(&b, "+ %d | %s\n", i+1, after[i])
		count++
	}
	if count < (oldEnd-prefix)+(newEnd-prefix) {
		b.WriteString("... diff truncated; use read_lines for exact context ...\n")
	}
	return b.String(), nil
}
