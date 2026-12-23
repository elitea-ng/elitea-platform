package adminplans

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/plans"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/slots"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/steprunner"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
)

// The page of a credential slot (ADR-0064 section 6; story M1.4, issue 3824). The
// person of the plan types a secret that a step needs. The plan store asks the
// gates of that step, so no permission of the vault is needed and no other
// permission is enough. Nothing here answers, logs or records the value: an
// answer has the fingerprint.

// SlotPath is the path of a slot's page in the admin console.
func SlotPath(planID string, step int) string {
	return ConsolePath(planID) + "/slots/" + strconv.Itoa(step)
}

// maxSlotBodyBytes fits the longest value with every byte escaped.
const maxSlotBodyBytes = 6*slots.MaxValueBytes + 1024

// SlotStore is what the slot page uses of plans.Service.
type SlotStore interface {
	ShowSlot(ctx context.Context, person steprunner.Person, id string, step int) (plans.Plan, error)
	FillSlot(ctx context.Context, in plans.SlotInput) (plans.Plan, error)
	EmptySlot(ctx context.Context, person steprunner.Person, id string, step int) (plans.Plan, error)
}

func (h *Handler) slotCaller(w http.ResponseWriter, r *http.Request) (person steprunner.Person, id string, step int, ok bool) {
	person, id, ok = h.caller(w, r)
	if !ok {
		return person, id, 0, false
	}
	step, err := strconv.Atoi(chi.URLParam(r, "step"))
	if err != nil || step < 0 || step >= plans.MaxSteps {
		writeFault(w, http.StatusNotFound, faults.AdminMcpPlanNotFound)
		return person, id, 0, false
	}
	return person, id, step, true
}

// GetSlot answers what the slot is for, and whether it is filled.
func (h *Handler) GetSlot(w http.ResponseWriter, r *http.Request) {
	person, id, step, ok := h.slotCaller(w, r)
	if !ok {
		return
	}
	plan, err := h.store.ShowSlot(r.Context(), person, id, step)
	h.answerSlot(w, r, plan, step, err)
}

// slotFillBody is the one body with a secret. It is decoded, given to the plan
// store and dropped.
type slotFillBody struct {
	Secret    string `json:"secret"`
	Reference string `json:"reference"`
}

// PutSlot fills the slot, in place of the value before it.
func (h *Handler) PutSlot(w http.ResponseWriter, r *http.Request) {
	person, id, step, ok := h.slotCaller(w, r)
	if !ok {
		return
	}
	annotateSlot(r, "Agent plan credential entered", id, step, "")
	var body slotFillBody
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxSlotBodyBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil || dec.Decode(new(json.RawMessage)) != io.EOF {
		// The error of the decoder can quote the body, so it goes nowhere.
		writeFault(w, http.StatusBadRequest, faults.AdminMcpSlotValueInvalid)
		return
	}
	_, recent := h.recent.Check(r)
	plan, err := h.store.FillSlot(r.Context(), plans.SlotInput{
		Person: person, PlanID: id, Step: step, Secret: body.Secret, Reference: body.Reference, SignedInRecently: recent,
	})
	if err == nil {
		annotateSlot(r, "Agent plan credential entered", id, step, plan.Fingerprints[strconv.Itoa(step)])
	}
	h.answerSlot(w, r, plan, step, err)
}

// DeleteSlot deletes the value; the plan waits for one again.
func (h *Handler) DeleteSlot(w http.ResponseWriter, r *http.Request) {
	person, id, step, ok := h.slotCaller(w, r)
	if !ok {
		return
	}
	annotateSlot(r, "Agent plan credential removed", id, step, "")
	plan, err := h.store.EmptySlot(r.Context(), person, id, step)
	h.answerSlot(w, r, plan, step, err)
}

func annotateSlot(r *http.Request, action, id string, step int, fingerprint string) {
	name := id + " step " + strconv.Itoa(step+1)
	if fingerprint != "" {
		name += " " + fingerprint
	}
	audit.Annotate(r.Context(), audit.Annotation{Action: action, EntityType: slots.EntityType, EntityName: name})
}

type slotBody struct {
	Step           int        `json:"step"`
	Label          string     `json:"label"`
	Filled         bool       `json:"filled"`
	Reference      bool       `json:"reference"`
	TakesReference bool       `json:"takes_reference"`
	Fingerprint    string     `json:"fingerprint"`
	ChangedAt      *time.Time `json:"changed_at"`
}

func slotBodies(plan plans.Plan) []slotBody {
	list := make([]slotBody, 0, len(plan.Slots))
	for _, slot := range plan.Slots {
		list = append(list, slotBody{
			Step: slot.Step, Label: slot.Label, Filled: slot.Filled, Reference: slot.Reference, TakesReference: slot.TakesReference,
			Fingerprint: slot.Fingerprint, ChangedAt: slot.ChangedAt,
		})
	}
	return list
}

type slotPageBody struct {
	PlanID      string   `json:"plan_id"`
	State       string   `json:"state"`
	PlanSummary string   `json:"plan_summary"`
	StepSummary string   `json:"step_summary"`
	Danger      string   `json:"danger"`
	Slot        slotBody `json:"slot"`
	// OpenSlots are the steps whose slot is still empty.
	OpenSlots []int     `json:"open_slots"`
	ExpiresAt time.Time `json:"expires_at"`
}

func (h *Handler) answerSlot(w http.ResponseWriter, r *http.Request, plan plans.Plan, step int, err error) {
	if err != nil {
		h.fail(w, r, err)
		return
	}
	body := slotPageBody{PlanID: plan.ID, State: string(plan.State), PlanSummary: plan.Summary, OpenSlots: []int{}, ExpiresAt: plan.ExpiresAt}
	found := false
	for _, slot := range slotBodies(plan) {
		if slot.Step == step {
			body.Slot, found = slot, true
		}
		if !slot.Filled {
			body.OpenSlots = append(body.OpenSlots, slot.Step)
		}
	}
	if !found || step >= len(plan.Steps) {
		// The plan ended between the change and the read.
		h.fail(w, r, plans.ErrStale)
		return
	}
	body.StepSummary, body.Danger = plan.Steps[step].Summary, string(plan.Steps[step].Danger)
	writeJSON(w, http.StatusOK, body)
}
