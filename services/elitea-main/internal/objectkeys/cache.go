package objectkeys

import (
	"container/list"
	"sync"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objcrypt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// cache holds unwrapped project keys: at most size, each until its own deadline.
// It gives out copies, and it overwrites a key when it lets go of it. A timer
// removes a key at its deadline also when nobody asks for it, because "no process
// holds the key after the TTL" is what the deletion of a project relies on.
type cache struct {
	size int

	mu      sync.Mutex
	entries map[objcrypt.KeyRef]*entry
	active  map[objectids.ProjectID]*entry // the key of new writes
	recent  *list.List                     // front: used last
	expiry  *list.List                     // front: expires first
	timer   *time.Timer
}

type entry struct {
	key      *objcrypt.ProjectKey
	deadline time.Time
	inRecent *list.Element
	inExpiry *list.Element
}

func newCache(size int) *cache {
	return &cache{
		size: size, entries: map[objcrypt.KeyRef]*entry{}, active: map[objectids.ProjectID]*entry{},
		recent: list.New(), expiry: list.New(),
	}
}

// get copies the key of ref, or gives nil.
func (c *cache) get(ref objcrypt.KeyRef) *objcrypt.ProjectKey {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.use(c.entries[ref])
}

// getActive copies the key that new writes of project use, or gives nil.
func (c *cache) getActive(project objectids.ProjectID) *objcrypt.ProjectKey {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.use(c.active[project])
}

func (c *cache) use(e *entry) *objcrypt.ProjectKey {
	if e == nil || !time.Now().Before(e.deadline) {
		return nil
	}
	clone, err := e.key.Clone()
	if err != nil {
		return nil
	}
	c.recent.MoveToFront(e.inRecent)
	return clone
}

// put stores a copy of key until deadline. forWrites says that the database
// named it the active version.
func (c *cache) put(key *objcrypt.ProjectKey, forWrites bool, deadline time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !time.Now().Before(deadline) {
		return
	}
	clone, err := key.Clone()
	if err != nil {
		return
	}
	c.remove(c.entries[key.Ref()])
	e := &entry{key: clone, deadline: deadline}
	e.inRecent = c.recent.PushFront(e)
	// Deadlines come nearly in order, so the place is at or near the back.
	after := c.expiry.Back()
	for after != nil && after.Value.(*entry).deadline.After(deadline) {
		after = after.Prev()
	}
	if after == nil {
		e.inExpiry = c.expiry.PushFront(e)
	} else {
		e.inExpiry = c.expiry.InsertAfter(e, after)
	}
	c.entries[key.Ref()] = e
	if forWrites {
		c.active[key.Ref().Project] = e
	}
	for len(c.entries) > c.size {
		c.remove(c.recent.Back().Value.(*entry))
	}
	c.schedule()
}

func (c *cache) remove(e *entry) {
	if e == nil {
		return
	}
	ref := e.key.Ref()
	c.recent.Remove(e.inRecent)
	c.expiry.Remove(e.inExpiry)
	delete(c.entries, ref)
	if c.active[ref.Project] == e {
		delete(c.active, ref.Project)
	}
	e.key.Destroy()
}

// schedule arms the timer for the key that expires first.
func (c *cache) schedule() {
	first := c.expiry.Front()
	if c.timer != nil || first == nil {
		return
	}
	c.timer = time.AfterFunc(time.Until(first.Value.(*entry).deadline), c.expire)
}

func (c *cache) expire() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.timer = nil
	now := time.Now()
	for first := c.expiry.Front(); first != nil && !now.Before(first.Value.(*entry).deadline); first = c.expiry.Front() {
		c.remove(first.Value.(*entry))
	}
	c.schedule()
}

// clear removes every key.
func (c *cache) clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
	for first := c.expiry.Front(); first != nil; first = c.expiry.Front() {
		c.remove(first.Value.(*entry))
	}
}
