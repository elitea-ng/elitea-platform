package turntaking

import (
	"encoding/json"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// handCases is testdata/hand_cases.json, the fixture the cloud listener's
// repository and the desktop's handLocalFloor run too (issue 3063).
type handCases struct {
	Cases []struct {
		Name      string   `json:"name"`
		First     uint64   `json:"first"`
		Routed    []uint64 `json:"routed"`
		LocalOnly bool     `json:"local_only"`
		Consults  []struct {
			From uint64 `json:"from"`
			To   uint64 `json:"to"`
		} `json:"consults"`
		Steps []struct {
			From uint64   `json:"from"`
			To   []uint64 `json:"to"`
		} `json:"steps"`
		Want struct {
			HandedTo []uint64 `json:"handed_to"`
			Stopped  string   `json:"stopped"`
			Limit    int      `json:"limit"`
		} `json:"want"`
	} `json:"cases"`
}

// The fixture names its agents by their place: 1, 2 and 3.
func agentOf(place uint64) objectids.ParticipantID {
	return objectids.ParticipantIDFromTestNumber(place)
}

func agentsOf(places []uint64) []objectids.ParticipantID {
	ids := make([]objectids.ParticipantID, 0, len(places))
	for _, place := range places {
		ids = append(ids, agentOf(place))
	}
	return ids
}

var fixtureAgents = []Agent{{objectids.ParticipantIDFromTestNumber(1), "Ada"}, {objectids.ParticipantIDFromTestNumber(2), "Bo"}, {objectids.ParticipantIDFromTestNumber(3), "Cy"}}

func TestHandCasesFixture(t *testing.T) {
	raw, err := os.ReadFile("testdata/hand_cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture handCases
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Cases) < 8 {
		t.Fatalf("the fixture has %d cases", len(fixture.Cases))
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			exchange := Exchange{First: agentOf(c.First)}
			for _, to := range c.Routed {
				exchange.Turns = append(exchange.Turns, Turn{To: agentOf(to)})
			}
			for _, consult := range c.Consults {
				exchange.Consults = append(exchange.Consults, Turn{From: agentOf(consult.From), To: agentOf(consult.To)})
			}
			stopped := ""
			var last HandOutcome
			for _, step := range c.Steps {
				last = DecideHand(exchange, stopped, fixtureAgents, agentOf(step.From), agentsOf(step.To), "over to you")
				for _, to := range last.Handed {
					exchange.Turns = append(exchange.Turns, Turn{From: agentOf(step.From), To: to})
				}
				if last.StopText != "" {
					stopped = last.Stopped
				}
			}
			if !slices.Equal(last.Handed, agentsOf(c.Want.HandedTo)) || last.Stopped != c.Want.Stopped {
				t.Fatalf("outcome = %+v, want %+v", last, c.Want)
			}
			if c.Want.Limit > 0 && !strings.Contains(last.StopText, strconv.Itoa(c.Want.Limit)) {
				t.Fatalf("stop text %q does not name the limit %d", last.StopText, c.Want.Limit)
			}
			if c.Want.Limit == 0 && last.StopText != "" {
				t.Fatalf("a stopped exchange posted again: %q", last.StopText)
			}
		})
	}
}

