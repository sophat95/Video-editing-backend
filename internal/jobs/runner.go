// Package jobs runs queued Skill jobs from the outbox table. Before running, it re-checks inside the
// job transaction that the project is still at the stage the job belongs to (BR-09, E2).
package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sophat95/Video-editing-backend/internal/assets"
	"github.com/sophat95/Video-editing-backend/internal/build"
	"github.com/sophat95/Video-editing-backend/internal/delivery"
	"github.com/sophat95/Video-editing-backend/internal/direction"
	"github.com/sophat95/Video-editing-backend/internal/gate"
	"github.com/sophat95/Video-editing-backend/internal/pricing"
	"github.com/sophat95/Video-editing-backend/internal/project"
	"github.com/sophat95/Video-editing-backend/internal/skills"
)

type Runner struct {
	DB  *pgxpool.Pool
	Log *slog.Logger
	Run func(kind string, in skills.Input) (skills.Report, []skills.Usage, error)
	// DBSkills are real Skills that read and write inside the job transaction (Skill 02 from wave 5).
	// A kind missing here runs the fake Skill. nil = the default set (DefaultDBSkills).
	DBSkills map[string]DBSkill
}

// DBSkill returns the Gate report payload; it must carry the common report fields (question, sections,
// option_count, suspicious) so the decision code and the web treat it like any report.
type DBSkill func(ctx context.Context, tx pgx.Tx, projectID uuid.UUID, in skills.Input) (any, []skills.Usage, error)

func DefaultDBSkills() map[string]DBSkill { return DBSkills("auto", 9) }

// DBSkills: skill03Mode (AGENT_SOURCE, Skills 03-06) "agent" (production: always wait for the editing PC) or "auto" (use it when one is paired).
func DBSkills(skill03Mode string, visionFrames int) map[string]DBSkill {
	return map[string]DBSkill{"skill_02": pricing.Skill{}.Run, "skill_03": direction.Skill{Mode: skill03Mode, MaxFrames: visionFrames}.Run,
		"skill_04": assets.Skill{Mode: skill03Mode}.Run, "skill_05": build.Skill{Mode: skill03Mode}.Run,
		"skill_06": delivery.Skill{Mode: skill03Mode}.Run}
}

// RunOnce processes at most one queued job. It returns false when the queue is empty.
func (r Runner) RunOnce(ctx context.Context) (bool, error) {
	run := r.Run
	if run == nil {
		run = skills.Run
	}
	tx, err := r.DB.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	var jobID, projectID uuid.UUID
	var kind string
	var attempt int
	var payload []byte
	err = tx.QueryRow(ctx, `SELECT id, project_id, kind, attempt, payload FROM jobs WHERE status = 'queued'
		ORDER BY created_at FOR UPDATE SKIP LOCKED LIMIT 1`).Scan(&jobID, &projectID, &kind, &attempt, &payload)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// clock_timestamp, not NOW(): NOW() is the transaction start, so every mark in this tx would be equal.
	if _, err := tx.Exec(ctx, `UPDATE jobs SET started_at = clock_timestamp() WHERE id = $1`, jobID); err != nil {
		return false, err
	}
	if err := r.process(ctx, tx, run, jobID, projectID, kind, attempt, payload); err != nil {
		_ = tx.Rollback(ctx)
		if ctx.Err() != nil {
			return false, err
		}
		return true, r.fail(ctx, jobID, projectID, kind, err)
	}
	return true, nil
}

// fail marks a job whose transaction broke (DB error, panic) as failed, so one bad job cannot block the
// queue head forever. It runs outside the rolled-back transaction.
func (r Runner) fail(ctx context.Context, jobID, projectID uuid.UUID, kind string, cause error) error {
	r.Log.Error("job failed", "job_id", jobID, "kind", kind, "error", cause)
	tag, err := r.DB.Exec(ctx, `UPDATE jobs SET status = 'failed', error = $2, finished_at = clock_timestamp() WHERE id = $1 AND status = 'queued'`, jobID, cause.Error())
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	msg := fmt.Sprintf("Lỗi hệ thống khi chạy %s. Bước này dừng, kết quả trước đó được giữ nguyên.", kind)
	return project.LogEvent(ctx, r.DB, projectID, "job_error", "worker", msg, map[string]any{"job_id": jobID, "kind": kind, "error": cause.Error()})
}

