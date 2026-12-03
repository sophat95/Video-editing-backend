package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sophat95/Video-editing-backend/internal/storage"
)

type Service struct {
	DB    *pgxpool.Pool
	Store Store
	// Poll is how often a waiting long-poll re-checks the queue (tests shorten it).
	Poll time.Duration
}

type Device struct {
	ID           uuid.UUID  `json:"id"`
	Name         string     `json:"name"`
	Platform     string     `json:"platform"`
	AgentVersion string     `json:"agent_version"`
	LastSeenAt   *time.Time `json:"last_seen_at"`
	LastIP       *string    `json:"last_ip"`
	RevokedAt    *time.Time `json:"revoked_at"`
	CreatedAt    time.Time  `json:"created_at"`
	Online       bool       `json:"online"`
}

func (d *Device) setOnline(now time.Time) {
	d.Online = d.RevokedAt == nil && d.LastSeenAt != nil && now.Sub(*d.LastSeenAt) < OnlineWindow
}

func (s *Service) audit(ctx context.Context, q interface {
	Exec(context.Context, string, ...any) (pgconnTag, error)
}, device, job, user *uuid.UUID, kind, msg string, detail map[string]any) error {
	b, _ := json.Marshal(detail)
	if detail == nil {
		b = []byte("{}")
	}
	_, err := q.Exec(ctx, `INSERT INTO agent_audit (device_id, job_id, user_id, kind, message, detail) VALUES ($1,$2,$3,$4,$5,$6)`, device, job, user, kind, msg, b)
	return err
}

// CreatePairing gives the CEO a one-time code (10 min) to type into the agent.
func (s *Service) CreatePairing(ctx context.Context, userID uuid.UUID) (string, time.Time, error) {
	code, err := pairingCode()
	if err != nil {
		return "", time.Time{}, err
	}
	exp := time.Now().Add(PairingTTL)
	if _, err := s.DB.Exec(ctx, `INSERT INTO agent_pairings (code_hash, created_by, expires_at) VALUES ($1,$2,$3)`, hashSecret(code), userID, exp); err != nil {
		return "", time.Time{}, err
	}
	return code, exp, nil
}

type RegisterInput struct {
	PairingCode  string `json:"pairing_code"`
	Name         string `json:"name"`
	Platform     string `json:"platform"`
	AgentVersion string `json:"agent_version"`
}

// Register trades a valid pairing code for a device token, once. The token is shown only here.
func (s *Service) Register(ctx context.Context, in RegisterInput, ip string) (*Device, string, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" || len([]rune(name)) > 80 || len(in.Platform) > 40 || len(in.AgentVersion) > 40 {
		return nil, "", ErrBadInput
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return nil, "", err
	}
	defer tx.Rollback(ctx)
	var pid, by uuid.UUID
	err = tx.QueryRow(ctx, `UPDATE agent_pairings SET used_at = NOW() WHERE code_hash = $1 AND used_at IS NULL AND expires_at > NOW()
		RETURNING id, created_by`, hashSecret(normalizeCode(in.PairingCode))).Scan(&pid, &by)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "", ErrPairing
	}
	if err != nil {
		return nil, "", err
	}
	tok, err := randomToken()
	if err != nil {
		return nil, "", err
	}
	d := &Device{}
	err = tx.QueryRow(ctx, `INSERT INTO agent_devices (name, token_hash, platform, agent_version, paired_by, last_seen_at, last_ip)
		VALUES ($1,$2,$3,$4,$5,NOW(),$6) RETURNING id, name, platform, agent_version, last_seen_at, last_ip, revoked_at, created_at`,
		name, hashSecret(tok), in.Platform, in.AgentVersion, by, ip).Scan(&d.ID, &d.Name, &d.Platform, &d.AgentVersion, &d.LastSeenAt, &d.LastIP, &d.RevokedAt, &d.CreatedAt)
	if err != nil {
		return nil, "", err
	}
	if err := s.audit(ctx, txExec{tx}, &d.ID, nil, &by, "paired", "Ghép đôi máy dựng "+name, map[string]any{"ip": ip, "platform": in.Platform}); err != nil {
		return nil, "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, "", err
	}
	d.setOnline(time.Now())
	return d, tok, nil
}

