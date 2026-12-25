package repos

import (
	"reflect"
	"testing"

	dg "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/delegationgrant"
)

// The kind an edge is granted as follows its caller: an agent holds an agent
// tool, a pipeline whose YAML runs the attached agent from an Agent node holds
// a pipeline node, and a pipeline that only attaches it holds a pipeline child.
func TestGroupEdgesChoosesTheKindOfEachPair(t *testing.T) {
	t.Parallel()
	pairs, kinds, versions := groupEdges([]edgeCandidate{
		{callerID: na(20), callerVersionID: nv(201), calleeID: na(5), calleeVersionID: nv(51)},
		{callerID: na(10), callerVersionID: nv(101), calleeID: na(5), calleeVersionID: nv(51), pipeline: true, alias: "spec"},
		{callerID: na(11), callerVersionID: nv(111), calleeID: na(5), calleeVersionID: nv(51), pipeline: true},
		// Two versions of one pipeline: one runs the attachment from a node, the
		// other does not. The pair is a pipeline node edge.
		{callerID: na(12), callerVersionID: nv(121), calleeID: na(5), calleeVersionID: nv(51), pipeline: true},
		{callerID: na(12), callerVersionID: nv(122), calleeID: na(5), calleeVersionID: nv(52), pipeline: true, alias: "spec"},
	})
	if want := []edgePair{{na(10), na(5)}, {na(11), na(5)}, {na(12), na(5)}, {na(20), na(5)}}; !reflect.DeepEqual(pairs, want) {
		t.Fatalf("pairs = %v, want %v in a stable order", pairs, want)
	}
	for pair, kind := range map[edgePair]dg.EdgeKind{
		{na(10), na(5)}: dg.EdgePipelineNode, {na(11), na(5)}: dg.EdgePipelineChild, {na(12), na(5)}: dg.EdgePipelineNode, {na(20), na(5)}: dg.EdgeAgentTool,
	} {
		if kinds[pair] != kind {
			t.Errorf("pair %v: kind %s, want %s", pair, kinds[pair], kind)
		}
	}
	if len(versions[edgePair{na(12), na(5)}]) != 2 {
		t.Fatalf("both versions of a pair are compared: %+v", versions[edgePair{na(12), na(5)}])
	}
}
