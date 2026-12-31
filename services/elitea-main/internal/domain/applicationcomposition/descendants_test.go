package applicationcomposition_test

import (
	"context"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applicationcomposition"
)

// wideTree is a root (number 1) with n agents attached directly, numbered 2..n+1.
func wideTree(n int) fakeSource {
	source := fakeSource{}
	children := make([]int64, 0, n)
	for i := 0; i < n; i++ {
		children = append(children, int64(i+2))
		source[int64(i+2)] = agent("child")
	}
	source[1] = agent("root", children...)
	return source
}

// The limit of the walk is far above what a composition the check accepts can
// hold, so no tree that starts is refused for being large.
func TestDescendantsLimitIsAboveWhatTheCheckAdmits(t *testing.T) {
	if applicationcomposition.MaxDescendants <= applicationcomposition.MaxApplicationHops ||
		applicationcomposition.MaxDescendants <= applicationcomposition.MaxEdgeTraversals {
		t.Fatalf("the walk limit %d must exceed the check's hop and edge limits", applicationcomposition.MaxDescendants)
	}
}

func TestDescendantsIsCompleteAtTheCheckLimitAndAtItsOwn(t *testing.T) {
	for _, n := range []int{0, applicationcomposition.MaxApplicationHops, applicationcomposition.MaxDescendants} {
		found, ok, err := applicationcomposition.Descendants(context.Background(), wideTree(n), id(1))
		if err != nil || !ok || len(found) != n {
			t.Fatalf("%d attached agents: found %d, complete %v, err %v", n, len(found), ok, err)
		}
	}
}

func TestDescendantsReportsAnIncompleteListPastItsLimit(t *testing.T) {
	_, ok, err := applicationcomposition.Descendants(context.Background(), wideTree(applicationcomposition.MaxDescendants+1), id(1))
	if err != nil || ok {
		t.Fatalf("past the limit the list must be reported incomplete: complete %v, err %v", ok, err)
	}
}

func TestDescendantsFollowsDepthAndSkipsCyclesAndShared(t *testing.T) {
	// 1 -> 2 -> 4, 1 -> 3 -> 4 (shared), 4 -> 1 (cycle back to the root, left out).
	source := fakeSource{1: agent("r", 2, 3), 2: agent("a", 4), 3: agent("b", 4), 4: agent("c", 1)}
	found, ok, err := applicationcomposition.Descendants(context.Background(), source, id(1))
	if err != nil || !ok || len(found) != 3 {
		t.Fatalf("got %v, complete %v, err %v", found, ok, err)
	}
}
