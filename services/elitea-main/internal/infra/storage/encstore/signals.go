package encstore

import (
	"sync"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objcrypt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// signalEvery is the shortest time between two signals for the same project,
// class and reason.
const signalEvery = time.Minute

// signalLimitSize is how many keys the limiter remembers before it forgets the
// expired ones; a flood of projects cannot grow it without bound.
const signalLimitSize = 4096

type signalKey struct {
	project objectids.ProjectID
	class   objcrypt.DataClass
	reason  string
}

// signalLimit lets one signal per project, class and reason through in a minute.
type signalLimit struct {
	mu   sync.Mutex
	last map[signalKey]time.Time
}

func newSignalLimit() *signalLimit { return &signalLimit{last: map[signalKey]time.Time{}} }

func (l *signalLimit) allow(project objectids.ProjectID, class objcrypt.DataClass, reason string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	key := signalKey{project, class, reason}
	if at, ok := l.last[key]; ok && now.Sub(at) < signalEvery {
		return false
	}
	if len(l.last) >= signalLimitSize {
		for k, at := range l.last {
			if now.Sub(at) >= signalEvery {
				delete(l.last, k)
			}
		}
		if len(l.last) >= signalLimitSize {
			return false // a flood of keys: drop the signal, the counter still counts
		}
	}
	l.last[key] = now
	return true
}
