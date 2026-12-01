package direction

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sophat95/Video-editing-backend/internal/ai"
)

// Files is the artifacts bucket (storage.Client): the agent's uploads are read, the .srt files are written.
type Files interface {
	Open(ctx context.Context, key string) (io.ReadCloser, int64, error)
	Put(ctx context.Context, key string, body []byte, contentType string) error
}

// AIRunner is the worker step between the agent and Gate 3: it claims jobs in status "ai", calls Whisper and Vision
// outside any transaction (they can take minutes), stores the result and puts the job back in the queue.
type AIRunner struct {
	DB         *pgxpool.Pool
	Files      Files
	Transcribe ai.Transcriber
	Describe   ai.Describer
	Simulated  bool // the clients are ai.Fake (no OPENAI_API_KEY)
	MaxFrames  int
	MaxAudio   int64 // bytes per audio part sent to Whisper (25 MB API limit, E5)
	Log        *slog.Logger
}

// Recover puts AI steps a crashed worker left half-done back to "ai" (only this runner sets "running").
func (r AIRunner) Recover(ctx context.Context) error {
	_, err := r.DB.Exec(ctx, `UPDATE jobs SET status = 'ai' WHERE status = 'running' AND kind = 'skill_03'`)
	return err
}

func (r AIRunner) RunNext(ctx context.Context) (bool, error) {
	var jobID, projectID uuid.UUID
	var payload []byte
	err := r.DB.QueryRow(ctx, `UPDATE jobs SET status = 'running' WHERE id = (SELECT id FROM jobs WHERE status = 'ai' AND kind = 'skill_03' ORDER BY created_at
		FOR UPDATE SKIP LOCKED LIMIT 1) RETURNING id, project_id, payload`).Scan(&jobID, &projectID, &payload)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var st state
	_ = json.Unmarshal(payload, &st)
	var code string
	var raw []byte
	if err := r.DB.QueryRow(ctx, `SELECT p.code, j.result FROM agent_jobs j JOIN projects p ON p.id = j.project_id WHERE j.id = $1`, st.AgentJob).Scan(&code, &raw); err != nil {
		return true, err
	}
	var an Analysis
	_ = json.Unmarshal(raw, &an)
	res, usage := r.process(ctx, code, an)
	for _, u := range usage {
		if _, err := r.DB.Exec(ctx, `INSERT INTO ai_usage (project_id, job_id, provider, model, step, tokens_in, tokens_out, cost_usd) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
			projectID, jobID, u.Provider, u.Model, u.Step, u.TokensIn, u.TokensOut, u.CostUSD); err != nil {
			return true, err
		}
	}
	st.AI = &res
	b, _ := json.Marshal(st)
	if _, err := r.DB.Exec(ctx, `UPDATE jobs SET status = 'queued', payload = $2 WHERE id = $1 AND status = 'running'`, jobID, b); err != nil {
		return true, err
	}
	if r.Log != nil {
		r.Log.Info("skill_03 ai step done", "job_id", jobID, "project_code", code, "transcripts", len(res.Transcripts), "errors", len(res.Errors))
	}
	return true, nil
}

func (r AIRunner) Drain(ctx context.Context) (int, error) {
	n := 0
	for {
		ok, err := r.RunNext(ctx)
		if err != nil || !ok {
			return n, err
		}
		n++
	}
}

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

func (r AIRunner) read(ctx context.Context, key string) ([]byte, error) {
	body, _, err := r.Files.Open(ctx, key)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	return io.ReadAll(io.LimitReader(body, 64<<20))
}

// process: Whisper per footage file (parts merged on the original timeline, E5), Vision on up to MaxFrames frames.
// An AI failure is recorded and the rest goes on (E8: keep the FFmpeg results).
func (r AIRunner) process(ctx context.Context, code string, an Analysis) (AIResult, []ai.Usage) {
	res := AIResult{Simulated: r.Simulated}
	var usage []ai.Usage
	bySource := map[string][]AudioPart{}
	var sources []string
	for _, a := range an.Audio {
		if _, ok := bySource[a.Source]; !ok {
			sources = append(sources, a.Source)
		}
		bySource[a.Source] = append(bySource[a.Source], a)
	}
	res.NoSpeech = len(sources) == 0
	for i, src := range sources {
		parts := bySource[src]
		sort.Slice(parts, func(a, b int) bool { return parts[a].OffsetSec < parts[b].OffsetSec })
		var srts []string
		var offsets []float64
		failed := false
		for _, p := range parts {
			audio, err := r.read(ctx, p.Key)
			if err != nil {
				res.Errors = append(res.Errors, fmt.Sprintf("Không đọc được âm thanh %s trên kho: %v.", p.Key, err))
				failed = true
				break
			}
			if r.MaxAudio > 0 && int64(len(audio)) > r.MaxAudio {
				res.Errors = append(res.Errors, fmt.Sprintf("Đoạn âm thanh %s vượt %d MB, agent phải chia nhỏ hơn.", p.Key, r.MaxAudio>>20))
				failed = true
				break
			}
			srt, u, err := r.Transcribe.Transcribe(ctx, audio, path.Base(p.Key), p.DurationSec)
			usage = append(usage, u)
			if err != nil {
				res.Errors = append(res.Errors, fmt.Sprintf("Whisper lỗi khi bóc băng %s: %v.", src, err))
				failed = true
				break
			}
			srts = append(srts, srt)
			offsets = append(offsets, p.OffsetSec)
		}
		if failed {
			continue
		}
		merged := ai.MergeSRT(srts, offsets)
		base := strings.Trim(unsafeName.ReplaceAllString(strings.TrimSuffix(path.Base(strings.ReplaceAll(src, `\`, "/")), path.Ext(src)), "_"), "_")
		key := fmt.Sprintf("projects/%s/01_brief/transcript_%02d_%s.srt", code, i+1, base)
		if err := r.Files.Put(ctx, key, []byte(merged), "application/x-subrip; charset=utf-8"); err != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("Không lưu được %s: %v.", key, err))
			continue
		}
		cues := ai.ParseSRT(merged)
		t := Transcript{Source: src, Key: key, Cues: len(cues)}
		if len(cues) > 0 {
			t.Preview = fmt.Sprintf("%s → %s", ai.SRTTime(cues[0].Start), firstLine(cues[0].Text))
		}
		res.Transcripts = append(res.Transcripts, t)
	}
	if an.Reference != nil && len(an.Reference.Frames) > 0 {
		max := r.MaxFrames
		if max <= 0 {
			max = 9
		}
		var imgs [][]byte
		for _, f := range an.Reference.Frames {
			if len(imgs) >= max {
				break
			}
			b, err := r.read(ctx, f.Key)
			if err == nil {
				imgs = append(imgs, b)
			}
		}
		if len(imgs) > 0 {
			txt, u, err := r.Describe.Describe(ctx, imgs)
			usage = append(usage, u)
			if err != nil {
				res.Errors = append(res.Errors, fmt.Sprintf("Vision lỗi khi phân tích khung hình: %v.", err))
			} else {
				res.Vision = txt
			}
		}
	}
	return res, usage
}