// Authenticate resolves a device token and records the device as seen (online).
func (s *Service) Authenticate(ctx context.Context, token, ip string) (*Device, error) {
	if !strings.HasPrefix(token, TokenPrefix) || len(token) > 200 {
		return nil, ErrDeviceAuth
	}
	d := &Device{}
	err := s.DB.QueryRow(ctx, `UPDATE agent_devices SET last_seen_at = NOW(), last_ip = $2 WHERE token_hash = $1 AND revoked_at IS NULL
		RETURNING id, name, platform, agent_version, last_seen_at, last_ip, revoked_at, created_at`, hashSecret(token), ip).
		Scan(&d.ID, &d.Name, &d.Platform, &d.AgentVersion, &d.LastSeenAt, &d.LastIP, &d.RevokedAt, &d.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrDeviceAuth
	}
	if err != nil {
		return nil, err
	}
	d.setOnline(time.Now())
	return d, nil
}

type Job struct {
	ID          uuid.UUID       `json:"id"`
	Kind        string          `json:"kind"`
	Status      string          `json:"status"`
	ProjectCode *string         `json:"project_code"`
	FootagePath *string         `json:"footage_path"`
	Input       json.RawMessage `json:"input"`
	Result      json.RawMessage `json:"result"`
	Error       *string         `json:"error"`
	DeviceName  *string         `json:"device_name"`
	Attempts    int             `json:"attempts"`
	LeaseUntil  *time.Time      `json:"lease_until"`
	CreatedAt   time.Time       `json:"created_at"`
	StartedAt   *time.Time      `json:"started_at"`
	FinishedAt  *time.Time      `json:"finished_at"`
}

const jobCols = `j.id, j.kind, j.status, p.code, p.footage_path, j.input, j.result, j.error, d.name, j.attempts, j.lease_until, j.created_at, j.started_at, j.finished_at`
const jobFrom = ` FROM agent_jobs j LEFT JOIN projects p ON p.id = j.project_id LEFT JOIN agent_devices d ON d.id = j.taken_by`

func scanJob(row pgx.Row) (*Job, error) {
	j := &Job{}
	err := row.Scan(&j.ID, &j.Kind, &j.Status, &j.ProjectCode, &j.FootagePath, &j.Input, &j.Result, &j.Error, &j.DeviceName, &j.Attempts, &j.LeaseUntil,
		&j.CreatedAt, &j.StartedAt, &j.FinishedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrJobNotFound
	}
	return j, err
}

// claim takes the oldest queued job meant for this device (or any device). Expired leases are put back first.
func (s *Service) claim(ctx context.Context, d *Device) (*Job, error) {
	if _, err := s.DB.Exec(ctx, `UPDATE agent_jobs SET status = 'queued', lease_until = NULL WHERE status = 'running' AND lease_until < NOW()`); err != nil {
		return nil, err
	}
	var id uuid.UUID
	err := s.DB.QueryRow(ctx, `UPDATE agent_jobs SET status = 'running', taken_by = $1, attempts = attempts + 1, started_at = NOW(),
		lease_until = NOW() + make_interval(secs => $2)
		WHERE id = (SELECT id FROM agent_jobs WHERE status = 'queued' AND (device_id IS NULL OR device_id = $1) ORDER BY created_at LIMIT 1 FOR UPDATE SKIP LOCKED)
		RETURNING id`, d.ID, LeaseTTL.Seconds()).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return scanJob(s.DB.QueryRow(ctx, `SELECT `+jobCols+jobFrom+` WHERE j.id = $1`, id))
}

