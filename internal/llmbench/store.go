package llmbench

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Run kinds.
const (
	RunSpeed   = "speed"
	RunQuality = "quality"
)

// Run statuses. Every result is stored as soon as it is graded, so any status other than running keeps all
// finished work.
const (
	StatusRunning     = "running"
	StatusDone        = "done"
	StatusCancelled   = "cancelled"
	StatusInterrupted = "interrupted"
)

const historyLimit = 50

var errNoReference = errors.New("no cached reference")

// Run is one benchmark run. Data holds the run's settings; its results live in RunResult rows.
type Run struct {
	ID        string    `gorm:"primaryKey;size:40"`
	Kind      string    `gorm:"size:16;index"`
	Status    string    `gorm:"size:16;index"`
	CreatedAt time.Time `gorm:"index"`
	UpdatedAt time.Time
	Summary   string `gorm:"type:jsonb"`
	Data      string `gorm:"type:jsonb"`
}

// TableName keeps benchmark tables apart from application tables.
func (Run) TableName() string { return "llmbench_runs" }

// RunResult is one graded answer (quality) or one model's timing (speed), stored the moment it is ready.
type RunResult struct {
	ID        uint   `gorm:"primaryKey"`
	RunID     string `gorm:"size:40;index"`
	Data      string `gorm:"type:jsonb"`
	CreatedAt time.Time
}

// TableName keeps benchmark tables apart from application tables.
func (RunResult) TableName() string { return "llmbench_run_results" }

// Reference is the judge model's cached answer to a task, invalidated when the prompt or judge changes.
type Reference struct {
	TaskID    string `gorm:"primaryKey;size:64"`
	Hash      string `gorm:"size:32"`
	Content   string `gorm:"type:text"`
	Secs      float64
	Tokens    int
	UpdatedAt time.Time
	// Model wrote this reference; it is not stored, since only the configured judge's references are.
	Model string `gorm:"-"`
}

// TableName keeps benchmark tables apart from application tables.
func (Reference) TableName() string { return "llmbench_references" }

// Models lists the tables the migrate command must create.
func Models() []any { return []any{&Run{}, &RunResult{}, &Reference{}, &AgentState{}} }

// Store persists runs and reference answers in Postgres.
type Store struct{ db *gorm.DB }

// NewStore returns a store backed by db.
func NewStore(db *gorm.DB) *Store { return &Store{db: db} }

// StartRun records a new running run with its settings and returns its ID.
func (s *Store) StartRun(ctx context.Context, kind string, summary, settings any) (string, error) {
	sum, err := json.Marshal(summary)
	if err != nil {
		return "", fmt.Errorf("encode summary: %w", err)
	}
	payload, err := json.Marshal(settings)
	if err != nil {
		return "", fmt.Errorf("encode run: %w", err)
	}
	suffix := make([]byte, 2)
	if _, err := rand.Read(suffix); err != nil {
		return "", fmt.Errorf("run id: %w", err)
	}
	id := time.Now().Format("20060102-150405") + "-" + hex.EncodeToString(suffix)
	run := Run{ID: id, Kind: kind, Status: StatusRunning, CreatedAt: time.Now(), UpdatedAt: time.Now(), Summary: string(sum), Data: string(payload)}
	if err := s.db.WithContext(context.WithoutCancel(ctx)).Create(&run).Error; err != nil {
		return "", fmt.Errorf("save run: %w", err)
	}
	return id, nil
}

// AddResult stores one result of a run.
func (s *Store) AddResult(ctx context.Context, runID string, result any) error {
	b, err := json.Marshal(result)
	if err != nil {
		return fmt.Errorf("encode result: %w", err)
	}
	if err := s.db.WithContext(context.WithoutCancel(ctx)).Create(&RunResult{RunID: runID, Data: string(b), CreatedAt: time.Now()}).Error; err != nil {
		return fmt.Errorf("save result: %w", err)
	}
	return nil
}

// FinishRun sets a run's final status and summary.
func (s *Store) FinishRun(ctx context.Context, id, status string, summary any) error {
	sum, err := json.Marshal(summary)
	if err != nil {
		return fmt.Errorf("encode summary: %w", err)
	}
	err = s.db.WithContext(context.WithoutCancel(ctx)).Model(&Run{}).Where("id = ?", id).
		Updates(map[string]any{"status": status, "summary": string(sum), "updated_at": time.Now()}).Error
	if err != nil {
		return fmt.Errorf("finish run: %w", err)
	}
	return nil
}

