package main

// Resumable, AgentGO-owned packet streaming. Each packet is a complete JSON
// array of absolute source lines tied to a source hash. The local model does
// not need to invent cursor coordinates or carry a growing transcript.
import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
)

func (a *App) phase6EnqueueFile(ctx context.Context, project, taskID, rel string) error {
	if !phase6AllowedPath(rel) || taskID == "" {
		return errors.New("invalid file or Worker task")
	}
	root, err := a.phase6Root(project, taskID)
	if err != nil {
		return err
	}
	_, hash, err := phase6ReadFile(root, rel)
	if err != nil {
		return err
	}
	db, err := a.phase6OpenKnowledge(project)
	if err != nil {
		return err
	}
	defer db.Close()
	_, err = db.ExecContext(ctx, `INSERT INTO investigation_queue(task_id,path,source_sha256,next_line,status,updated_at)
      VALUES(?,?,?,1,'queued',?) ON CONFLICT(task_id,path) DO UPDATE SET source_sha256=excluded.source_sha256,
      next_line=1,status='queued',updated_at=excluded.updated_at`, taskID, rel, hash, time.Now().UTC().Format(time.RFC3339))
	return err
}
func (a *App) phase6EnqueueProject(ctx context.Context, project, taskID string) (int, error) {
	root, err := a.phase6Root(project, taskID)
	if err != nil {
		return 0, err
	}
	db, err := a.phase6OpenKnowledge(project)
	if err != nil {
		return 0, err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	n := 0
	stamp := time.Now().UTC().Format(time.RFC3339)
	// Inventory by path first; read/hash one file at a time when its turn arrives.
	err = phase6WalkFiles(ctx, root, func(rel string, info os.FileInfo) error {
		n++
		_, err := tx.ExecContext(ctx, `INSERT INTO investigation_queue(task_id,path,source_sha256,next_line,status,updated_at)
          VALUES(?,?, '',1,'queued',?) ON CONFLICT(task_id,path) DO NOTHING`, taskID, rel, stamp)
		return err
	})
	if err != nil {
		return 0, err
	}
	return n, tx.Commit()
}
func (a *App) phase6NextQueuedPacket(ctx context.Context, project, taskID string, byteLimit int) (*phase6SourcePacket, bool, error) {
	db, err := a.phase6OpenKnowledge(project)
	if err != nil {
		return nil, false, err
	}
	defer db.Close()
	root, err := a.phase6Root(project, taskID)
	if err != nil {
		return nil, false, err
	}
	for skipped := 0; skipped < 50; skipped++ {
		var rel, sourceHash, status string
		var next int
		err = db.QueryRowContext(ctx, `SELECT path,source_sha256,next_line,status FROM investigation_queue
            WHERE task_id=? AND status IN ('queued','reading') ORDER BY path LIMIT 1`, taskID).Scan(&rel, &sourceHash, &next, &status)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, true, nil
		}
		if err != nil {
			return nil, false, err
		}
		_, currentHash, readErr := phase6ReadFile(root, rel)
		if readErr != nil {
			_, _ = db.ExecContext(ctx, "UPDATE investigation_queue SET status='failed',updated_at=? WHERE task_id=? AND path=?", time.Now().UTC().Format(time.RFC3339), taskID, rel)
			continue
		}
		if sourceHash != "" && !strings.EqualFold(sourceHash, currentHash) {
			next = 1
		} // restart changed source; don't mix versions
		packet, packetErr := phase6Packet(root, phase6ToolRequest{File: rel, StartLine: next, PacketBytes: byteLimit, SourceHash: currentHash})
		if packetErr != nil {
			_, _ = db.ExecContext(ctx, "UPDATE investigation_queue SET status='failed',updated_at=? WHERE task_id=? AND path=?", time.Now().UTC().Format(time.RFC3339), taskID, rel)
			continue
		}
		newStatus := "reading"
		if packet.Complete {
			newStatus = "complete"
		}
		_, err = db.ExecContext(ctx, "UPDATE investigation_queue SET source_sha256=?,next_line=?,status=?,updated_at=? WHERE task_id=? AND path=?", currentHash, packet.EndLine+1, newStatus, time.Now().UTC().Format(time.RFC3339), taskID, rel)
		if err != nil {
			return nil, false, err
		}
		return &packet, false, nil
	}
	return nil, false, fmt.Errorf("too many unreadable files in Worker queue; investigate excluded paths")
}
func (a *App) phase6QueuePending(ctx context.Context, project, taskID string) (int, error) {
	db, err := a.phase6OpenKnowledge(project)
	if err != nil {
		return 0, err
	}
	defer db.Close()
	var n int
	err = db.QueryRowContext(ctx, "SELECT COUNT(*) FROM investigation_queue WHERE task_id=? AND status IN ('queued','reading')", taskID).Scan(&n)
	return n, err
}

func (a *App) phase6QueueFailed(ctx context.Context, project, taskID string) (int, error) {
	db, err := a.phase6OpenKnowledge(project)
	if err != nil {
		return 0, err
	}
	defer db.Close()
	var n int
	err = db.QueryRowContext(ctx, "SELECT COUNT(*) FROM investigation_queue WHERE task_id=? AND status='failed'", taskID).Scan(&n)
	return n, err
}

// Combine several small source files into one transport turn when it saves
// inference overhead; keep the line numbers and hashes scoped to EACH file.
func (a *App) phase6NextQueuedBatch(ctx context.Context, project, taskID string, budget int) ([]phase6SourcePacket, bool, error) {
	if budget < 4096 || budget > phase6MaxPacketBytes {
		budget = phase6DefaultPacketBytes
	}
	result := []phase6SourcePacket{}
	used := 0
	for len(result) < 8 && budget-used >= 4096 {
		packet, done, err := a.phase6NextQueuedPacket(ctx, project, taskID, budget-used)
		if err != nil {
			return nil, false, err
		}
		if done {
			return result, true, nil
		}
		if packet == nil {
			return result, false, nil
		}
		result = append(result, *packet)
		used += 512 // packet metadata
		for _, line := range packet.Lines {
			used += len(line.Text) + 64
		}
		// A large source's continuing function should be examined before
		// switching to another file; keep one part of it per batch.
		if !packet.Complete {
			break
		}
	}
	return result, false, nil
}
