package projectbackup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// The run history category (issue 3920). A backup lists the past runs of the
// project: pipeline runs and evaluation runs, each with its result and times. A
// restore writes them as HISTORY ONLY, into a table that nothing reads to run,
// resume, retry, bill or count anything (migration 0284). The step records of a
// run are the evidence ledger of the platform and are never carried, like the
// audit chain. A text of a run goes through the secret scanner both ways.

const (
	// MaxHistory is the most runs one archive may carry.
	MaxHistory = 200000
	// HistoryName is the entry that holds the runs.
	HistoryName = "history/runs.jsonl"
)

// HistoryRecord is one line of history/runs.jsonl.
type HistoryRecord struct {
	// Kind is pipeline_run or eval_run.
	Kind string `json:"kind"`
	// Agent is the id of the agent in the archive; the restore maps it to the new one.
	Agent      string     `json:"agent,omitempty"`
	Title      string     `json:"title,omitempty"`
	Status     string     `json:"status,omitempty"`
	Origin     string     `json:"origin,omitempty"`
	StartedAt  *time.Time `json:"started_at,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	Score      *float64   `json:"score,omitempty"`
	Done       *int       `json:"done,omitempty"`
	Total      *int       `json:"total,omitempty"`
	Error      string     `json:"error,omitempty"`
}

// HistorySource reads the runs of a project for a backup. It is implemented by
// the product code; what it returns is unscrubbed.
type HistorySource interface {
	History(ctx context.Context, project objectids.ProjectID, yield func(HistoryRecord) error) error
}

// buildHistory reads the runs, scans their texts and writes the lines.
func (s *Service) buildHistory(ctx context.Context, project objectids.ProjectID, scrub *Scrubber) ([]byte, int, error) {
	if s.History == nil {
		return nil, 0, errors.New("projectbackup: no run history reader")
	}
	var buffer bytes.Buffer
	line := json.NewEncoder(&buffer)
	count := 0
	err := s.History.History(ctx, project, func(record HistoryRecord) error {
		var err error
		if record.Title, err = scrub.Text("run_history", record.Kind, "title", record.Title); err != nil {
			return err
		}
		if record.Error, err = scrub.Text("run_history", record.Kind, "error", record.Error); err != nil {
			return err
		}
		count++
		if count > MaxHistory || buffer.Len() > MaxDefinitionsBytes {
			return ErrLimits
		}
		return line.Encode(record)
	})
	if err != nil {
		return nil, 0, err
	}
	return buffer.Bytes(), count, nil
}

// readHistory reads history/runs.jsonl of an archive. A text is scanned again: a
// file that somebody edited by hand cannot plant a credential.
func readHistory(o *Opened, yield func(HistoryRecord) error) error {
	if _, present := o.Manifest.Entry(HistoryName); !present {
		return ErrUnreadable
	}
	reader, err := o.Reader.Open(HistoryName)
	if err != nil {
		return err
	}
	defer func() { _ = reader.Close() }()
	scrub := NewPlatformScrubber()
	decoder := json.NewDecoder(reader)
	count := 0
	for decoder.More() {
		var record HistoryRecord
		if err := decoder.Decode(&record); err != nil {
			return ErrUnreadable
		}
		if record.Kind != "pipeline_run" && record.Kind != "eval_run" {
			return ErrUnreadable
		}
		count++
		if count > MaxHistory {
			return ErrLimits
		}
		if record.Title, err = scrub.Text("run_history", record.Kind, "title", record.Title); err != nil {
			return err
		}
		if record.Error, err = scrub.Text("run_history", record.Kind, "error", record.Error); err != nil {
			return err
		}
		if err := yield(record); err != nil {
			return err
		}
	}
	return nil
}

// RestoredRun is one row of the history that a restore brought back.
type RestoredRun struct {
	ID         string
	Kind       string
	Agent      string
	Title      string
	Status     string
	Origin     string
	StartedAt  *time.Time
	FinishedAt *time.Time
	Score      *float64
	Done       *int
	Total      *int
	Error      string
	RestoredAt time.Time
}

// HistoryLister lists the history that restores brought back into a project.
type HistoryLister interface {
	RestoredHistory(ctx context.Context, project objectids.ProjectID, limit int) ([]RestoredRun, error)
}
