package clientcontract

import (
	"fmt"
	"sort"
	"strings"
)

// Compare reports every way current breaks the promise recorded in locked.
// An empty result means current is the lock or an additive extension of it.
//
// The rules, side by side (ADR-0025 decision 6; API_CONTRACT.md "Client
// contract" repeats them for humans):
//
//	operation   removed, or no longer tagged `client`, unless it is
//	            named in info.x-elitea-client-retired                 breaking
//	parameter   removed; optional -> required; a new required one     breaking
//	request     body made required; a property removed; a property
//	            made required; a new required property                breaking
//	response    a status, media type, header or property removed;
//	            a required property made optional                      breaking
//	any schema  type or format changed; an enum member removed        breaking
//	nullable    request: nullable -> not; response: not -> nullable   breaking
//	request     an enum added where there was none; a minLength,
//	            maxLength, pattern, minimum, maximum, exclusive bound,
//	            minItems or maxItems added or tightened; a pattern
//	            changed                                               breaking
//
// Everything else — a new operation, an optional parameter or property, a new
// status, a new enum member, a looser request, a constraint on a response — is
// additive.
func Compare(locked, current *Surface) []string {
	var out []string
	keys := sortedKeys(locked.Operations)
	for _, key := range keys {
		was := locked.Operations[key]
		now, ok := current.Operations[key]
		if !ok {
			if current.Retired[key] != nil {
				continue // retired in the open: a reviewed line of the spec and the lock
			}
			out = append(out, fmt.Sprintf("%s (%s): the operation is gone or no longer tagged `client`; "+
				"to retire it on purpose, name it in info.%s with the version and the reason", key, was.OperationID, RetiredExtension))
			continue
		}
		c := &comparer{op: key}
		c.operation(was, now)
		out = append(out, c.problems...)
	}
	for _, key := range sortedKeys(locked.Retired) {
		if current.Retired[key] == nil {
			out = append(out, fmt.Sprintf("%s: the retirement was taken out of info.%s; a retirement is history and stays", key, RetiredExtension))
		}
	}
	for _, frameType := range sortedKeys(locked.Frames) {
		now, ok := current.Frames[frameType]
		if !ok {
			out = append(out, fmt.Sprintf("frame %s: removed from %s", frameType, FramesExtension))
			continue
		}
		c := &comparer{op: "frame " + frameType}
		c.shape("data", response, locked.Frames[frameType], now)
		out = append(out, c.problems...)
	}
	return out
}

type comparer struct {
	op       string
	problems []string
}

func (c *comparer) fail(where, format string, args ...any) {
	c.problems = append(c.problems, fmt.Sprintf("%s %s: %s", c.op, where, fmt.Sprintf(format, args...)))
}

// side says which way data flows through a schema.
type side int

const (
	request  side = iota // the client writes it
	response             // the client reads it
)

func (c *comparer) operation(was, now *Operation) {
	for _, key := range sortedKeys(was.Parameters) {
		wasParam := was.Parameters[key]
		nowParam, ok := now.Parameters[key]
		where := "parameter " + key
		if !ok {
			c.fail(where, "removed")
			continue
		}
		if !wasParam.Required && nowParam.Required {
			c.fail(where, "became required")
		}
		c.shape(where, request, wasParam.Schema, nowParam.Schema)
	}
	for _, key := range sortedKeys(now.Parameters) {
		if _, existed := was.Parameters[key]; !existed && now.Parameters[key].Required {
			c.fail("parameter "+key, "is new and required")
		}
	}

	switch {
	case was.RequestBody == nil && now.RequestBody != nil && now.RequestBody.Required:
		c.fail("request body", "is new and required")
	case was.RequestBody != nil && now.RequestBody == nil:
		c.fail("request body", "removed")
	case was.RequestBody != nil:
		if !was.RequestBody.Required && now.RequestBody.Required {
			c.fail("request body", "became required")
		}
		for _, media := range sortedKeys(was.RequestBody.Content) {
			nowShape, ok := now.RequestBody.Content[media]
			where := "request " + media
			if !ok {
				c.fail(where, "media type removed")
				continue
			}
			c.shape(where, request, was.RequestBody.Content[media], nowShape)
		}
	}

	for _, status := range sortedKeys(was.Responses) {
		wasResp := was.Responses[status]
		nowResp, ok := now.Responses[status]
		where := "response " + status
		if !ok {
			c.fail(where, "status removed")
			continue
		}
		for _, media := range sortedKeys(wasResp.Content) {
			nowShape, ok := nowResp.Content[media]
			if !ok {
				c.fail(where+" "+media, "media type removed")
				continue
			}
			c.shape(where+" "+media, response, wasResp.Content[media], nowShape)
		}
		for _, header := range sortedKeys(wasResp.Headers) {
			nowShape, ok := nowResp.Headers[header]
			if !ok {
				c.fail(where+" header "+header, "removed")
				continue
			}
			c.shape(where+" header "+header, response, wasResp.Headers[header], nowShape)
		}
	}
}

