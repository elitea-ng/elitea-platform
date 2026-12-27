package evaluation

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// Human scores (issue 2008).
//
// A dimension that only a person can score is bound with the `human` engine.
// The run answers each case as usual, stores the result as `pending_human` and
// never calls the judge for it. A reviewer then records a score per (case,
// dimension). Scores are APPEND-ONLY (tenant/0244): a re-score is a new row
// carrying the reviewer and a note, and the newest row is the score in force.
// Recording one turns the result into an `ok` result with the score, and
// recomputes the run's headline in the same transaction. The release gate reads
// a pending_human result as undecided and waits (internal/releasegate).

// The RBAC strings of the human score routes, granted by
// migrations/shared/0245_evaluation_human_score_permissions.sql.
const (
	PermissionHumanScoreRead   = "models.applications.evaluation.human_score.read"
	PermissionHumanScoreCreate = "models.applications.evaluation.human_score.create"
)

// MaxHumanNoteLength is the longest reviewer note, in characters.
const MaxHumanNoteLength = 2000

// HumanScore is one stored human score.
type HumanScore struct {
	ID              string  `json:"id"`
	RunID           string  `json:"run_id"`
	DatasetCaseID   string  `json:"dataset_case_id"`
	DimensionID     string  `json:"dimension_id"`
	NativeScore     float64 `json:"native_score"`
	NormalizedScore float64 `json:"normalized_score"`
	Note            string  `json:"note"`
	// ReviewerID is the person who scored. Nil only for a score recorded with
	// no authenticated user (the integration harness).
	ReviewerID *objectids.UserID `json:"reviewer_id"`
	CreatedAt  string            `json:"created_at"`
}

// HumanScoreInput is the POST body.
type HumanScoreInput struct {
	DatasetCaseID string  `json:"dataset_case_id"`
	DimensionID   string  `json:"dimension_id"`
	Score         float64 `json:"score"`
	Note          string  `json:"note"`
}

// HumanScoreWrite is what the repository stores: the input with its
// normalisation and target decision already computed against the RUN's
// snapshot, and the reviewer.
type HumanScoreWrite struct {
	RunID           string
	DatasetCaseID   string
	DimensionID     string
	NativeScore     float64
	NormalizedScore float64
	TargetMet       *bool
	Note            string
	ReviewerID      *objectids.UserID
}

// HumanScoreRecorded is the outcome of recording a score.
type HumanScoreRecorded struct {
	Score  HumanScore `json:"human_score"`
	Result RunResult  `json:"result"`
	// HeadlineScore is the run's headline after this score.
	HeadlineScore *float64 `json:"headline_score"`
}

// HumanScoreRepository is the human score storage.
type HumanScoreRepository interface {
	ListHumanScores(ctx context.Context, projectID, runID string) ([]HumanScore, error)
	// RecordHumanScore appends the score, turns the (run, case, dimension)
	// result into an `ok` result carrying it and recomputes the run's headline,
	// in one transaction. A result that does not exist, or that is not
	// awaiting or carrying a human score, is refused.
	RecordHumanScore(ctx context.Context, projectID string, score HumanScoreWrite) (HumanScoreRecorded, error)
}

// HumanScoreHandler serves the human score routes.
type HumanScoreHandler struct {
	runs     RunRepository
	scores   HumanScoreRepository
	evidence EvidenceReadCheck
}

// WithEvidenceReadCheck is RunHandler's: the result a score returns is
// stripped of copied tool outputs unless the caller holds runs.evidence.read.
func (h *HumanScoreHandler) WithEvidenceReadCheck(check EvidenceReadCheck) *HumanScoreHandler {
	h.evidence = check
	return h
}

func NewHumanScoreHandler(runs RunRepository, scores HumanScoreRepository) *HumanScoreHandler {
	return &HumanScoreHandler{runs: runs, scores: scores}
}

type humanScoreListResponse struct {
	Rows  []HumanScore `json:"rows"`
	Total int          `json:"total"`
}

func (h *HumanScoreHandler) List(w http.ResponseWriter, r *http.Request) {
	projectID, runID := chi.URLParam(r, "projectID"), chi.URLParam(r, "runID")
	if _, err := h.runs.GetRun(r.Context(), projectID, runID); err != nil {
		apierr.Write(w, err)
		return
	}
	scores, err := h.scores.ListHumanScores(r.Context(), projectID, runID)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	if scores == nil {
		scores = []HumanScore{}
	}
	writeJSON(w, http.StatusOK, humanScoreListResponse{Rows: scores, Total: len(scores)})
}