// ReopenRun marks a stopped run as running again so more results can be added to it.
func (s *Store) ReopenRun(ctx context.Context, id string) error {
	err := s.db.WithContext(context.WithoutCancel(ctx)).Model(&Run{}).Where("id = ?", id).
		Updates(map[string]any{"status": StatusRunning, "updated_at": time.Now()}).Error
	if err != nil {
		return fmt.Errorf("reopen run: %w", err)
	}
	return nil
}

// MarkInterrupted flags runs left running by a previous process, e.g. after a deploy or crash.
func (s *Store) MarkInterrupted(ctx context.Context) error {
	err := s.db.WithContext(ctx).Model(&Run{}).Where("status = ?", StatusRunning).
		Updates(map[string]any{"status": StatusInterrupted, "updated_at": time.Now()}).Error
	if err != nil {
		return fmt.Errorf("mark interrupted runs: %w", err)
	}
	return nil
}

// RunStatus returns a run's status.
func (s *Store) RunStatus(ctx context.Context, id string) (string, error) {
	var runs []Run
	if err := s.db.WithContext(ctx).Select("status").Where("id = ?", id).Limit(1).Find(&runs).Error; err != nil {
		return "", fmt.Errorf("load run: %w", err)
	}
	if len(runs) == 0 {
		return "", fmt.Errorf("run %s not found", id)
	}
	return runs[0].Status, nil
}

// History lists the newest runs of a kind, each as its summary plus id, at and status.
func (s *Store) History(ctx context.Context, kind string) ([]map[string]any, error) {
	var runs []Run
	err := s.db.WithContext(ctx).Select("id", "kind", "status", "created_at", "summary").
		Where("kind = ?", kind).Order("created_at desc").Limit(historyLimit).Find(&runs).Error
	if err != nil {
		return nil, fmt.Errorf("list runs: %w", err)
	}
	ids := make([]string, 0, len(runs))
	for _, r := range runs {
		ids = append(ids, r.ID)
	}
	var counts []struct {
		RunID string
		N     int
	}
	if len(ids) > 0 {
		err = s.db.WithContext(ctx).Model(&RunResult{}).Select("run_id, count(*) as n").
			Where("run_id IN ?", ids).Group("run_id").Scan(&counts).Error
		if err != nil {
			return nil, fmt.Errorf("count results: %w", err)
		}
	}
	stored := map[string]int{}
	for _, c := range counts {
		stored[c.RunID] = c.N
	}
	out := make([]map[string]any, 0, len(runs))
	for _, r := range runs {
		m := map[string]any{}
		_ = json.Unmarshal([]byte(r.Summary), &m)
		m["id"], m["at"], m["status"] = r.ID, r.CreatedAt.Format(time.DateTime), runStatus(r)
		if n, ok := stored[r.ID]; ok {
			if kind == RunSpeed {
				m["count"] = n
			} else {
				m["answers"] = n
			}
		}
		out = append(out, m)
	}
	return out, nil
}

// RunData returns a run's settings merged with all its stored results.
func (s *Store) RunData(ctx context.Context, kind, id string) (json.RawMessage, error) {
	var r Run
	if err := s.db.WithContext(ctx).Where("id = ? AND kind = ?", id, kind).First(&r).Error; err != nil {
		return nil, fmt.Errorf("load run: %w", err)
	}
	data := map[string]json.RawMessage{}
	if err := json.Unmarshal([]byte(r.Data), &data); err != nil {
		return nil, fmt.Errorf("decode run: %w", err)
	}
	results, err := s.rawResults(ctx, id)
	if err != nil {
		return nil, err
	}
	if len(results) > 0 || data["results"] == nil {
		b, _ := json.Marshal(results)
		data["results"] = b
	}
	st, _ := json.Marshal(runStatus(r))
	data["status"] = st
	return json.Marshal(data)
}

func (s *Store) rawResults(ctx context.Context, runID string) ([]json.RawMessage, error) {
	var rows []RunResult
	if err := s.db.WithContext(ctx).Where("run_id = ?", runID).Order("id").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("load results: %w", err)
	}
	out := make([]json.RawMessage, 0, len(rows))
	for _, row := range rows {
		out = append(out, json.RawMessage(row.Data))
	}
	return out, nil
}

// QualityResults returns the stored results of a quality run.
func (s *Store) QualityResults(ctx context.Context, runID string) ([]QualityResult, error) {
	raw, err := s.rawResults(ctx, runID)
	if err != nil {
		return nil, err
	}
	out := make([]QualityResult, 0, len(raw))
	for _, r := range raw {
		var q QualityResult
		if json.Unmarshal(r, &q) == nil {
			out = append(out, q)
		}
	}
	return out, nil
}