func (c *comparer) shape(where string, dir side, was, now *Shape) {
	if was == nil {
		return
	}
	if now == nil {
		c.fail(where, "schema removed")
		return
	}
	if was.Ref != "" || now.Ref != "" {
		// A recursion cut: the referenced schema is compared where it was
		// expanded, higher up the same walk.
		if was.Ref != now.Ref {
			c.fail(where, "recursive reference changed from %q to %q", was.Ref, now.Ref)
		}
		return
	}
	if was.Type != now.Type {
		c.fail(where, "type changed from %q to %q", was.Type, now.Type)
	}
	if was.Format != now.Format {
		c.fail(where, "format changed from %q to %q", was.Format, now.Format)
	}
	if dir == request && was.Nullable && !now.Nullable {
		c.fail(where, "no longer accepts null")
	}
	if dir == response && !was.Nullable && now.Nullable {
		c.fail(where, "may now be null")
	}
	// An enum that was LIFTED (no enum now) admits every value. That widens a
	// request, which is fine; on a response it is the unknown-value case the
	// contract already requires clients to tolerate. So only a member that a
	// still-closed enum dropped is breaking.
	if len(was.Enum) > 0 && len(now.Enum) > 0 {
		members := toSet(now.Enum)
		for _, value := range was.Enum {
			if !members[value] {
				c.fail(where, "enum member %q removed", value)
			}
		}
	}

	if dir == request {
		c.requestConstraints(where, was, now)
	}

	wasRequired := toSet(was.Required)
	nowRequired := toSet(now.Required)
	for _, name := range sortedKeys(was.Properties) {
		prop := where + "." + name
		nowProp, ok := now.Properties[name]
		if !ok {
			c.fail(prop, "property removed")
			continue
		}
		switch dir {
		case request:
			if !wasRequired[name] && nowRequired[name] {
				c.fail(prop, "became required")
			}
		case response:
			if wasRequired[name] && !nowRequired[name] {
				c.fail(prop, "is no longer guaranteed (required -> optional)")
			}
		}
		c.shape(prop, dir, was.Properties[name], nowProp)
	}
	if dir == request {
		for _, name := range sortedKeys(now.Properties) {
			if _, existed := was.Properties[name]; !existed && nowRequired[name] {
				c.fail(where+"."+name, "is a new required property")
			}
		}
	}
	if was.Open && !now.Open && dir == request {
		c.fail(where, "no longer admits keys it does not name")
	}

	if was.Items != nil {
		c.shape(where+"[]", dir, was.Items, now.Items)
	}

	// A locked alternative survives when an arm is identical to it or when
	// some arm compares clean against it under the same rules as any other
	// shape (an optional response property added to an error body, say).
	if len(was.OneOf) > 0 {
		if len(now.OneOf) < len(was.OneOf) {
			c.fail(where, "oneOf lost an alternative (%d -> %d)", len(was.OneOf), len(now.OneOf))
			return
		}
		nowArms := map[string]bool{}
		for _, arm := range now.OneOf {
			nowArms[canonical(arm)] = true
		}
		for i, arm := range was.OneOf {
			if !nowArms[canonical(arm)] && !c.armSurvives(where, dir, arm, now.OneOf) {
				c.fail(fmt.Sprintf("%s.oneOf[%d]", where, i), "alternative changed or removed")
			}
		}
	}
}

// armSurvives reports whether one of now's alternatives is a compatible
// evolution of the locked alternative was.
func (c *comparer) armSurvives(where string, dir side, was *Shape, now []*Shape) bool {
	for _, arm := range now {
		trial := &comparer{op: c.op}
		trial.shape(where, dir, was, arm)
		if len(trial.problems) == 0 {
			return true
		}
	}
	return false
}