func (r Runner) process(ctx context.Context, tx pgx.Tx, run func(string, skills.Input) (skills.Report, []skills.Usage, error),
	jobID, projectID uuid.UUID, kind string, attempt int, payload []byte) error {
	var in skills.Input
	var status gate.Status
	var specs []byte
	var budget *float64
	var pkg, dir *string
	var footage, ref *string
	if err := tx.QueryRow(ctx, `SELECT code, client, niche, job, budget_usd::float8, status, package, direction, client_specs, footage_path, reference_path
		FROM projects WHERE id = $1 FOR UPDATE`, projectID).Scan(&in.Code, &in.Client, &in.Niche, &in.Job, &budget, &status, &pkg, &dir, &specs, &footage, &ref); err != nil {
		return err
	}
	if footage != nil {
		in.FootagePath = *footage
	}
	if ref != nil {
		in.ReferencePath = *ref
	}
	in.JobID, in.Payload = jobID, payload
	if !gate.JobAllowed(kind, status) {
		if _, err := tx.Exec(ctx, `UPDATE jobs SET status = 'rejected', error = $2, finished_at = clock_timestamp() WHERE id = $1`, jobID,
			fmt.Sprintf("project is %s", status)); err != nil {
			return err
		}
		msg := fmt.Sprintf("Chặn %s: dự án đang %s, Gate trước chưa duyệt (E2).", kind, gate.Labels[status])
		if err := project.LogEvent(ctx, tx, projectID, "job_rejected", "worker", msg, map[string]any{"job_id": jobID, "kind": kind}); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	if budget != nil {
		in.BudgetUSD = *budget
	}
	if pkg != nil {
		in.Package = *pkg
	}
	if dir != nil {
		in.Direction = *dir
	}
	in.Attempt = attempt
	in.Specs = map[string]string{}
	_ = json.Unmarshal(specs, &in.Specs)
	var p struct {
		ChangeNote string `json:"change_note"`
	}
	_ = json.Unmarshal(payload, &p)
	in.ChangeNote = p.ChangeNote

	dbSkills := r.DBSkills
	if dbSkills == nil {
		dbSkills = DefaultDBSkills()
	}
	var rep any
	var usage []skills.Usage
	var runErr error
	if f, ok := dbSkills[kind]; ok {
		rep, usage, runErr = safeDBRun(ctx, f, tx, projectID, in)
	} else {
		rep, usage, runErr = safeRun(run, kind, in)
	}
	for _, u := range usage {
		if _, err := tx.Exec(ctx, `INSERT INTO ai_usage (project_id, job_id, provider, model, step, tokens_in, tokens_out, cost_usd) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
			projectID, jobID, u.Provider, u.Model, u.Step, u.TokensIn, u.TokensOut, u.CostUSD); err != nil {
			return err
		}
	}
	var wait *skills.Wait
	if errors.As(runErr, &wait) { // the Skill continues later (agent / AI step); nothing is presented yet
		if _, err := tx.Exec(ctx, `UPDATE jobs SET status = $2 WHERE id = $1`, jobID, wait.Status); err != nil {
			return err
		}
		if wait.Msg != "" {
			if err := project.LogEvent(ctx, tx, projectID, "waiting", "worker", wait.Msg, map[string]any{"job_id": jobID, "kind": kind}); err != nil {
				return err
			}
		}
		return tx.Commit(ctx)
	}
	var stepErr *skills.StepError
	if errors.As(runErr, &stepErr) { // not the AI: say what went wrong, the CEO fixes it and retries
		if _, err := tx.Exec(ctx, `UPDATE jobs SET status = 'failed', error = $2, finished_at = clock_timestamp() WHERE id = $1`, jobID, stepErr.Msg); err != nil {
			return err
		}
		if err := project.LogEvent(ctx, tx, projectID, "skill_error", "worker", stepErr.Msg, map[string]any{"job_id": jobID, "kind": kind}); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	if runErr != nil { // E7: stop this step, keep earlier results, log it
		if _, err := tx.Exec(ctx, `UPDATE jobs SET status = 'failed', error = $2, finished_at = clock_timestamp() WHERE id = $1`, jobID, runErr.Error()); err != nil {
			return err
		}
		msg := fmt.Sprintf("Lỗi API AI khi chạy %s (E7). Bước này dừng, kết quả trước đó được giữ nguyên.", kind)
		if err := project.LogEvent(ctx, tx, projectID, "ai_error", "worker", msg, map[string]any{"job_id": jobID, "kind": kind, "error": runErr.Error()}); err != nil {
			return err
		}
		r.Log.Warn("skill failed", "job_id", jobID, "project_code", in.Code, "kind", kind, "error", runErr)
		return tx.Commit(ctx)
	}
	g, next := gate.ReportGate(kind, status)
	body, _ := json.Marshal(rep)
	if _, err := tx.Exec(ctx, `INSERT INTO gate_reports (project_id, gate, attempt, payload) VALUES ($1,$2,$3,$4)`, projectID, g, attempt, body); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE projects SET status = $2, updated_at = NOW() WHERE id = $1`, projectID, string(next)); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE jobs SET status = 'done', started_at = COALESCE(started_at, clock_timestamp()), finished_at = clock_timestamp() WHERE id = $1`, jobID); err != nil {
		return err
	}
	msg := fmt.Sprintf("%s xong. Trình Gate %d (lần %d) và dừng chờ CEO.", kind, g, attempt)
	if err := project.LogEvent(ctx, tx, projectID, "report", "worker", msg, map[string]any{"job_id": jobID, "gate": g, "attempt": attempt}); err != nil {
		return err
	}
	var flag struct {
		Suspicious string `json:"suspicious"`
	}
	_ = json.Unmarshal(body, &flag)
	if flag.Suspicious != "" {
		if err := project.LogEvent(ctx, tx, projectID, "blocked", "worker", "Chặn lệnh nằm trong nội dung đọc được (E1): "+flag.Suspicious, map[string]any{"job_id": jobID}); err != nil {
			return err
		}
	}
	r.Log.Info("skill done", "job_id", jobID, "project_code", in.Code, "kind", kind, "gate", g, "attempt", attempt)
	return tx.Commit(ctx)
}

// safeRun turns a panicking Skill into an ordinary Skill error (E7) instead of crashing the worker.
func safeRun(run func(string, skills.Input) (skills.Report, []skills.Usage, error), kind string, in skills.Input) (rep skills.Report, u []skills.Usage, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("skill panic: %v", p)
		}
	}()
	return run(kind, in)
}

func safeDBRun(ctx context.Context, f DBSkill, tx pgx.Tx, projectID uuid.UUID, in skills.Input) (rep any, u []skills.Usage, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("skill panic: %v", p)
		}
	}()
	// A savepoint keeps a failed Skill's partial writes out, while the E7 bookkeeping still commits.
	sp, err := tx.Begin(ctx)
	if err != nil {
		return nil, nil, err
	}
	rep, u, err = f(ctx, sp, projectID, in)
	var wait *skills.Wait
	if errors.As(err, &wait) { // a waiting Skill keeps what it wrote (e.g. the agent job it queued)
		if cerr := sp.Commit(ctx); cerr != nil {
			return nil, u, cerr
		}
		return nil, u, err
	}
	if err != nil {
		_ = sp.Rollback(ctx)
		return nil, u, err
	}
	return rep, u, sp.Commit(ctx)
}

// Drain runs jobs until the queue is empty.
func (r Runner) Drain(ctx context.Context) (int, error) {
	n := 0
	for {
		ok, err := r.RunOnce(ctx)
		if err != nil || !ok {
			return n, err
		}
		n++
	}
}