// LatestSpeed merges recent speed runs, finished or not, into the newest successful timing per model.
func (s *Store) LatestSpeed(ctx context.Context) (map[string]SpeedResult, error) {
	var runs []Run
	err := s.db.WithContext(ctx).Where("kind = ?", RunSpeed).Order("created_at asc").Limit(historyLimit * 4).Find(&runs).Error
	if err != nil {
		return nil, fmt.Errorf("list speed runs: %w", err)
	}
	out := map[string]SpeedResult{}
	for _, r := range runs {
		raw, err := s.RunData(ctx, RunSpeed, r.ID)
		if err != nil {
			continue
		}
		var d struct {
			Results []SpeedResult `json:"results"`
		}
		if json.Unmarshal(raw, &d) != nil {
			continue
		}
		for _, sr := range d.Results {
			if sr.OK {
				out[sr.Model] = sr
			}
		}
	}
	return out, nil
}

// runStatus treats runs saved before statuses existed as done, or cancelled when their summary says so.
func runStatus(r Run) string {
	if r.Status != "" {
		return r.Status
	}
	var m map[string]any
	if json.Unmarshal([]byte(r.Summary), &m) == nil && m["cancelled"] == true {
		return StatusCancelled
	}
	return StatusDone
}

// Scoring returns the saved score formula, or the default when none is saved or it is invalid.
func (s *Store) Scoring(ctx context.Context) ScoringConfig {
	var rows []AgentState
	if err := s.db.WithContext(ctx).Where("key = ?", "scoring").Limit(1).Find(&rows).Error; err != nil || len(rows) == 0 {
		return DefaultScoring()
	}
	c := DefaultScoring()
	if json.Unmarshal([]byte(rows[0].Value), &c) != nil || c.Validate() != nil {
		return DefaultScoring()
	}
	return c
}

// SaveScoring stores a validated score formula.
func (s *Store) SaveScoring(ctx context.Context, c ScoringConfig) error {
	if err := c.Validate(); err != nil {
		return err
	}
	b, err := json.Marshal(c)
	if err != nil {
		return fmt.Errorf("encode scoring: %w", err)
	}
	err = s.db.WithContext(ctx).Clauses(clause.OnConflict{UpdateAll: true}).
		Create(&AgentState{Key: "scoring", Value: string(b), UpdatedAt: time.Now()}).Error
	if err != nil {
		return fmt.Errorf("save scoring: %w", err)
	}
	return nil
}

// Judge returns the saved judge model, or fallback when none is saved.
func (s *Store) Judge(ctx context.Context, fallback string) string {
	var rows []AgentState
	if err := s.db.WithContext(ctx).Where("key = ?", "judge").Limit(1).Find(&rows).Error; err != nil || len(rows) == 0 {
		return fallback
	}
	var j string
	if json.Unmarshal([]byte(rows[0].Value), &j) != nil || j == "" {
		return fallback
	}
	return j
}

// SaveJudge stores the judge model whose answers are the reference and the baseline.
func (s *Store) SaveJudge(ctx context.Context, judge string) error {
	b, err := json.Marshal(judge)
	if err != nil {
		return fmt.Errorf("encode judge: %w", err)
	}
	err = s.db.WithContext(ctx).Clauses(clause.OnConflict{UpdateAll: true}).
		Create(&AgentState{Key: "judge", Value: string(b), UpdatedAt: time.Now()}).Error
	if err != nil {
		return fmt.Errorf("save judge: %w", err)
	}
	return nil
}

// Reference returns the cached reference answer for a task.
func (s *Store) Reference(ctx context.Context, taskID string) (*Reference, error) {
	var refs []Reference
	if err := s.db.WithContext(ctx).Where("task_id = ?", taskID).Limit(1).Find(&refs).Error; err != nil {
		return nil, fmt.Errorf("load reference: %w", err)
	}
	if len(refs) == 0 {
		return nil, errNoReference
	}
	return &refs[0], nil
}

// SaveReference inserts or replaces a reference answer.
func (s *Store) SaveReference(ctx context.Context, r *Reference) error {
	err := s.db.WithContext(ctx).Clauses(clause.OnConflict{UpdateAll: true}).Create(r).Error
	if err != nil {
		return fmt.Errorf("save reference: %w", err)
	}
	return nil
}
