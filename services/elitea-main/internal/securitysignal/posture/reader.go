package posture

import (
	"context"
	"log/slog"
	"sort"
	"sync"
)

// Reader reads the posture for the route and logs each source that cannot
// be read once per change: when it starts to fail, when its error text
// changes, and when it can be read again. Sources is called on every read,
// so a value that changes at run time (the store switch, the keys) is read
// as it is now.
type Reader struct {
	Sources func() Sources
	Logger  *slog.Logger

	mu   sync.Mutex
	last map[string]string
}

// Read answers the posture entries. It never fails: a source that cannot be
// read gives no entry.
func (r *Reader) Read(ctx context.Context) []Entry {
	if r == nil || r.Sources == nil {
		return nil
	}
	res := Read(ctx, r.Sources())
	r.logChanges(res.Unavailable)
	return res.Entries
}

func (r *Reader) logChanges(unavailable map[string]error) {
	now := make(map[string]string, len(unavailable))
	for source, err := range unavailable {
		now[source] = err.Error()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	logger := r.Logger
	if logger == nil {
		logger = slog.Default()
	}
	names := make([]string, 0, len(now)+len(r.last))
	for s := range now {
		names = append(names, s)
	}
	for s := range r.last {
		if _, ok := now[s]; !ok {
			names = append(names, s)
		}
	}
	sort.Strings(names)
	for _, source := range names {
		was, wasDown := r.last[source]
		is, isDown := now[source]
		switch {
		case isDown && (!wasDown || was != is):
			logger.Warn("security signal posture: a source cannot be read; its entries are left out", "source", source, "err", is)
		case wasDown && !isDown:
			logger.Info("security signal posture: a source can be read again", "source", source)
		}
	}
	r.last = now
}