// Next long-polls for a job up to wait. nil = nothing to do (the agent asks again).
func (s *Service) Next(ctx context.Context, d *Device, wait time.Duration) (*Job, error) {
	if wait > MaxWait {
		wait = MaxWait
	}
	poll := s.Poll
	if poll <= 0 {
		poll = time.Second
	}
	deadline := time.Now().Add(wait)
	for {
		j, err := s.claim(ctx, d)
		if err != nil || j != nil || time.Now().After(deadline) {
			return j, err
		}
		select {
		case <-ctx.Done():
			return nil, nil
		case <-time.After(poll):
		}
		if _, err := s.DB.Exec(ctx, `UPDATE agent_devices SET last_seen_at = NOW() WHERE id = $1`, d.ID); err != nil {
			return nil, err
		}
	}
}

type ResultInput struct {
	Status string          `json:"status"` // done | failed | blocked
	Result json.RawMessage `json:"result"`
	Error  string          `json:"error"`
	// Blocked: the path the job asked to write and why the guard refused it (E6).
	BlockedPath string `json:"blocked_path"`
	Reason      string `json:"reason"`
}

// Finish records the outcome of a job this device holds. "blocked" writes an E6 audit line.
func (s *Service) Finish(ctx context.Context, d *Device, jobID uuid.UUID, in ResultInput) (*Job, error) {
	if in.Status != "done" && in.Status != "failed" && in.Status != "blocked" {
		return nil, ErrBadInput
	}
	if len(in.Result) == 0 {
		in.Result = json.RawMessage(`{}`)
	}
	if len(in.Result) > 64<<10 || len(in.Error) > 4000 || len(in.BlockedPath) > 1000 || len(in.Reason) > 500 || !json.Valid(in.Result) {
		return nil, ErrBadInput
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var errText *string
	if in.Error != "" {
		errText = &in.Error
	}
	tag, err := tx.Exec(ctx, `UPDATE agent_jobs SET status = $3, result = $4, error = $5, finished_at = NOW(), lease_until = NULL
		WHERE id = $1 AND taken_by = $2 AND status = 'running'`, jobID, d.ID, in.Status, in.Result, errText)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, ErrJobState
	}
	// A Skill job waiting for this agent job (Skill 03) goes back to the queue, whatever the outcome.
	if _, err := tx.Exec(ctx, `UPDATE jobs SET status = 'queued' WHERE status = 'waiting'
		AND id = (SELECT (input->>'resume_job_id')::uuid FROM agent_jobs WHERE id = $1 AND input ? 'resume_job_id')`, jobID); err != nil {
		return nil, err
	}
	if in.Status == "blocked" {
		msg := fmt.Sprintf("Chặn ghi (E6): %s", in.BlockedPath)
		if err := s.audit(ctx, txExec{tx}, &d.ID, &jobID, nil, "write_blocked", msg, map[string]any{"path": in.BlockedPath, "reason": in.Reason}); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return scanJob(s.DB.QueryRow(ctx, `SELECT `+jobCols+jobFrom+` WHERE j.id = $1`, jobID))
}

// Heartbeat extends the lease of a long job the device still works on.
func (s *Service) Heartbeat(ctx context.Context, d *Device, jobID uuid.UUID) error {
	tag, err := s.DB.Exec(ctx, `UPDATE agent_jobs SET lease_until = NOW() + make_interval(secs => $3) WHERE id = $1 AND taken_by = $2 AND status = 'running'`,
		jobID, d.ID, LeaseTTL.Seconds())
	if err == nil && tag.RowsAffected() == 0 {
		return ErrJobState
	}
	return err
}

// Download opens a stored file for a running job, only under projects/<the job's project code>/ (no "..").
func (s *Service) Download(ctx context.Context, d *Device, jobID uuid.UUID, key string) (io.ReadCloser, int64, error) {
	j, err := scanJob(s.DB.QueryRow(ctx, `SELECT `+jobCols+jobFrom+` WHERE j.id = $1 AND j.taken_by = $2 AND j.status = 'running'`, jobID, d.ID))
	if errors.Is(err, ErrJobNotFound) {
		return nil, 0, ErrJobState
	}
	if err != nil {
		return nil, 0, err
	}
	if j.ProjectCode == nil || len(key) > 500 || strings.Contains(key, "..") || !strings.HasPrefix(key, "projects/"+*j.ProjectCode+"/") {
		return nil, 0, ErrBadInput
	}
	body, size, err := s.Store.Open(ctx, key)
	if errors.Is(err, storage.ErrNoObject) {
		return nil, 0, ErrFileNotFound
	}
	if err != nil {
		return nil, 0, ErrStoreFailure
	}
	return body, size, nil
}

type UploadInput struct {
	Dir         string `json:"dir"` // 01_brief .. 05_delivery (project jobs only)
	FileName    string `json:"file_name"`
	SizeBytes   int64  `json:"size_bytes"`
	SHA256      string `json:"sha256"`
	ContentType string `json:"content_type"`
}

type UploadTicket struct {
	UploadID string   `json:"upload_id"`
	Key      string   `json:"key"`
	PartSize int64    `json:"part_size"`
	PartURLs []string `json:"part_urls"`
}

// StartUpload opens a multipart upload under the job's own prefix: projects/<code>/<dir>/ or agent-tests/<job>/.
func (s *Service) StartUpload(ctx context.Context, d *Device, jobID uuid.UUID, in UploadInput) (*UploadTicket, error) {
	in.SHA256 = strings.ToLower(strings.TrimSpace(in.SHA256))
	name := safeName(in.FileName)
	if name == "" || in.SizeBytes <= 0 || in.SizeBytes > MaxUpload || len(in.SHA256) != 64 {
		return nil, ErrBadInput
	}
	if _, err := hex.DecodeString(in.SHA256); err != nil {
		return nil, ErrBadInput
	}
	if in.ContentType == "" || len(in.ContentType) > 100 {
		in.ContentType = "application/octet-stream"
	}
	j, err := scanJob(s.DB.QueryRow(ctx, `SELECT `+jobCols+jobFrom+` WHERE j.id = $1 AND j.taken_by = $2 AND j.status = 'running'`, jobID, d.ID))
	if errors.Is(err, ErrJobNotFound) {
		return nil, ErrJobState
	}
	if err != nil {
		return nil, err
	}
	key := "agent-tests/" + jobID.String() + "/" + name
	if j.Kind == "scan_assets" || j.Kind == "package_product" { // Skill 07: files of the product being packaged
		var in struct {
			Slug string `json:"slug"`
		}
		_ = json.Unmarshal(j.Input, &in)
		if !studioSlug.MatchString(in.Slug) {
			return nil, ErrBadInput
		}
		key = "studio/" + in.Slug + "/" + name
	} else if j.ProjectCode != nil {
		if !validDir(in.Dir) {
			return nil, ErrBadInput
		}
		key = "projects/" + *j.ProjectCode + "/" + in.Dir + "/" + name
	}
	uploadID, err := s.Store.CreateMultipart(ctx, key, in.ContentType)
	if err != nil {
		return nil, ErrStoreFailure
	}
	parts := int32((in.SizeBytes + PartSize - 1) / PartSize)
	t := &UploadTicket{UploadID: "", Key: key, PartSize: PartSize}
	for n := int32(1); n <= parts; n++ {
		u, err := s.Store.PresignPart(ctx, key, uploadID, n)
		if err != nil {
			_ = s.Store.AbortMultipart(ctx, key, uploadID)
			return nil, ErrStoreFailure
		}
		t.PartURLs = append(t.PartURLs, u)
	}
	var id uuid.UUID
	err = s.DB.QueryRow(ctx, `INSERT INTO agent_uploads (job_id, s3_key, s3_upload_id, size_bytes, sha256, part_size) VALUES ($1,$2,$3,$4,$5,$6)
		ON CONFLICT (s3_key) DO UPDATE SET s3_upload_id = EXCLUDED.s3_upload_id, size_bytes = EXCLUDED.size_bytes, sha256 = EXCLUDED.sha256,
		status = 'pending', error = NULL, finished_at = NULL WHERE agent_uploads.job_id = EXCLUDED.job_id RETURNING id`,
		jobID, key, uploadID, in.SizeBytes, in.SHA256, int64(PartSize)).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		_ = s.Store.AbortMultipart(ctx, key, uploadID)
		return nil, ErrUploadState
	}
	if err != nil {
		return nil, err
	}
	t.UploadID = id.String()
	return t, nil
}

