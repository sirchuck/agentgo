package main

// Phase 6: deterministic, read-only source navigation. All source references
// are assigned by AgentGO, are 1-based/inclusive, and are bound to a SHA-256.
// No line numbers are ever spliced into the source text itself.
import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

const (
	phase6MaxFileSize        int64 = 64 << 20
	phase6DefaultPacketBytes       = 32 << 10
	phase6MaxPacketBytes           = 64 << 10
	phase6MaxSearchResults         = 100
	phase6MaxFilesPerPage          = 250
)

type phase6SourceLine struct {
	Number int    `json:"line"`
	Text   string `json:"text"`
}
type phase6SourcePacket struct {
	File              string             `json:"file"`
	SHA256            string             `json:"sha256"`
	TotalLines        int                `json:"total_lines"`
	StartLine         int                `json:"start_line"`
	EndLine           int                `json:"end_line"`
	RequestedEnd      int                `json:"requested_end"`
	Complete          bool               `json:"complete"`
	ContinuationToken string             `json:"continuation_token,omitempty"`
	LineEnding        string             `json:"line_ending"` // LF, CRLF, or mixed
	Lines             []phase6SourceLine `json:"lines"`
}
type phase6SearchCursor struct {
	File  string `json:"file"`
	Line  int    `json:"line"`
	Query string `json:"query"`
	Mode  string `json:"mode"`
}
type phase6SourceCursor struct {
	File     string `json:"file"`
	SHA256   string `json:"sha256"`
	NextLine int    `json:"next_line"`
	EndLine  int    `json:"end_line"`
}
type phase6FileInfo struct {
	Path string `json:"path"`
	Size int64  `json:"size_bytes"`
	// Hash is calculated when a file is read, not for every file in a huge tree.
}
type phase6SearchHit struct {
	File       string `json:"file"`
	Line       int    `json:"line"`
	Text       string `json:"text"`
	SHA256     string `json:"sha256"`
	Confidence string `json:"confidence,omitempty"`
}
type phase6ToolRequest struct {
	Action      string `json:"action"`
	File        string `json:"file"`
	Query       string `json:"query"`
	StartLine   int    `json:"start_line"`
	EndLine     int    `json:"end_line"`
	Limit       int    `json:"limit"`
	PacketBytes int    `json:"packet_bytes"`
	Cursor      string `json:"cursor"`
	SourceHash  string `json:"source_hash"`
}
type phase6ToolResponse struct {
	Action            string              `json:"action"`
	Packet            *phase6SourcePacket `json:"packet,omitempty"`
	Files             []phase6FileInfo    `json:"files,omitempty"`
	Hits              []phase6SearchHit   `json:"hits,omitempty"`
	Notes             []phase6Finding     `json:"notes,omitempty"`
	Complete          bool                `json:"complete"`
	ContinuationToken string              `json:"continuation_token,omitempty"`
	Message           string              `json:"message,omitempty"`
}

