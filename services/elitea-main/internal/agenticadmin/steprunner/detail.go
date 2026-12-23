package steprunner

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// The audit row of a read tool call carries the tool (Event.Tool), and in the
// entity columns the view, a hash of the arguments and the number of results:
// never a body, never an argument value.
const (
	// EntityTypeRead is the entity type of the row of a read tool call.
	EntityTypeRead = "admin_read"
	// EntityTypePlan is the entity type of the row of a plan call or of a
	// plan step; its entity name is PlanRef.detail.
	EntityTypePlan = "admin_plan"
	// EntityTypeRefusal is the entity type of the row of a refused call; its
	// entity name is the refusal code.
	EntityTypeRefusal = "admin_refusal"
)

// ReadDetail is what the row of a read tool call says about the call.
type ReadDetail struct {
	// View is the view the tool read: a console item or a group.
	View string
	// ArgsHash is a hash of the canonical arguments.
	ArgsHash string
	// Count is the number of results.
	Count int
}

// ArgsHash hashes the arguments in their canonical JSON form, so the same
// call hashes the same whatever the key order or spacing. An empty argument
// object and no arguments hash alike. The hash is shortened to 16 hex digits:
// it names a call, it does not protect a secret, and no argument is ever
// stored beside it.
func ArgsHash(arguments json.RawMessage) string {
	canonical := []byte("{}")
	if len(strings.TrimSpace(string(arguments))) > 0 {
		var value any
		if err := json.Unmarshal(arguments, &value); err == nil {
			if value == nil {
				value = map[string]any{}
			}
			// encoding/json sorts map keys.
			if encoded, err := json.Marshal(value); err == nil {
				canonical = encoded
			}
		} else {
			canonical = arguments
		}
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:8])
}

// String is the entity name of the row.
func (d ReadDetail) String() string {
	return fmt.Sprintf("view=%s args=%s count=%d", d.View, d.ArgsHash, d.Count)
}

// ParseReadDetail reads an entity name written by String.
func ParseReadDetail(name string) (ReadDetail, bool) {
	var detail ReadDetail
	fields := strings.Fields(name)
	if len(fields) != 3 {
		return detail, false
	}
	view, ok1 := strings.CutPrefix(fields[0], "view=")
	hash, ok2 := strings.CutPrefix(fields[1], "args=")
	count, ok3 := strings.CutPrefix(fields[2], "count=")
	n, err := strconv.Atoi(count)
	if !ok1 || !ok2 || !ok3 || err != nil {
		return detail, false
	}
	return ReadDetail{View: view, ArgsHash: hash, Count: n}, true
}

// detail is the entity name of a plan row: the plan id, the operation and, for
// a step, its index and registered kind. Never an input of the step.
func (p *PlanRef) detail(count int) string {
	if p.Op == OpStep || p.Op == OpSlot {
		return fmt.Sprintf("plan=%s op=%s step=%d kind=%s", p.ID, p.Op, p.Index, p.Kind)
	}
	return fmt.Sprintf("plan=%s op=%s count=%d", p.ID, p.Op, count)
}