// requestConstraints fails every way now admits fewer values than was: a
// request a shipped client builds within the old bounds must stay valid.
func (c *comparer) requestConstraints(where string, was, now *Shape) {
	if len(was.Enum) == 0 && len(now.Enum) > 0 {
		c.fail(where, "enum added %v (a free value is now restricted)", now.Enum)
	}
	if now.MinLength > was.MinLength {
		c.fail(where, "minLength raised from %d to %d", was.MinLength, now.MinLength)
	}
	if tighterUpper(was.MaxLength, now.MaxLength) {
		c.fail(where, "maxLength added or lowered (%s -> %s)", bound(was.MaxLength), bound(now.MaxLength))
	}
	if now.Pattern != "" && now.Pattern != was.Pattern {
		c.fail(where, "pattern added or changed (%q -> %q)", was.Pattern, now.Pattern)
	}
	if now.MinItems > was.MinItems {
		c.fail(where, "minItems raised from %d to %d", was.MinItems, now.MinItems)
	}
	if tighterUpper(was.MaxItems, now.MaxItems) {
		c.fail(where, "maxItems added or lowered (%s -> %s)", bound(was.MaxItems), bound(now.MaxItems))
	}
	if tighterNumber(was.Minimum, now.Minimum, was.ExclusiveMin, now.ExclusiveMin, true) {
		c.fail(where, "minimum added, raised or made exclusive")
	}
	if tighterNumber(was.Maximum, now.Maximum, was.ExclusiveMax, now.ExclusiveMax, false) {
		c.fail(where, "maximum added, lowered or made exclusive")
	}
}

func tighterUpper(was, now *uint64) bool {
	return now != nil && (was == nil || *now < *was)
}

func bound(value *uint64) string {
	if value == nil {
		return "none"
	}
	return fmt.Sprint(*value)
}

// tighterNumber reports whether a numeric bound now admits fewer values:
// added, moved inward, or the same value made exclusive.
func tighterNumber(was, now *float64, wasExclusive, nowExclusive, lower bool) bool {
	switch {
	case now == nil:
		return false
	case was == nil:
		return true
	case *now == *was:
		return nowExclusive && !wasExclusive
	case lower:
		return *now > *was
	default:
		return *now < *was
	}
}

func toSet(values []string) map[string]bool {
	out := make(map[string]bool, len(values))
	for _, value := range values {
		out[value] = true
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// CompareLocks checks a change's locks against the base branch's: every lock
// the base holds (by file name) must still exist, and the change's copy may
// only extend it. read returns the change's copy of one lock file.
func CompareLocks(base map[string][]byte, read func(name string) ([]byte, error)) []string {
	var out []string
	for _, name := range sortedKeys(base) {
		locked, err := Unmarshal(base[name])
		if err != nil {
			out = append(out, fmt.Sprintf("%s: the base branch's copy does not parse: %v", name, err))
			continue
		}
		data, err := read(name)
		if err != nil {
			out = append(out, fmt.Sprintf("%s: the base branch has this lock and this change removes it (%v)", name, err))
			continue
		}
		current, err := Unmarshal(data)
		if err != nil {
			out = append(out, fmt.Sprintf("%s: does not parse: %v", name, err))
			continue
		}
		if locked.ClientContract != current.ClientContract {
			if lockedMajor, _ := Major(locked.ClientContract); lockedMajor != "" {
				if currentMajor, _ := Major(current.ClientContract); currentMajor != lockedMajor {
					out = append(out, fmt.Sprintf("%s: records client_contract %q, the base has %q", name, current.ClientContract, locked.ClientContract))
				}
			}
		}
		for _, problem := range Compare(locked, current) {
			out = append(out, name+": "+problem)
		}
	}
	return out
}

// Summary is a one-line description of a surface, for test failure messages.
func Summary(surface *Surface) string {
	ids := make([]string, 0, len(surface.Operations))
	for _, key := range sortedKeys(surface.Operations) {
		ids = append(ids, surface.Operations[key].OperationID)
	}
	return fmt.Sprintf("client_contract %s, %d operations: %s", surface.ClientContract, len(ids), strings.Join(ids, ", "))
}
