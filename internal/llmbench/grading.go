package llmbench

import (
	"context"
	"encoding/json"
	"slices"
	"sort"
)

// Grading modes: the configured judge grades, a backup model grades because the judge is unavailable, or no
// model is available and only hidden tests score the answers.
const (
	GradeJudge  = "judge"
	GradeBackup = "backup"
	GradeTests  = "tests"
)

// maxBackupTries caps how many backups are pinged, all at once; the best-ranked one that answers grades.
const maxBackupTries = 15

// Grading says who grades one quality run and why.
type Grading struct {
	Mode   string `json:"mode"`
	Judge  string `json:"judge,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// ChooseGrading picks the run's grader: the configured judge when it answers, else the best-ranked backup that
// answers, else hidden tests only. Backups are the models with the best quality part in the agent's latest
// ranking, followed by LLMBENCH_BACKUP_JUDGES; models in exclude are never picked.
func (e *Engine) ChooseGrading(ctx context.Context, exclude ...string) Grading {
	judge := e.Judge()
	_, down := CheckModels(ctx, e.providers, []string{judge}, nil)
	if len(down) == 0 {
		return Grading{Mode: GradeJudge, Judge: judge}
	}
	reason := judge + " is unavailable: " + down[0].Err
	var try []string
	for _, c := range e.backupCandidates(ctx) {
		if c != judge && !slices.Contains(exclude, c) && len(try) < maxBackupTries {
			try = append(try, c)
		}
	}
	if ok, _ := CheckModels(ctx, e.providers, try, nil); len(ok) > 0 {
		return Grading{Mode: GradeBackup, Judge: ok[0], Reason: reason}
	}
	return Grading{Mode: GradeTests, Reason: reason + "; no backup judge answered either"}
}

func (e *Engine) backupCandidates(ctx context.Context) []string {
	var out []string
	var rows []AgentState
	var r Ranking
	if e.store != nil && e.store.db.WithContext(ctx).Where("key = ?", "ranking").Limit(1).Find(&rows).Error == nil &&
		len(rows) == 1 && json.Unmarshal([]byte(rows[0].Value), &r) == nil {
		scores := slices.Clone(r.Scores)
		sort.SliceStable(scores, func(i, j int) bool { return scores[i].Parts.Quality > scores[j].Parts.Quality })
		for _, s := range scores {
			out = append(out, s.Model)
		}
	}
	for _, m := range e.backups {
		if !slices.Contains(out, m) {
			out = append(out, m)
		}
	}
	return out
}

// gradingLabel describes who graded a run, for messages.
func gradingLabel(g Grading) string {
	switch g.Mode {
	case GradeBackup:
		return "graded by backup judge " + g.Judge
	case GradeTests:
		return "graded by hidden tests only"
	default:
		return "graded by " + g.Judge
	}
}
