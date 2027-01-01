// Package discoveryoff holds the item setting "Auto-discovery" of an agent
// version, a pipeline version and a toolkit (ADR-0080).
//
// The setting is the meta key discovery_off. An item without the key is
// findable by a chat's Auto-discovery. Only its own switch route writes the
// key: a general save of the item keeps the stored value, whatever the client
// sends. The key says nothing about attaching the item by hand.
package discoveryoff

// MetaKey is the meta key of the setting.
const MetaKey = "discovery_off"

// Off reads the setting from a meta. Absent, null and false mean on. Every
// other stored value counts as off, so a value that is not a boolean cannot
// make an item findable by mistake.
func Off(meta map[string]any) bool {
	raw, present := meta[MetaKey]
	if !present || raw == nil {
		return false
	}
	if flag, isBool := raw.(bool); isBool {
		return flag
	}
	return true
}

// Set writes the setting into a meta: the key true when off, no key when on.
// A nil meta stays nil when the item stays on.
func Set(meta map[string]any, off bool) map[string]any {
	if !off {
		delete(meta, MetaKey)
		return meta
	}
	if meta == nil {
		meta = map[string]any{}
	}
	meta[MetaKey] = true
	return meta
}

// Drop removes the key from a meta a client sent: a general save does not
// write it.
func Drop(meta map[string]any) {
	delete(meta, MetaKey)
}

// Keep puts the stored value back into a meta a path writes whole: the stored
// value, or no key when the item had none.
func Keep(meta, stored map[string]any) {
	if Off(stored) {
		meta[MetaKey] = true
		return
	}
	delete(meta, MetaKey)
}