func phase6AllowedPath(rel string) bool {
	if rel == "" || rel == "." || rel == ".." || filepath.IsAbs(rel) || strings.Contains(rel, "\\") || strings.Contains(rel, ":") || strings.ContainsRune(rel, '\x00') {
		return false
	}
	clean := filepath.ToSlash(filepath.Clean(rel))
	if clean != rel || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, "/") {
		return false
	}
	for _, part := range strings.Split(strings.ToLower(clean), "/") {
		switch part {
		case ".git", ".svn", ".hg", ".ssh", ".aws", ".azure", ".kube", ".terraform", "node_modules", "vendor", "__pycache__", ".venv", "venv", "target", "dist", "credentials", "secrets", "private", ".npmrc", ".pypirc", ".netrc", ".env", "id_rsa", "id_ed25519", "authorized_keys", "known_hosts":
			return false
		}
		if strings.HasPrefix(part, ".env.") || strings.HasPrefix(part, "credentials.") || strings.HasPrefix(part, "secret.") || strings.HasPrefix(part, "secrets.") || strings.HasPrefix(part, "service-account") || strings.HasPrefix(part, "service_account") || strings.HasPrefix(part, "id_rsa") || strings.HasPrefix(part, "id_ed25519") || strings.Contains(part, "private_key") || strings.Contains(part, "api_key") || strings.Contains(part, "apikey") || strings.HasSuffix(part, ".pem") || strings.HasSuffix(part, ".key") || strings.HasSuffix(part, ".p12") || strings.HasSuffix(part, ".pfx") || strings.HasSuffix(part, ".db") || strings.HasSuffix(part, ".sqlite") || strings.HasSuffix(part, ".sqlite3") {
			return false
		}
	}
	return true
}
func phase6SourceLines(data []byte) ([]string, string, error) {
	if !utf8.Valid(data) || detectAgenticWorkspaceBinary(data) {
		return nil, "", errors.New("binary or invalid UTF-8 source")
	}
	if len(data) == 0 {
		return []string{}, "LF", nil
	}
	s := string(data)
	crlf := strings.Count(s, "\r\n")
	lf := strings.Count(s, "\n")
	ending := "LF"
	if crlf != 0 && crlf == lf {
		ending = "CRLF"
	} else if crlf > 0 {
		ending = "mixed"
	}
	arr := strings.Split(s, "\n")
	if strings.HasSuffix(s, "\n") {
		arr = arr[:len(arr)-1]
	}
	for i := range arr {
		arr[i] = strings.TrimSuffix(arr[i], "\r")
	}
	return arr, ending, nil
}
func phase6FileHash(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}
func phase6EncodeCursor(v any) string {
	b, _ := json.Marshal(v)
	return base64.RawURLEncoding.EncodeToString(b)
}
func phase6DecodeCursor(s string, dst any) error {
	if len(s) > 4096 || s == "" {
		return errors.New("invalid continuation token")
	}
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return errors.New("invalid continuation token")
	}
	return json.Unmarshal(b, dst)
}
func (a *App) phase6Root(project, taskID string) (string, error) {
	if taskID != "" {
		if !validAgenticWorkspaceSessionID(taskID) {
			return "", errors.New("invalid task ID")
		}
		task, stage, err := a.loadAgenticWorkspaceTask(project, taskID)
		if err != nil {
			return "", err
		}
		if task.SessionID != taskID {
			return "", errors.New("task mismatch")
		}
		return stage, nil
	}
	return a.projectWorkRoot(project)
}
func phase6SecureFile(root, rel string) (string, os.FileInfo, error) {
	if !phase6AllowedPath(rel) {
		return "", nil, errors.New("source path denied")
	}
	path, err := safeJoin(root, filepath.FromSlash(rel))
	if err != nil {
		return "", nil, err
	}
	baseReal, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", nil, err
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", nil, err
	}
	relative, err := filepath.Rel(baseReal, real)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(os.PathSeparator)) || filepath.IsAbs(relative) {
		return "", nil, errors.New("source escapes project")
	}
	fi, err := os.Stat(real)
	if err != nil {
		return "", nil, err
	}
	if !fi.Mode().IsRegular() || fi.Size() > phase6MaxFileSize {
		return "", nil, errors.New("not a regular text file or source exceeds 64 MiB")
	}
	return real, fi, nil
}
func phase6ReadFile(root, rel string) ([]byte, string, error) {
	path, _, err := phase6SecureFile(root, rel)
	if err != nil {
		return nil, "", err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, "", err
	}
	if _, _, err = phase6SourceLines(data); err != nil {
		return nil, "", err
	}
	return data, phase6FileHash(data), nil
}
func phase6Packet(root string, req phase6ToolRequest) (phase6SourcePacket, error) {
	if req.Cursor != "" {
		var cursor phase6SourceCursor
		if err := phase6DecodeCursor(req.Cursor, &cursor); err != nil {
			return phase6SourcePacket{}, err
		}
		req.File = cursor.File
		req.SourceHash = cursor.SHA256
		req.StartLine = cursor.NextLine
		req.EndLine = cursor.EndLine
	}
	data, hash, err := phase6ReadFile(root, req.File)
	if err != nil {
		return phase6SourcePacket{}, err
	}
	if req.SourceHash != "" && !strings.EqualFold(hash, req.SourceHash) {
		return phase6SourcePacket{}, errors.New("source changed since packet was requested; restart investigation")
	}
	lines, ending, err := phase6SourceLines(data)
	if err != nil {
		return phase6SourcePacket{}, err
	}
	if len(lines) == 0 {
		return phase6SourcePacket{File: req.File, SHA256: hash, TotalLines: 0, Complete: true, LineEnding: ending, Lines: []phase6SourceLine{}}, nil
	}
	start := req.StartLine
	if start == 0 {
		start = 1
	}
	end := req.EndLine
	if end == 0 {
		end = len(lines)
	}
	if start < 1 || end < start || start > len(lines) {
		return phase6SourcePacket{}, errors.New("invalid source line range")
	}
	if end > len(lines) {
		end = len(lines)
	}
	bytesBudget := req.PacketBytes
	if bytesBudget == 0 {
		bytesBudget = phase6DefaultPacketBytes
	}
	if bytesBudget < 4096 {
		bytesBudget = 4096
	}
	if bytesBudget > phase6MaxPacketBytes {
		bytesBudget = phase6MaxPacketBytes
	}
	out := phase6SourcePacket{File: req.File, SHA256: hash, TotalLines: len(lines), StartLine: start, RequestedEnd: end, LineEnding: ending, Lines: []phase6SourceLine{}}
	used := 0
	for i := start; i <= end; i++ {
		// Budget includes JSON line/number overhead. Never split or silently truncate a source line.
		cost := len(lines[i-1]) + 64
		if used+cost > bytesBudget {
			if len(out.Lines) == 0 {
				return phase6SourcePacket{}, fmt.Errorf("source line %d exceeds safe packet size; request a larger packet or inspect file manually", i)
			}
			break
		}
		out.Lines = append(out.Lines, phase6SourceLine{Number: i, Text: lines[i-1]})
		used += cost
		out.EndLine = i
	}
	out.Complete = out.EndLine == end
	if !out.Complete {
		out.ContinuationToken = phase6EncodeCursor(phase6SourceCursor{File: req.File, SHA256: hash, NextLine: out.EndLine + 1, EndLine: end})
	}
	return out, nil
}
func phase6WalkFiles(ctx context.Context, root string, fn func(string, os.FileInfo) error) error {
	return filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if info.IsDir() {
			if rel != "." && !phase6AllowedPath(rel) {
				return filepath.SkipDir
			}
			return nil
		}
		if !phase6AllowedPath(rel) || !info.Mode().IsRegular() || info.Size() > phase6MaxFileSize {
			return nil
		}
		return fn(rel, info)
	})
}
func phase6FilePage(ctx context.Context, root string, limit int, cursor string) (phase6ToolResponse, error) {
	if limit < 1 || limit > phase6MaxFilesPerPage {
		limit = 100
	}
	// Stable relative path order for deterministic page boundaries; only names and sizes reside in RAM.
	out := []phase6FileInfo{}
	err := phase6WalkFiles(ctx, root, func(rel string, info os.FileInfo) error {
		if rel > cursor {
			out = append(out, phase6FileInfo{Path: rel, Size: info.Size()})
		}
		return nil
	})
	if err != nil {
		return phase6ToolResponse{}, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	more := len(out) > limit
	if more {
		out = out[:limit]
	}
	resp := phase6ToolResponse{Action: "list_files", Files: out, Complete: !more}
	if more {
		resp.ContinuationToken = out[len(out)-1].Path
	}
	return resp, nil
}
func phase6Search(ctx context.Context, root, query, mode string, limit int, cursor string) (phase6ToolResponse, error) {
	if limit < 1 || limit > phase6MaxSearchResults {
		limit = 40
	}
	if len(query) < 1 || len(query) > 256 {
		return phase6ToolResponse{}, errors.New("search query must be 1 to 256 characters")
	}
	var from phase6SearchCursor
	if cursor != "" {
		if err := phase6DecodeCursor(cursor, &from); err != nil {
			return phase6ToolResponse{}, err
		}
		if from.Query != query || from.Mode != mode || from.Line < 1 || !phase6AllowedPath(from.File) {
			return phase6ToolResponse{}, errors.New("search cursor does not match this query and source mode")
		}
	}
	q := strings.ToLower(query)
	var symbolPattern *regexp.Regexp
	if mode == "find_definition" || mode == "find_references" {
		if matched, _ := regexp.MatchString(`^[\pL_][\pL\pN_]*$`, query); !matched {
			return phase6ToolResponse{}, errors.New("symbol must be an identifier")
		}
		rx := `\b` + regexp.QuoteMeta(query) + `\b`
		if mode == "find_definition" {
			rx = `(?i)(?:\bfunc\s+(?:\([^)]*\)\s*)?|\bfunction\s+|\bdef\s+|\bclass\s+|\btype\s+|\b(?:const|let|var)\s+)` + regexp.QuoteMeta(query) + `\b`
		}
		var err error
		symbolPattern, err = regexp.Compile(rx)
		if err != nil {
			return phase6ToolResponse{}, err
		}
	}
	// filepath.Walk traverses in lexicographic order. Keep only limit+1 hits,
	// not the entire result set of a multi-gigabyte project in memory.
	hits := make([]phase6SearchHit, 0, limit+1)
	stop := errors.New("search result page full")
	err := phase6WalkFiles(ctx, root, func(rel string, info os.FileInfo) error {
		if from.File != "" && rel < from.File {
			return nil
		}
		path, _, secureErr := phase6SecureFile(root, rel)
		if secureErr != nil {
			return nil
		}
		file, openErr := os.Open(path)
		if openErr != nil {
			return nil
		}
		h := sha256.New()
		data, readErr := io.ReadAll(io.TeeReader(io.LimitReader(file, phase6MaxFileSize+1), h))
		file.Close()
		if readErr != nil || len(data) > int(phase6MaxFileSize) || !utf8.Valid(data) || detectAgenticWorkspaceBinary(data) {
			return nil
		}
		rows, _, splitErr := phase6SourceLines(data)
		if splitErr != nil {
			return nil
		}
		hash := hex.EncodeToString(h.Sum(nil))
		for i, line := range rows {
			lineNo := i + 1
			if rel == from.File && lineNo <= from.Line {
				continue
			}
			match := strings.Contains(strings.ToLower(line), q)
			if symbolPattern != nil {
				match = symbolPattern.MatchString(line)
			}
			if !match {
				continue
			}
			if len(line) > 380 {
				line = line[:380]
			}
			confidence := "text_match"
			if mode == "find_definition" {
				confidence = "heuristic_definition_not_semantically_verified"
			}
			if mode == "find_references" {
				confidence = "heuristic_reference_not_semantically_verified"
			}
			hits = append(hits, phase6SearchHit{File: rel, Line: lineNo, Text: line, SHA256: hash, Confidence: confidence})
			if len(hits) > limit {
				return stop
			}
		}
		return nil
	})
	if err != nil && !errors.Is(err, stop) {
		return phase6ToolResponse{}, err
	}
	more := len(hits) > limit
	if more {
		hits = hits[:limit]
	}
	response := phase6ToolResponse{Action: mode, Hits: hits, Complete: !more}
	if more {
		last := hits[len(hits)-1]
		response.ContinuationToken = phase6EncodeCursor(phase6SearchCursor{File: last.File, Line: last.Line, Query: query, Mode: mode})
	}
	return response, nil
}
func (a *App) phase6RunSourceTool(ctx context.Context, project, taskID string, req phase6ToolRequest) (phase6ToolResponse, error) {
	root, err := a.phase6Root(project, taskID)
	if err != nil {
		return phase6ToolResponse{}, err
	}
	switch req.Action {
	case "read_file", "read_lines", "read_chunk":
		if req.Action == "read_file" {
			req.StartLine = 1
			req.EndLine = 0
		}
		packet, err := phase6Packet(root, req)
		if err != nil {
			return phase6ToolResponse{}, err
		}
		return phase6ToolResponse{Action: req.Action, Packet: &packet, Complete: packet.Complete, ContinuationToken: packet.ContinuationToken}, nil
	case "list_files":
		return phase6FilePage(ctx, root, req.Limit, req.Cursor)
	case "search_files", "find_definition", "find_references":
		return phase6Search(ctx, root, req.Query, req.Action, req.Limit, req.Cursor)
	case "search_notes":
		notes, err := a.phase6SearchNotes(ctx, project, req.Query, req.Limit)
		if err != nil {
			return phase6ToolResponse{}, err
		}
		return phase6ToolResponse{Action: req.Action, Notes: notes, Complete: true}, nil
	default:
		return phase6ToolResponse{}, fmt.Errorf("unknown source tool %q", req.Action)
	}
}

// Provider-independent strict shape for Agentic Builder source tools.
func phase6SourceToolJSONSchema() map[string]any {
	str := map[string]any{"type": "string"}
	integer := map[string]any{"type": "integer"}
	return map[string]any{"type": "object", "additionalProperties": false,
		"properties": map[string]any{"action": str, "file": str, "query": str, "start_line": integer, "end_line": integer, "limit": integer, "packet_bytes": integer, "cursor": str, "source_hash": str},
		"required":   []string{"action", "file", "query", "start_line", "end_line", "limit", "packet_bytes", "cursor", "source_hash"}}
}
func phase6SourceToolEmpty(t phase6ToolRequest) bool {
	return t.Action == "" && t.File == "" && t.Query == "" && t.StartLine == 0 && t.EndLine == 0 && t.Cursor == "" && t.SourceHash == ""
}
