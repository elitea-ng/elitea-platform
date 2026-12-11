package account

// credential_change.go — the cache drops that elitea-main's credential change
// events cause (issue #3515).
//
// elitea-main publishes one content-free event on
// natsconn.CredentialChangeSubject after it commits a change of an
// ai_credentials row or of a project vault. The gateway drops the cache
// entries the event names, so the next request asks elitea-main again. The
// events are core NATS and at most once: the cache TTL stays the backstop for
// a lost event.
//
// An entry is matched on its kind and its row (owner project, configuration
// id) only. The grant project that fetched the entry, and any other part of
// the key, do not matter: a change of the row makes every copy stale.

import (
	"strconv"

	"github.com/elitea-ng/elitea-platform/libs/go/natsconn"
)

// ApplyCredentialChange drops the cache entries that change names:
//
//   - a row event drops every entry of that row;
//   - a vault event drops every row entry of that owner project, because a
//     row can name any secret of its owner's vault;
//   - a vault event of the public project also drops every guardrail secret,
//     because guardrail secrets resolve from the public project's vault. When
//     the public project is not known, every vault event drops them.
//
// It returns the number of entries it dropped.
func (r *RemoteResolver) ApplyCredentialChange(change natsconn.CredentialChange) int {
	if r == nil || !change.Valid() {
		return 0
	}
	owner := strconv.FormatInt(change.OwnerProjectID, 10)
	if change.ConfigurationID != "" {
		return r.cache.dropMatching(func(k cacheKey) bool {
			return k.kind == kindRow && k.a == owner && k.b == change.ConfigurationID
		})
	}
	guardrails := r.publicProjectID == 0 || r.publicProjectID == change.OwnerProjectID
	return r.cache.dropMatching(func(k cacheKey) bool {
		return (k.kind == kindRow && k.a == owner) || (guardrails && k.kind == kindGuardrail)
	})
}

// FlushCredentialCache drops every entry. The subscriber calls it when its
// NATS connection comes back, because events can be lost while it is down.
// It returns the number of entries it dropped.
func (r *RemoteResolver) FlushCredentialCache() int {
	if r == nil {
		return 0
	}
	return r.cache.dropMatching(func(cacheKey) bool { return true })
}

// dropMatching removes every entry whose key match accepts and returns how
// many it removed.
func (c *credentialCache) dropMatching(match func(cacheKey) bool) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	dropped := 0
	for el := c.order.Front(); el != nil; {
		next := el.Next()
		if entry, _ := el.Value.(*cacheEntry); entry != nil && match(entry.key) {
			c.removeLocked(el)
			dropped++
		}
		el = next
	}
	return dropped
}