// A consult is one hop and one exchange of its pair, never a turn.
func TestHandCountsConsultsAsHopsNotTurns(t *testing.T) {
	exchange := Exchange{First: objectids.ParticipantIDFromTestNumber(1), Consults: []Turn{{From: objectids.ParticipantIDFromTestNumber(1), To: objectids.ParticipantIDFromTestNumber(2)}, {From: objectids.ParticipantIDFromTestNumber(1), To: objectids.ParticipantIDFromTestNumber(2)}}}
	decision, err := Hand(exchange, objectids.ParticipantIDFromTestNumber(1), []objectids.ParticipantID{objectids.ParticipantIDFromTestNumber(2)}, []objectids.ParticipantID{objectids.ParticipantIDFromTestNumber(1), objectids.ParticipantIDFromTestNumber(2)})
	if err != nil || !slices.Equal(decision.Handed, []objectids.ParticipantID{objectids.ParticipantIDFromTestNumber(2)}) {
		t.Fatalf("decision = %+v, %v", decision, err)
	}
	exchange.Consults = append(exchange.Consults, Turn{From: objectids.ParticipantIDFromTestNumber(2), To: objectids.ParticipantIDFromTestNumber(1)})
	decision, err = Hand(exchange, objectids.ParticipantIDFromTestNumber(1), []objectids.ParticipantID{objectids.ParticipantIDFromTestNumber(2)}, []objectids.ParticipantID{objectids.ParticipantIDFromTestNumber(1), objectids.ParticipantIDFromTestNumber(2)})
	if err != nil || decision.Stopped != StopPairs || decision.Limit != MaxPairExchanges {
		t.Fatalf("decision = %+v, %v", decision, err)
	}
	// A malformed pair counts nothing.
	decision, _ = Hand(Exchange{First: objectids.ParticipantIDFromTestNumber(1), Consults: []Turn{{From: objectids.ParticipantID{}, To: objectids.ParticipantIDFromTestNumber(2)}}}, objectids.ParticipantIDFromTestNumber(1), []objectids.ParticipantID{objectids.ParticipantIDFromTestNumber(2)}, []objectids.ParticipantID{objectids.ParticipantIDFromTestNumber(1), objectids.ParticipantIDFromTestNumber(2)})
	if decision.Stopped != "" {
		t.Fatalf("decision = %+v", decision)
	}
}

func TestDecideHandTexts(t *testing.T) {
	if out := DecideHand(Exchange{First: objectids.ParticipantIDFromTestNumber(1)}, "", fixtureAgents, objectids.ParticipantIDFromTestNumber(1), []objectids.ParticipantID{objectids.ParticipantIDFromTestNumber(2)}, ""); len(out.Handed) != 0 ||
		!strings.Contains(out.Message, "say what you need") {
		t.Fatalf("empty message = %+v", out)
	}
	if out := DecideHand(Exchange{First: objectids.ParticipantIDFromTestNumber(1)}, "", fixtureAgents, objectids.ParticipantIDFromTestNumber(1), []objectids.ParticipantID{objectids.ParticipantIDFromTestNumber(2)}, strings.Repeat("x", MaxHandMessageBytes+1)); len(out.Handed) != 0 ||
		!strings.Contains(out.Message, "longer than 4000") {
		t.Fatalf("long message = %+v", out)
	}
	if out := DecideHand(Exchange{First: objectids.ParticipantIDFromTestNumber(1)}, "", fixtureAgents, objectids.ParticipantIDFromTestNumber(1), []objectids.ParticipantID{objectids.ParticipantIDFromTestNumber(2), objectids.ParticipantIDFromTestNumber(3), objectids.ParticipantIDFromTestNumber(1), objectids.ParticipantIDFromTestNumber(9), objectids.ParticipantIDFromTestNumber(8)}, "x"); !strings.Contains(out.Message, "at most 4") {
		t.Fatalf("too many = %+v", out)
	}
	if out := DecideHand(Exchange{First: objectids.ParticipantIDFromTestNumber(1)}, StopHops, fixtureAgents, objectids.ParticipantIDFromTestNumber(1), []objectids.ParticipantID{objectids.ParticipantIDFromTestNumber(2)}, "x"); out.Stopped != StopHops || out.StopText != "" {
		t.Fatalf("already stopped = %+v", out)
	}
}

