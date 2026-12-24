package applicationcomposition_test

import (
	"context"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applicationcomposition"
)

// Issue 3542: the tool pickers read each candidate's own agent tiers and
// disable the ones an attach would refuse. The answer agrees with Check: a
// candidate of SubtreeTiers t attached under a root fits when 1 + t is within
// MaxAgentTiers, and Check refuses exactly the rest.
func TestSubtreeTiersAgreeWithTheAttachCheck(t *testing.T) {
	source := agentChain(applicationcomposition.MaxAgentTiers)
	// 101 is a pipeline whose Agent node runs Agent 2 (a chain of MaxAgentTiers-1).
	source[101] = pipeline("Flow", 2)
	// 102 is a pipeline with no agents.
	source[102] = pipeline("Empty")
	// 201.. is a chain one past the limit: Check refuses it as a root.
	for n, version := range agentChain(applicationcomposition.MaxAgentTiers + 1) {
		attachments := make([]applicationcomposition.Attachment, 0, len(version.Attachments))
		for _, attachment := range version.Attachments {
			attachments = append(attachments, applicationcomposition.Attachment{Alias: attachment.Alias, Identity: id(200 + attachment.Identity.VersionID.Int64())})
		}
		version.Attachments = attachments
		source[200+n] = version
	}

	// 301 reaches itself: refused for a cycle, not for its tiers.
	source[301] = agent("Self", 301)

	ids := []applicationcomposition.Identity{id(1), id(2), id(101), id(102), id(201), id(999), id(301)}
	tiers, err := applicationcomposition.SubtreeTiers(context.Background(), source, ids)
	if err != nil {
		t.Fatal(err)
	}
	want := []int{
		applicationcomposition.MaxAgentTiers,     // the full chain
		applicationcomposition.MaxAgentTiers - 1, // one below its top
		applicationcomposition.MaxAgentTiers - 1, // a pipeline uses no tier of its own
		0,                                        // an empty pipeline
		applicationcomposition.MaxAgentTiers,     // refused for its tiers: reported at the limit
		applicationcomposition.UnknownTiers,      // unreadable: left to the attach check
		applicationcomposition.UnknownTiers,      // refused for another bound: left to the attach check
	}
	for i := range want {
		if tiers[i] != want[i] {
			t.Fatalf("SubtreeTiers = %v, want %v", tiers, want)
		}
	}

	// The gate the pickers apply is the attach check's own answer.
	for i, candidate := range ids[:5] {
		host := applicationcomposition.Version{Kind: applicationcomposition.KindPipeline, Name: "Host",
			Attachments: []applicationcomposition.Attachment{{Alias: "c", Identity: candidate}},
			AgentNodes:  []applicationcomposition.AgentNode{{ID: "n", Alias: "c"}}}
		err := applicationcomposition.Check(context.Background(), source, id(900), &host)
		fits := 1+tiers[i] <= applicationcomposition.MaxAgentTiers
		if refused := applicationcomposition.Refusal(err) != nil; refused == fits {
			t.Fatalf("candidate %d: tiers %d, fits %v, but the attach check answered %v", i, tiers[i], fits, err)
		}
	}
}
