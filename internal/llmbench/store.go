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

const historyLimit = 50

var errNoReference = errors.New("no cached reference")

// Run is one saved benchmark run; Data holds the full JSON payload the page renders.
type Run struct {
	ID        string    `gorm:"primaryKey;size:40"`
	Kind      string    `gorm:"size:16;index"`
	CreatedAt time.Time `gorm:"index"`
	Summary   string    `gorm:"type:jsonb"`
	Data      string    `gorm:"type:jsonb"`
}

// TableName keeps benchmark tables apart from application tables.
func (Run) TableName() string { return "llmbench_runs" }

// Reference is the judge model's cached answer to a task, invalidated when the prompt or judge changes.
type Reference struct {
	TaskID    string `gorm:"primaryKey;size:64"`
	Hash      string `gorm:"size:32"`
	Content   string `gorm:"type:text"`
	Secs      float64
	Tokens    int
	UpdatedAt time.Time
}

// TableName keeps benchmark tables apart from application tables.
func (Reference) TableName() string { return "llmbench_references" }

// Models lists the tables the migrate command must create.
func Models() []any { return []any{&Run{}, &Reference{}, &AgentState{}} }

// Store persists runs and reference answers in Postgres.
type Store struct{ db *gorm.DB }

// NewStore returns a store backed by db.
func NewStore(db *gorm.DB) *Store { return &Store{db: db} }

// SaveRun stores a run and returns its ID.
func (s *Store) SaveRun(ctx context.Context, kind string, summary, data any) (string, error) {
	sum, err := json.Marshal(summary)
	if err != nil {
		return "", fmt.Errorf("encode summary: %w", err)
	}
	payload, err := json.Marshal(data)
	if err != nil {
		return "", fmt.Errorf("encode run: %w", err)
	}
	suffix := make([]byte, 2)
	if _, err := rand.Read(suffix); err != nil {
		return "", fmt.Errorf("run id: %w", err)
	}
	id := time.Now().Format("20060102-150405") + "-" + hex.EncodeToString(suffix)
	run := Run{ID: id, Kind: kind, CreatedAt: time.Now(), Summary: string(sum), Data: string(payload)}
	if err := s.db.WithContext(ctx).Create(&run).Error; err != nil {
		return "", fmt.Errorf("save run: %w", err)
	}
	return id, nil
}

// History lists the newest runs of a kind, each as its summary plus id and at.
func (s *Store) History(ctx context.Context, kind string) ([]map[string]any, error) {
	var runs []Run
	err := s.db.WithContext(ctx).Select("id", "kind", "created_at", "summary").
		Where("kind = ?", kind).Order("created_at desc").Limit(historyLimit).Find(&runs).Error
	if err != nil {
		return nil, fmt.Errorf("list runs: %w", err)
	}
	out := make([]map[string]any, 0, len(runs))
	for _, r := range runs {
		m := map[string]any{}
		_ = json.Unmarshal([]byte(r.Summary), &m)
		m["id"], m["at"] = r.ID, r.CreatedAt.Format(time.DateTime)
		out = append(out, m)
	}
	return out, nil
}

// RunData returns a run's full payload.
func (s *Store) RunData(ctx context.Context, kind, id string) (json.RawMessage, error) {
	var r Run
	if err := s.db.WithContext(ctx).Where("id = ? AND kind = ?", id, kind).First(&r).Error; err != nil {
		return nil, fmt.Errorf("load run: %w", err)
	}
	return json.RawMessage(r.Data), nil
}

// LatestSpeed merges recent speed runs into the newest successful timing per model.
func (s *Store) LatestSpeed(ctx context.Context) (map[string]SpeedResult, error) {
	var runs []Run
	err := s.db.WithContext(ctx).Where("kind = ?", RunSpeed).Order("created_at asc").Limit(historyLimit * 4).Find(&runs).Error
	if err != nil {
		return nil, fmt.Errorf("list speed runs: %w", err)
	}
	out := map[string]SpeedResult{}
	for _, r := range runs {
		var d struct {
			Results []SpeedResult `json:"results"`
		}
		if json.Unmarshal([]byte(r.Data), &d) != nil {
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
