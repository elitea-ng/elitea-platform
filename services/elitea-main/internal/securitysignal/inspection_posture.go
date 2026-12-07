package securitysignal

// The inspection posture (ADR-0058 decision 3, "A baseline guardrail row";
// story E1.12, issue 2353).
//
// Two posture entries describe content inspection, from the guardrail rows
// of gateway.governance_config:
//
//   - inspection_disabled: no enabled guardrail row holds a detector, so
//     nothing inspects content. While it holds, Main also emits
//     platform.inspection_disabled once per UTC day (RaiseInspectionDisabled):
//     the event id is derived from the day, so every replica and every round
//     of the loop store one row per day and ingest drops the repeats.
//   - no_prompt_attack_detector_medium: no enabled input row holds a detector
//     that fills the prompt_injection slot with a declared confidence of
//     medium or above. The prompt-attack rules, the high-severity alert and
//     the default notification route ignore low-confidence signals, so they
//     are inactive. A baseline-only install (the heuristic detector, low)
//     holds this entry; a classifier adapter in the slot clears it.
//
// The declared confidence of a detector type is the gateway's (typeConfidence
// and the slot rule); elitea-main cannot import the gateway module, so
// promptAttackDetectors keeps the same table, and a test compares it with the
// shared case file
// services/elitea-llm-gateway/internal/guardrail/testdata/detector_confidence.json.
//
// The console card (E5.3, #2405) and the read API (E5.2a #2404, E5.2b
// #2668) consume the posture through package securitysignal/posture, which
// joins these entries with the key posture and the rule evaluator's.

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// The reasons of an inspection posture entry.
const (
	PostureInspectionDisabled     = "inspection_disabled"
	PostureNoPromptAttackDetector = "no_prompt_attack_detector_medium"
)

// TypeInspectionDisabled is the posture signal of PostureInspectionDisabled.
const TypeInspectionDisabled = "platform.inspection_disabled"

// promptAttackSlot is the slot a prompt-attack detector fills.
const promptAttackSlot = "prompt_injection"

// detectorDeclaration is one detector type's declared confidence and whether
// it can fill the prompt_injection slot.
type detectorDeclaration struct {
	confidence Confidence
	fillsSlot  bool
}

// promptAttackDetectors is the gateway's table (see the package comment).
var promptAttackDetectors = map[string]detectorDeclaration{
	"regex":                {ConfidenceLow, true},
	"secrets":              {ConfidenceLow, false},
	"personal_data":        {ConfidenceLow, false},
	"presidio":             {ConfidenceMedium, false},
	"injection_heuristic":  {ConfidenceLow, true},
	"exfil_url":            {ConfidenceMedium, false},
	"http":                 {ConfidenceMedium, true},
	"llama_guard":          {ConfidenceMedium, true},
	"azure_content_safety": {ConfidenceMedium, true},
	"bedrock_guardrails":   {ConfidenceMedium, true},
	"model_armor":          {ConfidenceMedium, true},
}

// PromptAttackDetectorConfidence answers the declared confidence of a
// detector type and whether it can fill the prompt_injection slot; ok false
// for a type the gateway does not know.
func PromptAttackDetectorConfidence(detectorType string) (confidence Confidence, fillsSlot, ok bool) {
	d, ok := promptAttackDetectors[detectorType]
	return d.confidence, d.fillsSlot, ok
}

// GuardrailRow is what the inspection posture reads of one guardrail row.
type GuardrailRow struct {
	Name    string
	Enabled bool
	// Data is the row's data column (the body under data.guardrail).
	Data []byte
}

// InspectionPostureEntry is one inspection posture entry.
type InspectionPostureEntry struct {
	Reason string
	// Message is the sentence the posture card shows.
	Message string
}

// guardrailBody is the part of data.guardrail the posture reads.
type guardrailBody struct {
	Guardrail struct {
		Stage     string `json:"stage"`
		Detectors []struct {
			Type string `json:"type"`
			Slot string `json:"slot"`
		} `json:"detectors"`
	} `json:"guardrail"`
}