type CompleteInput struct {
	Parts []struct {
		Number int32  `json:"number"`
		ETag   string `json:"etag"`
	} `json:"parts"`
}

type Uploaded struct {
	Key       string `json:"key"`
	SizeBytes int64  `json:"size_bytes"`
	SHA256    string `json:"sha256"`
}

// CompleteUpload assembles the parts, then reads the object back and checks size + sha256 (D10-02).
func (s *Service) CompleteUpload(ctx context.Context, d *Device, jobID, uploadID uuid.UUID, in CompleteInput) (*Uploaded, error) {
	var key, s3ID, sha string
	var size int64
	err := s.DB.QueryRow(ctx, `SELECT u.s3_key, u.s3_upload_id, u.sha256, u.size_bytes FROM agent_uploads u JOIN agent_jobs j ON j.id = u.job_id
		WHERE u.id = $1 AND u.job_id = $2 AND j.taken_by = $3 AND j.status = 'running' AND u.status = 'pending'`, uploadID, jobID, d.ID).Scan(&key, &s3ID, &sha, &size)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrUploadState
	}
	if err != nil {
		return nil, err
	}
	want := int((size + PartSize - 1) / PartSize)
	if len(in.Parts) != want {
		return nil, ErrBadInput
	}
	parts := make([]storage.Part, len(in.Parts))
	for i, p := range in.Parts {
		if p.Number != int32(i+1) || p.ETag == "" || len(p.ETag) > 200 {
			return nil, ErrBadInput
		}
		parts[i] = storage.Part{Number: p.Number, ETag: p.ETag}
	}
	fail := func(msg string, e error) (*Uploaded, error) {
		_, _ = s.DB.Exec(ctx, `UPDATE agent_uploads SET status = 'failed', error = $2, finished_at = NOW() WHERE id = $1`, uploadID, msg)
		return nil, e
	}
	if err := s.Store.CompleteMultipart(ctx, key, s3ID, parts); err != nil {
		return fail("complete: "+err.Error(), ErrStoreFailure)
	}
	body, _, err := s.Store.Open(ctx, key)
	if err != nil {
		return fail("open: "+err.Error(), ErrStoreFailure)
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(body, MaxUpload+1))
	body.Close()
	if err != nil {
		return fail("read: "+err.Error(), ErrStoreFailure)
	}
	got := hex.EncodeToString(h.Sum(nil))
	if n != size || got != sha {
		_ = s.Store.Delete(ctx, key)
		return fail(fmt.Sprintf("sha256 %s, %d byte; khai báo %s, %d byte", got, n, sha, size), ErrShaMismatch)
	}
	if _, err := s.DB.Exec(ctx, `UPDATE agent_uploads SET status = 'done', finished_at = NOW() WHERE id = $1`, uploadID); err != nil {
		return nil, err
	}
	return &Uploaded{Key: key, SizeBytes: n, SHA256: got}, nil
}

// pgx.Tx and *pgxpool.Pool both satisfy this through txExec / poolExec.
type pgconnTag = interface{ RowsAffected() int64 }

type txExec struct{ tx pgx.Tx }

func (t txExec) Exec(ctx context.Context, sql string, args ...any) (pgconnTag, error) {
	return t.tx.Exec(ctx, sql, args...)
}

type poolExec struct{ p *pgxpool.Pool }

func (p poolExec) Exec(ctx context.Context, sql string, args ...any) (pgconnTag, error) {
	return p.p.Exec(ctx, sql, args...)
}
