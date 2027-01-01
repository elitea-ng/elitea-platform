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

// signalState is what the limiter remembers of one key: when the last signal was
// sent, and how many were held back since.
type signalState struct {
	at         time.Time
	suppressed int
}

// signalLimit lets one signal per project, class and reason through in a minute.
// The signals it holds back are counted and told with the next one that goes, so a
// reader of the ledger sees that there were more.
type signalLimit struct {
	mu   sync.Mutex
	last map[signalKey]signalState
}

func newSignalLimit() *signalLimit { return &signalLimit{last: map[signalKey]signalState{}} }

// allow says whether a signal goes now, and how many were held back since the last
// one that went.
func (l *signalLimit) allow(project objectids.ProjectID, class objcrypt.DataClass, reason string, now time.Time) (bool, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	key := signalKey{project, class, reason}
	state, known := l.last[key]
	if known && now.Sub(state.at) < signalEvery {
		state.suppressed++
		l.last[key] = state
		return false, 0
	}
	if !known && len(l.last) >= signalLimitSize {
		for k, found := range l.last {
			if now.Sub(found.at) >= signalEvery && found.suppressed == 0 {
				delete(l.last, k)
			}
		}
		if len(l.last) >= signalLimitSize {
			return false, 0 // a flood of keys: drop the signal, the counter still counts
		}
	}
	l.last[key] = signalState{at: now}
	return true, state.suppressed
}
