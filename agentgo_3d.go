package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
)

// Versioned, renderer-independent project files. Keep this contract in sync with ag3-model.mjs.
const ag3Prompt = `AGENTGO 3D STUDIO (format v1, RFC 8259 JSON; no executable code)
Use normal authorized Work Mode file operations, with complete JSON contents in the file content field. Only create/edit files as requested. Never encode ordinary geometric primitives as dense meshes.
.ag3: {"version":1,"name":"Part","units":"mm","objects":[{"id":"obj_001","name":"Support","type":"box","position":[0,500,0],"rotation":[0,0,0],"size":[40,1000,40],"color":"#aabbcc"}]}
Right-handed XYZ: X width, Y up/height, Z depth; all distances mm, rotations degrees in XYZ Euler order. Positions and rotations are local to the containing group. Primitives centered at their local origin except points/profiles which use explicit coordinates. Stable unique string IDs per file; descriptive names may change. Optional opacity 0..1, optional named ports [{"id":"foot","name":"Foot","position":[0,0,0]}]. Keep IDs and unknown metadata when editing.
Object types: box size:[x,y,z]; cylinder radius,height (Y axis); tube radius,innerRadius,height (straight hollow Y-axis tube); sphere radius; line/polyline points:[[x,y,z],...] (line strip); polygon points:[[x,y],...] (filled planar XY profile at z=0); extrusion points:[[x,y],...], holes:[[[x,y],...],...], depth (centered along Z; simple non-self-intersecting profiles, holes entirely inside); mesh vertices:[[x,y,z],...], faces:[[i,j,k],...] (zero-based triangles); group children:[object,...]. Use positive dimensions, finite numbers, hex RGB colors. Use optional pointIds/vertexIds (unique strings parallel to points/vertices) and holePointIds (one ID array per hole) for stable point references. IDs must be unique within each object; optional pointNames maps point IDs to descriptive labels. Preserve IDs when coordinates move; only add/remove corresponding IDs when topology changes. No need to repeat the first polygon point at the end.
.aga: {"version":1,"name":"Assembly","units":"mm","instances":[{"id":"wall_001","name":"Wall 1","file":"parts/FrostWall.ag3","position":[0,0,0],"rotation":[0,90,0]}]}. References are projectwork-root-relative paths to .ag3 or .aga files, no URLs or traversal. Reuse shared definitions; instance transforms do not edit the referenced file. Avoid cyclic references. Optional ports remain descriptive. Each object/group or instance may own one optional joint: {"type":"hinge","name":"Fold","axis":[1,0,0],"pivot":[0,900,0],"min":-180,"max":0} or {"type":"slider","axis":[0,1,0],"min":0,"max":500}. Axis is nonzero, normalized internally, and pivot/axis use the object's rest-local frame; min < max and include zero (rest); hinge angles in degrees, slider travel in mm. Joint applies to the whole object/group/instance; no automatic constraint solver.
.agr: {"version":1,"name":"Fold","units":"mm","target":"FrostTent.aga","duration":5,"loop":false,"tracks":[{"id":"fold_001","target":["wall_001","upper_panel"],"channel":"joint","interpolation":"linear","keyframes":[{"time":0,"value":0},{"time":5,"value":-180}]}]}. Target is one saved .ag3 or .aga file. Track target is an ID array: assembly instance IDs from root inward (including nested assemblies), ending in an instance ID or an AG3 object ID (globally unique within that AG3, even inside groups). For standalone AG3 use [objectID]. Each track uses absolute parent-local position XYZ mm, absolute local XYZ Euler rotation degrees, or a scalar joint offset relative to the saved rest pose. Do not combine joint and direct transform tracks for the same target or duplicate a channel. Keyframes strictly increasing, 0..duration seconds; interpolation linear (default, component-wise Euler) or step; hold first/last values outside their keyframe range. Joint values within min/max. Playback does not edit referenced designs. Limits: 500 tracks, 2000 keyframes each, 10000 total. Max duration 86400 s. Phase 4 supports editing, preview and saving designs/animations and user-initiated mesh export (STL, OBJ, PLY, GLB/glTF). STL/OBJ/PLY export static geometry; GLB/glTF can include AGR motion. Keep AG3/AGA/AGR as editable sources. No skinning, collision detection, automatic constraints, native CAD solids or engineering validation.`