func (h *HumanScoreHandler) Create(w http.ResponseWriter, r *http.Request) {
	projectID, runID := chi.URLParam(r, "projectID"), chi.URLParam(r, "runID")
	var input HumanScoreInput
	if !decodeStrict(w, r, &input) {
		return
	}
	run, err := h.runs.GetRun(r.Context(), projectID, runID)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	write, err := PrepareHumanScore(run, input)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	write.RunID = runID
	write.ReviewerID = callerUserID(r)
	recorded, err := h.scores.RecordHumanScore(r.Context(), projectID, write)
	if err != nil {
		apierr.Write(w, err)
		return
	}
	if !h.evidence.holds(r) {
		stripToolOutputs(&recorded.Result)
	}
	writeJSON(w, http.StatusCreated, recorded)
}

// PrepareHumanScore validates a score against the run's frozen snapshot and
// computes its normalisation and target decision. The snapshot, not the live
// library row, decides: a dimension edited after the run must not re-scale it.
func PrepareHumanScore(run Run, input HumanScoreInput) (HumanScoreWrite, error) {
	if !isObjectID(input.DatasetCaseID) {
		return HumanScoreWrite{}, apierr.BadRequest("dataset_case_id must be a case id of this run")
	}
	var binding *SnapshotBinding
	for index := range run.Snapshot.Bindings {
		if run.Snapshot.Bindings[index].DimensionID == input.DimensionID {
			binding = &run.Snapshot.Bindings[index]
			break
		}
	}
	if binding == nil {
		return HumanScoreWrite{}, apierr.BadRequest("dimension " + input.DimensionID + " is not part of this run")
	}
	if binding.Engine != EngineHuman {
		return HumanScoreWrite{}, apierr.BadRequest("this run scores that dimension with the " + binding.Engine + " engine, not by a human")
	}
	inRun := false
	for _, snapshotCase := range run.Snapshot.Cases {
		if snapshotCase.ID == input.DatasetCaseID {
			inRun = true
			break
		}
	}
	if !inRun {
		return HumanScoreWrite{}, apierr.BadRequest("case " + input.DatasetCaseID + " is not part of this run")
	}
	dimension, known := run.Snapshot.Dimensions[input.DimensionID]
	if !known {
		return HumanScoreWrite{}, apierr.BadRequest("this run's snapshot has no dimension " + input.DimensionID)
	}
	if err := checkHumanScale(dimension, input.Score); err != nil {
		return HumanScoreWrite{}, err
	}
	if len([]rune(input.Note)) > MaxHumanNoteLength {
		return HumanScoreWrite{}, apierr.FieldTooLong("note", MaxHumanNoteLength)
	}
	normalized, ok := NormalizeScore(input.Score, dimension.ScaleType, dimension.ScaleMin, dimension.ScaleMax, dimension.Polarity)
	if !ok {
		return HumanScoreWrite{}, apierr.BadRequest("the score cannot be normalised against this dimension's scale")
	}
	write := HumanScoreWrite{
		DatasetCaseID:   input.DatasetCaseID,
		DimensionID:     input.DimensionID,
		NativeScore:     input.Score,
		NormalizedScore: normalized,
		Note:            strings.TrimSpace(input.Note),
	}
	if binding.Target != nil && binding.TargetOperator != "" {
		if met, decidable := EvaluateTargetMet(input.Score, binding.TargetOperator, *binding.Target); decidable {
			write.TargetMet = &met
		}
	}
	return write, nil
}

// checkHumanScale refuses a score outside the dimension's own scale. A person
// typing 7 on a 0..5 scale made a mistake; clamping it would store a score
// nobody gave.
func checkHumanScale(dimension SnapshotDimension, score float64) error {
	if math.IsNaN(score) || math.IsInf(score, 0) {
		return apierr.BadRequest("score must be a number")
	}
	if dimension.ScaleType == ScaleBinary {
		if score != 0 && score != 1 {
			return apierr.BadRequest("score must be 0 or 1 on a binary dimension")
		}
		return nil
	}
	if score < dimension.ScaleMin || score > dimension.ScaleMax {
		return apierr.BadRequest(fmt.Sprintf("score must be between %g and %g", dimension.ScaleMin, dimension.ScaleMax))
	}
	return nil
}

// HeadlineRuleWeighted is the headline rule of a run started after issue 4146:
// the weighted mean of a case's scores, then the mean of the cases. A run
// whose snapshot names no rule keeps the plain mean it was stored with.
const HeadlineRuleWeighted = "weighted_per_case"

// ScoredCell is one scored (case, dimension) cell: the normalised score of an
// `ok` result.
type ScoredCell struct {
	CaseID      string
	DimensionID string
	Score       float64
}