// InspectionPostureOf answers the inspection posture of rows.
func InspectionPostureOf(rows []GuardrailRow) []InspectionPostureEntry {
	detectors, promptAttack := 0, false
	for _, r := range rows {
		if !r.Enabled {
			continue
		}
		var body guardrailBody
		if err := json.Unmarshal(r.Data, &body); err != nil {
			continue
		}
		detectors += len(body.Guardrail.Detectors)
		if body.Guardrail.Stage != "input" {
			continue
		}
		for _, d := range body.Guardrail.Detectors {
			c, fills, ok := PromptAttackDetectorConfidence(d.Type)
			if ok && fills && d.Slot == promptAttackSlot && c != ConfidenceLow {
				promptAttack = true
			}
		}
	}
	var out []InspectionPostureEntry
	if detectors == 0 {
		out = append(out, InspectionPostureEntry{
			Reason:  PostureInspectionDisabled,
			Message: "content inspection disabled: no guardrail row with a detector is enabled",
		})
	}
	if !promptAttack {
		out = append(out, InspectionPostureEntry{
			Reason: PostureNoPromptAttackDetector,
			Message: "no prompt-attack detector of medium confidence or above: " +
				"the prompt-attack rules and alerts are inactive",
		})
	}
	return out
}

// RowsQuerier reads rows (a pool or a transaction).
type RowsQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// ReadGuardrailRows reads every guardrail row of gateway.governance_config.
func ReadGuardrailRows(ctx context.Context, db RowsQuerier) ([]GuardrailRow, error) {
	rows, err := db.Query(ctx, `SELECT name, enabled, data FROM gateway.governance_config WHERE type = 'guardrail' ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("read the guardrail rows: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (GuardrailRow, error) {
		var r GuardrailRow
		err := row.Scan(&r.Name, &r.Enabled, &r.Data)
		return r, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the guardrail rows: %w", err)
	}
	return out, nil
}

// InspectionPosture reads the guardrail rows and answers their posture.
func InspectionPosture(ctx context.Context, db RowsQuerier) ([]InspectionPostureEntry, error) {
	rows, err := ReadGuardrailRows(ctx, db)
	if err != nil {
		return nil, err
	}
	return InspectionPostureOf(rows), nil
}

// InspectionDisabledEventID is the event id of the day's
// platform.inspection_disabled signal: the same for every replica and every
// round on one UTC day.
func InspectionDisabledEventID(at time.Time) string {
	return signalEventID(PostureInspectionDisabled+"\x00"+at.UTC().Format(time.DateOnly), TypeInspectionDisabled)
}

// inspectionDisabledInput is the day's posture signal: no actor (the
// system), the platform partition, the registry severity.
func inspectionDisabledInput(at time.Time) Input {
	return Input{
		EventID:     InspectionDisabledEventID(at),
		Time:        at,
		Actor:       InputActor{Type: "system", ID: SignalProducerID},
		Type:        TypeInspectionDisabled,
		Disposition: DispositionObserved,
	}
}

// RaiseInspectionDisabled stores the day's platform.inspection_disabled when
// no detector is configured, in one transaction on db that reads the rows
// and writes the signal. It reports whether a new row was stored (false for
// a configured detector and for a day already raised). Main's loop calls it
// every few minutes on every replica.
func (i *Ingester) RaiseInspectionDisabled(ctx context.Context, db TxBeginner) (bool, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("inspection posture: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	entries, err := InspectionPosture(ctx, tx)
	if err != nil {
		return false, err
	}
	disabled := false
	for _, e := range entries {
		disabled = disabled || e.Reason == PostureInspectionDisabled
	}
	if !disabled {
		return false, nil
	}
	_, out, err := i.IngestWithOutcome(ctx, tx, inspectionDisabledInput(i.now()))
	if err != nil {
		return false, fmt.Errorf("inspection posture: ingest: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("inspection posture: commit: %w", err)
	}
	return !out.Duplicate, nil
}
