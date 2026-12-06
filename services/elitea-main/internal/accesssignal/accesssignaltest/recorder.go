// Package accesssignaltest records the access refusals a handler hands to
// its signal sink, for producer tests.
package accesssignaltest

import (
	"net/http"
	"reflect"
	"strings"
	"sync"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
)

// Recorder is a Sink that keeps every refusal. Safe for concurrent use.
type Recorder struct {
	mu  sync.Mutex
	got []accesssignal.Refusal
}

// AccessRefused records r.
func (r *Recorder) AccessRefused(refusal accesssignal.Refusal) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.got = append(r.got, refusal)
}

// Refusals is a copy of what was recorded.
func (r *Recorder) Refusals() []accesssignal.Refusal {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]accesssignal.Refusal(nil), r.got...)
}

// Reset forgets what was recorded.
func (r *Recorder) Reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.got = nil
}

// Wrap puts sink on every request of next, with clientKey as the
// request's client key ("" for none), as the composition root does.
func Wrap(next http.Handler, sink accesssignal.Sink, clientKey string) http.Handler {
	var key accesssignal.ClientKeyFunc
	if clientKey != "" {
		key = func(*http.Request) (string, bool) { return clientKey, true }
	}
	return accesssignal.Middleware(sink, key)(next)
}

// FieldsHolding names every string field of refusals (Permissions included)
// that contains one of needles, as "<field> holds <needle>": the hostile
// input tests of the producers assert it is empty. An empty needle is
// skipped.
func FieldsHolding(refusals []accesssignal.Refusal, needles ...string) []string {
	var out []string
	for _, refusal := range refusals {
		v := reflect.ValueOf(refusal)
		for n := 0; n < v.NumField(); n++ {
			name := v.Type().Field(n).Name
			var values []string
			switch f := v.Field(n); f.Kind() {
			case reflect.String:
				values = []string{f.String()}
			case reflect.Slice:
				if f.Type().Elem().Kind() == reflect.String {
					for k := 0; k < f.Len(); k++ {
						values = append(values, f.Index(k).String())
					}
				}
			}
			for _, value := range values {
				for _, needle := range needles {
					if needle != "" && strings.Contains(value, needle) {
						out = append(out, name+" holds "+needle)
					}
				}
			}
		}
	}
	return out
}
