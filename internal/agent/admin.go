package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Devices lists paired editing PCs with online = polled within the last 90 s (D10-01, D10-04).
func (s *Service) Devices(ctx context.Context) ([]Device, error) {
	rows, err := s.DB.Query(ctx, `SELECT id, name, platform, agent_version, last_seen_at, last_ip, revoked_at, created_at FROM agent_devices ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	now := time.Now()
	out := []Device{}
	for rows.Next() {
		var d Device
		if err := rows.Scan(&d.ID, &d.Name, &d.Platform, &d.AgentVersion, &d.LastSeenAt, &d.LastIP, &d.RevokedAt, &d.CreatedAt); err != nil {
			return nil, err
		}
		d.setOnline(now)
		out = append(out, d)
	}
	return out, rows.Err()
}

// Revoke kills a device token at once: its next call answers 401 (D10-01). Jobs it held go back to the queue.
func (s *Service) Revoke(ctx context.Context, id, userID uuid.UUID) (*Device, error) {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var name string
	err = tx.QueryRow(ctx, `UPDATE agent_devices SET revoked_at = NOW(), revoked_by = $2 WHERE id = $1 AND revoked_at IS NULL RETURNING name`, id, userID).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrDevice
	}
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `UPDATE agent_jobs SET status = 'queued', lease_until = NULL WHERE taken_by = $1 AND status = 'running'`, id); err != nil {
		return nil, err
	}
	if err := s.audit(ctx, txExec{tx}, &id, nil, &userID, "revoked", "Thu hồi máy dựng "+name, nil); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	d := &Device{}
	err = s.DB.QueryRow(ctx, `SELECT id, name, platform, agent_version, last_seen_at, last_ip, revoked_at, created_at FROM agent_devices WHERE id = $1`, id).
		Scan(&d.ID, &d.Name, &d.Platform, &d.AgentVersion, &d.LastSeenAt, &d.LastIP, &d.RevokedAt, &d.CreatedAt)
	return d, err
}

type NewJob struct {
	Kind      string          `json:"kind"`
	ProjectID *uuid.UUID      `json:"project_id"`
	DeviceID  *uuid.UUID      `json:"device_id"`
	Input     json.RawMessage `json:"input"`
}

// CreateJob queues a job. Until Skills 03-06 arrive (waves 11-14) the kinds are infrastructure checks:
// test_upload {size_mb} (D10-02), write_file {path, content} inside a project (D10-03), project_init (01_..05_ tree).
func (s *Service) CreateJob(ctx context.Context, in NewJob, userID uuid.UUID) (*Job, error) {
	if len(in.Input) == 0 {
		in.Input = json.RawMessage(`{}`)
	}
	var m map[string]any
	if json.Unmarshal(in.Input, &m) != nil || len(in.Input) > 16<<10 {
		return nil, ErrBadInput
	}
	switch in.Kind {
	case "test_upload":
		mb, ok := m["size_mb"].(float64)
		if !ok || mb < 1 || mb > 200 {
			return nil, ErrBadInput
		}
	case "write_file":
		p, ok := m["path"].(string)
		c, _ := m["content"].(string)
		if !ok || strings.TrimSpace(p) == "" || len(p) > 500 || len(c) > 10000 || in.ProjectID == nil {
			return nil, ErrBadInput
		}
	case "project_init":
		if in.ProjectID == nil {
			return nil, ErrBadInput
		}
	case "analyze_reference", "gather_assets", "build_project", "qc_master", "scan_assets", "package_product": // queued by Skills 03-08, not by hand
		return nil, ErrBadInput
	case "index_library": // M8.1: rescan the 4TB library on the editing PC (library roots are set on the PC)
		if in.ProjectID != nil {
			return nil, ErrBadInput
		}
	default:
		return nil, ErrBadInput
	}
	if in.ProjectID != nil {
		var ok bool
		if err := s.DB.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM projects WHERE id = $1)`, *in.ProjectID).Scan(&ok); err != nil {
			return nil, err
		}
		if !ok {
			return nil, ErrProject
		}
	}
	var id uuid.UUID
	err := s.DB.QueryRow(ctx, `INSERT INTO agent_jobs (kind, project_id, device_id, input, created_by) VALUES ($1,$2,$3,$4,$5) RETURNING id`,
		in.Kind, in.ProjectID, in.DeviceID, in.Input, userID).Scan(&id)
	if err != nil {
		return nil, err
	}
	return scanJob(s.DB.QueryRow(ctx, `SELECT `+jobCols+jobFrom+` WHERE j.id = $1`, id))
}

func (s *Service) Jobs(ctx context.Context) ([]Job, error) {
	rows, err := s.DB.Query(ctx, `SELECT `+jobCols+jobFrom+` ORDER BY j.created_at DESC LIMIT 50`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Job{}
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *j)
	}
	return out, rows.Err()
}

func (s *Service) Job(ctx context.Context, id uuid.UUID) (*Job, error) {
	return scanJob(s.DB.QueryRow(ctx, `SELECT `+jobCols+jobFrom+` WHERE j.id = $1`, id))
}

type AuditRow struct {
	ID         int64           `json:"id"`
	DeviceName *string         `json:"device_name"`
	JobID      *uuid.UUID      `json:"job_id"`
	UserEmail  *string         `json:"user_email"`
	Kind       string          `json:"kind"`
	Message    string          `json:"message"`
	Detail     json.RawMessage `json:"detail"`
	CreatedAt  time.Time       `json:"created_at"`
}

func (s *Service) Audit(ctx context.Context) ([]AuditRow, error) {
	rows, err := s.DB.Query(ctx, `SELECT a.id, d.name, a.job_id, u.email, a.kind, a.message, a.detail, a.created_at FROM agent_audit a
		LEFT JOIN agent_devices d ON d.id = a.device_id LEFT JOIN users u ON u.id = a.user_id ORDER BY a.created_at DESC LIMIT 100`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[AuditRow])
}