func ag3Extension(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".ag3", ".aga", ".agr":
		return true
	}
	return false
}
func ag3Requested(req workModeRequest, included []string) bool {
	if req.ThreeDMode {
		return true
	}
	for _, p := range included {
		if ag3Extension(p) {
			return true
		}
	}
	for _, a := range req.TemporaryAttachments {
		if ag3Extension(a.Name) && (strings.EqualFold(strings.TrimSpace(a.Kind), "text") || strings.EqualFold(strings.TrimSpace(a.Kind), "log")) {
			return true
		}
	}
	return false
}
func appendAG3Prompt(instructions string, req workModeRequest, included []string) string {
	if ag3Requested(req, included) && !strings.Contains(instructions, ag3Prompt) {
		return strings.TrimSpace(instructions) + "\n\n" + ag3Prompt
	}
	return instructions
}

const ag3MaxBytes = 4 << 20

var ag3SaveMu sync.Mutex

func ag3Path(name string) (string, error) {
	if name == "" || strings.TrimSpace(name) != name || strings.ContainsAny(name, "\\:\x00") || strings.HasPrefix(name, "/") || path.Clean(name) != name || !ag3Extension(name) {
		return "", errors.New("Expected a projectwork-relative .ag3, .aga or .agr file path")
	}
	if strings.EqualFold(strings.Split(name, "/")[0], "tmp-work") {
		return "", errors.New("Merge staged files into projectwork before using 3D Studio")
	}
	for _, part := range strings.Split(name, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".") || strings.TrimSpace(part) != part || strings.ContainsAny(part, `<>"|?*`) {
			return "", errors.New("Hidden and traversal paths are not supported")
		}
	}
	return name, nil
}
func ag3Hash(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
func ag3Read(root, rel string) ([]byte, error) {
	p, e := ag3Path(rel)
	if e != nil {
		return nil, e
	}
	full, e := safeJoin(root, p)
	if e != nil {
		return nil, e
	}
	if e = rejectSymlinkPath(root, full); e != nil {
		return nil, e
	}
	info, e := os.Stat(full)
	if e != nil {
		return nil, e
	}
	if !info.Mode().IsRegular() || info.Size() > ag3MaxBytes {
		return nil, errors.New("3D file must be a regular file of at most 4 MiB")
	}
	b, e := readFileUnderRoot(root, full)
	if len(b) > ag3MaxBytes {
		return nil, errors.New("3D file too large")
	}
	return b, e
}
func ag3CheckDocument(rel string, b []byte) error {
	if len(b) > ag3MaxBytes {
		return errors.New("3D file exceeds 4 MiB")
	}
	var doc struct {
		Version   int             `json:"version"`
		Name      string          `json:"name"`
		Units     string          `json:"units"`
		Objects   json.RawMessage `json:"objects"`
		Instances json.RawMessage `json:"instances"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		return err
	}
	if doc.Version != 1 || doc.Units != "mm" || strings.TrimSpace(doc.Name) == "" {
		return errors.New("3D files require version 1, name and mm units")
	}
	var items []map[string]json.RawMessage
	var raw json.RawMessage
	switch strings.ToLower(path.Ext(rel)) {
	case ".ag3":
		raw = doc.Objects
	case ".aga":
		raw = doc.Instances
	case ".agr":
		return ag3CheckAnimation(b)
	default:
		return errors.New("Unsupported 3D file extension")
	}
	if len(raw) == 0 || raw[0] != '[' || json.Unmarshal(raw, &items) != nil || len(items) > 2000 {
		return errors.New("Expected an objects or instances array (maximum 2000 entries)")
	}
	return nil
}
func (a *App) handleAG3Files(w http.ResponseWriter, r *http.Request) {
	if !a.requireActiveSessionMatch(w, r) {
		return
	}
	project, root, err := a.activeProjectWorkRoot()
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	if r.Method == http.MethodGet {
		if r.URL.Query().Get("project") != project {
			http.Error(w, "Project changed; reopen 3D Studio", 409)
			return
		}
		rel := r.URL.Query().Get("path")
		if rel == "" {
			files, err := workModeListRelFilesUnderRoot(root)
			if err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
			out := []string{}
			for _, p := range files {
				if _, e := ag3Path(p); e == nil {
					out = append(out, p)
				}
			}
			writeJSON(w, 200, map[string]any{"files": out})
			return
		}
		b, err := ag3Read(root, rel)
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		writeJSON(w, 200, map[string]any{"path": rel, "content": string(b), "hash": ag3Hash(b)})
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	var req struct {
		Project string `json:"project"`
		Path    string `json:"path"`
		Content string `json:"content"`
		Hash    string `json:"hash"`
	}
	if err = json.NewDecoder(http.MaxBytesReader(w, r.Body, ag3MaxBytes*6)).Decode(&req); err != nil {
		http.Error(w, "Invalid 3D save request", 400)
		return
	}
	if req.Project != project {
		http.Error(w, "Project changed; reopen 3D Studio", 409)
		return
	}
	rel, err := ag3Path(req.Path)
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	b := []byte(req.Content)
	if err = ag3CheckDocument(rel, b); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	ag3SaveMu.Lock()
	defer ag3SaveMu.Unlock()
	a.mu.RLock()
	busy := len(a.activeCancels) > 0
	a.mu.RUnlock()
	if busy || a.isWorkModeTmpWorkWriteLocked(project) || a.persistentAgenticProject() != "" {
		http.Error(w, "Wait for active AI work to finish before saving a 3D file", 409)
		return
	}
	if a.activeProject() != project {
		http.Error(w, "Project changed; reopen 3D Studio", 409)
		return
	}
	full, err := safeJoin(root, rel)
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	old, err := ag3Read(root, rel)
	if err == nil {
		if req.Hash == "" || req.Hash != ag3Hash(old) {
			http.Error(w, "File exists or changed since opening. Reopen it before saving, or save under a new name.", 409)
			return
		}
	} else if !errors.Is(err, os.ErrNotExist) || req.Hash != "" {
		http.Error(w, "Cannot replace missing or unreadable file; reopen it first", 409)
		return
	}
	if err = atomicWriteFileUnderRoot(root, full, b, 0644); err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	workRel := path.Join("projects", project, "projectwork", rel)
	a.invalidateDeadDropStatusCache(project)
	a.noteProjectworkMutation(workRel, "saved")
	a.logf("system", "info", "3D Studio saved %s", workRel)
	writeJSON(w, 200, map[string]any{"path": rel, "hash": ag3Hash(b)})
}

// The complete renderer and exporters are bundled with r526. The legacy endpoint
// remains a local status check for cached clients; it never downloads code.
const ag3ThreeVersion = "r180"

var ag3ThreeFiles = []string{"three.module.min.js", "three.core.min.js", "OrbitControls.js", "STLExporter.js", "OBJExporter.js", "PLYExporter.js", "GLTFExporter.js", "LICENSE"}

func ag3ThreeReady() bool {
	for _, n := range ag3ThreeFiles {
		i, e := os.Stat(filepath.Join("assets", "ag3-three", n))
		if e != nil || !i.Mode().IsRegular() || i.Size() == 0 {
			return false
		}
	}
	return true
}
func (a *App) handleAG3Install(w http.ResponseWriter, r *http.Request) {
	if !a.requireActiveSessionMatch(w, r) {
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	ready := ag3ThreeReady()
	if r.Method == http.MethodPost && !ready {
		http.Error(w, "Bundled Three.js files are missing; reapply the r526 patch.", 503)
		return
	}
	writeJSON(w, 200, map[string]any{"ready": ready, "version": ag3ThreeVersion, "bundled": true})
}