// ScoredCells keeps the `ok` results that carry a normalised score, which are
// the only ones a headline averages.
func ScoredCells(results []RunResult) []ScoredCell {
	cells := make([]ScoredCell, 0, len(results))
	for _, result := range results {
		if result.Status != ResultStatusOK || result.NormalizedScore == nil {
			continue
		}
		cells = append(cells, ScoredCell{
			CaseID: result.DatasetCaseID, DimensionID: result.DimensionID, Score: *result.NormalizedScore,
		})
	}
	return cells
}

// ComputeHeadline is the one definition of a run's headline: the orchestrator
// uses it when a run finishes and the repository when a human score lands, so
// the two cannot disagree. The snapshot says which rule the run was started
// under (RunSnapshot.HeadlineRule):
//
//   - HeadlineRuleWeighted: per case, the mean of its scores weighted by the
//     bindings' weights; the headline is the mean of those case scores. A case
//     with nothing scored yet has no case score and is left out, and a weight
//     that is not positive counts as 0 (all-zero weights fall back to equal).
//   - no rule: the plain mean of every score, which is what every run stored
//     before the weighted rule carries. It is not recomputed (issue 4146).
func ComputeHeadline(snapshot RunSnapshot, cells []ScoredCell) *float64 {
	if snapshot.HeadlineRule != HeadlineRuleWeighted {
		scores := make([]float64, 0, len(cells))
		for _, cell := range cells {
			scores = append(scores, cell.Score)
		}
		return HeadlineFromScores(scores)
	}
	weights := make(map[string]float64, len(snapshot.Bindings))
	for _, binding := range snapshot.Bindings {
		weights[binding.DimensionID] = math.Max(binding.Weight, 0)
	}
	pathShare := pathGroupWeight(snapshot, weights)
	type caseSum struct{ weighted, weight, plain, count float64 }
	sums := map[string]*caseSum{}
	order := []string{}
	// The path groups that scored on a case share the weight of ONE path row, so
	// the split of the combined dimension into three changes no headline by
	// itself: a case that breaks every group, or none, scores the same as it did
	// under the combined row. The weight a group has in the snapshot decides its
	// share among the groups that scored on the case.
	groupWeight := map[string]float64{}
	for _, cell := range cells {
		if isPathGroupCell(snapshot, cell.DimensionID) {
			groupWeight[cell.CaseID] += weights[cell.DimensionID]
		}
	}
	for _, cell := range cells {
		weight, known := weights[cell.DimensionID]
		if !known {
			weight = 1
		}
		if isPathGroupCell(snapshot, cell.DimensionID) && groupWeight[cell.CaseID] > 0 {
			weight = weight / groupWeight[cell.CaseID] * pathShare
		}
		sum := sums[cell.CaseID]
		if sum == nil {
			sum = &caseSum{}
			sums[cell.CaseID] = sum
			order = append(order, cell.CaseID)
		}
		sum.weighted += weight * cell.Score
		sum.weight += weight
		sum.plain += cell.Score
		sum.count++
	}
	caseScores := make([]float64, 0, len(order))
	for _, caseID := range order {
		sum := sums[caseID]
		if sum.weight > 0 {
			caseScores = append(caseScores, sum.weighted/sum.weight)
		} else {
			caseScores = append(caseScores, sum.plain/sum.count)
		}
	}
	// HeadlineFromScores rounds once, at the end, like the plain mean.
	return HeadlineFromScores(caseScores)
}

// isPathGroupCell reports whether a dimension is one of the three path groups.
func isPathGroupCell(snapshot RunSnapshot, dimensionID string) bool {
	return snapshot.Dimensions[dimensionID].PathRule != ""
}

// pathGroupWeight is the weight the path groups of a case share between them:
// the mean of the weights of the group bindings of the run, which is the weight
// of the one combined row they replace when they carry the default weight.
func pathGroupWeight(snapshot RunSnapshot, weights map[string]float64) float64 {
	total, count := 0.0, 0.0
	for _, binding := range snapshot.Bindings {
		if isPathGroupCell(snapshot, binding.DimensionID) {
			total += weights[binding.DimensionID]
			count++
		}
	}
	if count == 0 {
		return 0
	}
	return total / count
}

// HeadlineFromScores averages normalised scores into the plain headline, or
// nil when there is none. It is the arithmetic ComputeHeadline ends in.
func HeadlineFromScores(scores []float64) *float64 {
	if len(scores) == 0 {
		return nil
	}
	sum := 0.0
	for _, score := range scores {
		sum += score
	}
	rounded := roundTo2(sum / float64(len(scores)))
	return &rounded
}
