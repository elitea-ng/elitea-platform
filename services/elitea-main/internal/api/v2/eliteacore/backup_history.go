package eliteacore

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/projectbackup"
)

// The run history of a backup (issue 3920, step F). A backup reads the finished
// eval runs and the pipeline runs of the project. A restore writes them into
// restored_run_history (migration 0284): history only. The execution kernel, the
// eval runtime, the schedules, the usage ledger and the budgets are not written
// and do not read it, so a restored run cannot resume, retry, bill or count. The
// step records of a run are the evidence ledger and are never carried.

var _ projectbackup.HistorySource = (*BackupSource)(nil)
var _ projectbackup.HistoryLister = (*BackupSource)(nil)

// History reads the finished eval runs and the pipeline runs.
func (b *BackupSource) History(ctx context.Context, project objectids.ProjectID, yield func(projectbackup.HistoryRecord) error) error {
	s, err := tenantschema.Quote(project.String())
	if err != nil {
		return err
	}
	rows, err := b.h.pool.Query(ctx, fmt.Sprintf(`
		SELECT run.application_id, COALESCE(dataset.name, ''), run.status, run.trigger_type, run.started_at, run.finished_at,
		       run.headline_score, run.progress_done, run.progress_total, COALESCE(run.error, '')
		FROM %s.eval_runs run LEFT JOIN %s.eval_datasets dataset ON dataset.id = run.dataset_id
		WHERE run.status IN ('finished', 'errored', 'cancelled')
		ORDER BY run.id`, s, s))
	if err != nil {
		return fmt.Errorf("backup: read the eval runs: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var app *objectids.ApplicationID
		var record projectbackup.HistoryRecord
		var done, total int
		if err := rows.Scan(&app, &record.Title, &record.Status, &record.Origin, &record.StartedAt, &record.FinishedAt,
			&record.Score, &done, &total, &record.Error); err != nil {
			return err
		}
		record.Kind = "eval_run"
		record.Done, record.Total = &done, &total
		if app != nil {
			record.Agent = app.String()
		}
		if err := yield(record); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	runs, err := b.h.pool.Query(ctx, `
		SELECT application_id, origin, started_at, COALESCE(error_summary, '')
		FROM public.pipeline_runs WHERE project_id = $1::text ORDER BY started_at, execution_id`, project.String())
	if err != nil {
		return fmt.Errorf("backup: read the pipeline runs: %w", err)
	}
	defer runs.Close()
	for runs.Next() {
		var app objectids.ApplicationID
		var record projectbackup.HistoryRecord
		if err := runs.Scan(&app, &record.Origin, &record.StartedAt, &record.Error); err != nil {
			return err
		}
		record.Kind = "pipeline_run"
		record.Agent = app.String()
		if record.Error != "" {
			record.Status = "errored"
		}
		if err := yield(record); err != nil {
			return err
		}
	}
	if err := runs.Err(); err != nil {
		return err
	}
	// What an earlier restore brought back is history of this project too, so a
	// next backup carries it on.
	restored, err := b.h.pool.Query(ctx, fmt.Sprintf(`
		SELECT kind, application_id, title, status, origin, started_at, finished_at, score, progress_done, progress_total, error_text
		FROM %s.restored_run_history ORDER BY restored_at, id`, s))
	if err != nil {
		return fmt.Errorf("backup: read the restored history: %w", err)
	}
	defer restored.Close()
	for restored.Next() {
		var record projectbackup.HistoryRecord
		var app *objectids.ApplicationID
		if err := restored.Scan(&record.Kind, &app, &record.Title, &record.Status, &record.Origin, &record.StartedAt, &record.FinishedAt,
			&record.Score, &record.Done, &record.Total, &record.Error); err != nil {
			return err
		}
		if app != nil {
			record.Agent = app.String()
		}
		if err := yield(record); err != nil {
			return err
		}
	}
	return restored.Err()
}

// RestoredHistory lists what restores brought back, newest first.
func (b *BackupSource) RestoredHistory(ctx context.Context, project objectids.ProjectID, limit int) ([]projectbackup.RestoredRun, error) {
	s, err := tenantschema.Quote(project.String())
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := b.h.pool.Query(ctx, fmt.Sprintf(`
		SELECT id::text, kind, application_id, title, status, origin, started_at, finished_at, score,
		       progress_done, progress_total, error_text, restored_at
		FROM %s.restored_run_history ORDER BY restored_at DESC, id LIMIT $1`, s), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []projectbackup.RestoredRun
	for rows.Next() {
		var run projectbackup.RestoredRun
		var app *objectids.ApplicationID
		if err := rows.Scan(&run.ID, &run.Kind, &app, &run.Title, &run.Status, &run.Origin, &run.StartedAt, &run.FinishedAt,
			&run.Score, &run.Done, &run.Total, &run.Error, &run.RestoredAt); err != nil {
			return nil, err
		}
		if app != nil {
			run.Agent = app.String()
		}
		out = append(out, run)
	}
	return out, rows.Err()
}

// restoreRunHistory writes the runs of the archive as history, in the restore
// transaction. The agent of a run is the new agent that the same restore made,
// or none when the archive does not hold it.
func restoreRunHistory(ctx context.Context, tx pgx.Tx, target objectids.ProjectID, outcome importOutcome, history func(func(projectbackup.HistoryRecord) error) error) (int, error) {
	s, err := tenantschema.Quote(target.String())
	if err != nil {
		return 0, err
	}
	written := 0
	insert := fmt.Sprintf(`
		INSERT INTO %s.restored_run_history
			(kind, application_id, title, status, origin, started_at, finished_at, score, progress_done, progress_total, error_text)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`, s)
	batch := &pgx.Batch{}
	flush := func() error {
		if batch.Len() == 0 {
			return nil
		}
		results := tx.SendBatch(ctx, batch)
		for i := 0; i < batch.Len(); i++ {
			if _, err := results.Exec(); err != nil {
				_ = results.Close()
				return err
			}
		}
		if err := results.Close(); err != nil {
			return err
		}
		written += batch.Len()
		batch = &pgx.Batch{}
		return nil
	}
	err = history(func(record projectbackup.HistoryRecord) error {
		var agent *objectids.ApplicationID
		if ref, ok := outcome.agents[record.Agent]; ok {
			id := ref.appID
			agent = &id
		}
		score := record.Score
		if score != nil && (*score < 0 || *score > 100) {
			score = nil
		}
		batch.Queue(insert,
			record.Kind, agent, clip(record.Title, 512), word(record.Status), word(record.Origin), record.StartedAt, record.FinishedAt,
			score, nonNegative(record.Done), nonNegative(record.Total), clip(record.Error, 4000))
		if batch.Len() >= backupBatch {
			return flush()
		}
		return nil
	})
	if err != nil {
		return written, err
	}
	return written, flush()
}

// clip cuts a text to at most n characters, at a character border.
func clip(text string, n int) string {
	if utf8.RuneCountInString(text) <= n {
		return text
	}
	return string([]rune(text)[:n])
}

// word keeps a short code of lower-case letters, digits and "_", or nothing.
func word(text string) string {
	if len(text) > 32 {
		return ""
	}
	for _, r := range text {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' {
			return ""
		}
	}
	return strings.ToLower(text)
}

func nonNegative(value *int) *int {
	if value == nil || *value < 0 {
		return nil
	}
	return value
}