// The floor's return is a turn of the agent it returns to and no hand-off,
// and handing the floor to that agent queues no turn (issue 3931).
func TestHandWithTheFloorsReturn(t *testing.T) {
	agents := []objectids.ParticipantID{objectids.ParticipantIDFromTestNumber(1), objectids.ParticipantIDFromTestNumber(2), objectids.ParticipantIDFromTestNumber(3)}
	asked := Exchange{First: objectids.ParticipantIDFromTestNumber(1), Turns: []Turn{{From: objectids.ParticipantIDFromTestNumber(1), To: objectids.ParticipantIDFromTestNumber(2)}, {From: objectids.ParticipantIDFromTestNumber(1), To: objectids.ParticipantIDFromTestNumber(1)}}, Owed: []objectids.ParticipantID{objectids.ParticipantIDFromTestNumber(1)}}
	decision, err := Hand(asked, objectids.ParticipantIDFromTestNumber(2), []objectids.ParticipantID{objectids.ParticipantIDFromTestNumber(1)}, agents)
	if err != nil || decision.Stopped != "" || !slices.Equal(decision.Handed, []objectids.ParticipantID{objectids.ParticipantIDFromTestNumber(1)}) {
		t.Fatalf("handing the floor back = %+v, %v", decision, err)
	}
	if FloorReturns(asked, objectids.ParticipantIDFromTestNumber(2), []objectids.ParticipantID{objectids.ParticipantIDFromTestNumber(1)}) {
		t.Fatal("handing the floor back asked for a return")
	}
	if !FloorReturns(asked, objectids.ParticipantIDFromTestNumber(2), []objectids.ParticipantID{objectids.ParticipantIDFromTestNumber(3), objectids.ParticipantIDFromTestNumber(1)}) || !FloorReturns(asked, objectids.ParticipantIDFromTestNumber(1), []objectids.ParticipantID{objectids.ParticipantIDFromTestNumber(3)}) {
		t.Fatal("an agent that asked a peer gets no return")
	}
	// Agent 1 took its return: no guard refuses its hand-off, but the floor
	// cannot return, so the cloud refuses it (storage.DecideHandFloor).
	taken := Exchange{First: objectids.ParticipantIDFromTestNumber(1), Turns: asked.Turns}
	decision, err = Hand(taken, objectids.ParticipantIDFromTestNumber(1), []objectids.ParticipantID{objectids.ParticipantIDFromTestNumber(3)}, agents)
	if err != nil || !slices.Equal(decision.Handed, []objectids.ParticipantID{objectids.ParticipantIDFromTestNumber(3)}) || FloorReturns(taken, objectids.ParticipantIDFromTestNumber(1), decision.Handed) {
		t.Fatalf("after the return = %+v, %v", decision, err)
	}
	if decision, _ = Hand(taken, objectids.ParticipantIDFromTestNumber(2), []objectids.ParticipantID{objectids.ParticipantIDFromTestNumber(1)}, agents); decision.Stopped != StopAgentTurns {
		t.Fatalf("a third turn = %+v", decision)
	}
	// Two hand-offs and four returns are two hops, not six.
	pair := Exchange{First: objectids.ParticipantIDFromTestNumber(9), Turns: []Turn{{From: objectids.ParticipantIDFromTestNumber(1), To: objectids.ParticipantIDFromTestNumber(2)}, {From: objectids.ParticipantIDFromTestNumber(1), To: objectids.ParticipantIDFromTestNumber(1)}, {From: objectids.ParticipantIDFromTestNumber(2), To: objectids.ParticipantIDFromTestNumber(2)}, {From: objectids.ParticipantIDFromTestNumber(3), To: objectids.ParticipantIDFromTestNumber(3)}, {From: objectids.ParticipantIDFromTestNumber(2), To: objectids.ParticipantIDFromTestNumber(1)}, {From: objectids.ParticipantIDFromTestNumber(9), To: objectids.ParticipantIDFromTestNumber(9)}}}
	if decision, _ = Hand(pair, objectids.ParticipantIDFromTestNumber(1), []objectids.ParticipantID{objectids.ParticipantIDFromTestNumber(3)}, agents); decision.Stopped != "" {
		t.Fatalf("returns counted as hops: %+v", decision)
	}
}
