package storage

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/turntaking"
)

// fakeHandFloorSink answers a fixed run and exchange and records the write.
type fakeHandFloorSink struct {
	run      HandFloorRun
	runErr   error
	view     FloorExchangeView
	writes   []FloorHandWrite
	applyErr error
}

func (f *fakeHandFloorSink) ResolveHandFloorRun(context.Context, objectids.ProjectID, string, uint64) (HandFloorRun, error) {
	return f.run, f.runErr
}

func (f *fakeHandFloorSink) HandFloorInExchange(
	_ context.Context, _ HandFloorRun, decide func(FloorExchangeView) (FloorHandWrite, error),
) error {
	if f.applyErr != nil {
		return f.applyErr
	}
	write, err := decide(f.view)
	if err != nil {
		return err
	}
	f.writes = append(f.writes, write)
	return nil
}

func handFloorService(t *testing.T, sink *fakeHandFloorSink) *RuntimeHandFloorService {
	t.Helper()
	authorizer := agentRuntimeContextAuthorizerFunc(func(context.Context, ContentClaim) (RuntimeContextAuthorization, error) {
		return RuntimeContextAuthorization{ResourceProjectID: objectids.ProjectIDFromTestNumber(7), ActorID: "00000000-0000-0000-0000-000000000003", ConversationID: "c-1"}, nil
	})
	service, err := NewRuntimeHandFloorService(authorizer, sink)
	if err != nil {
		t.Fatal(err)
	}
	return service
}

func handFloorSink() *fakeHandFloorSink {
	return &fakeHandFloorSink{
		run: HandFloorRun{ProjectID: objectids.ProjectIDFromTestNumber(7), ExecutionID: "e-1", ConversationUUID: "c-1", ParticipantID: objectids.ParticipantIDFromTestNumber(21)},
		view: FloorExchangeView{
			Exchange: turntaking.Exchange{First: objectids.ParticipantIDFromTestNumber(21)},
			Agents: []agentexecutionapp.FloorAgent{
				{ParticipantID: objectids.ParticipantIDFromTestNumber(21), Name: "Ada"}, {ParticipantID: objectids.ParticipantIDFromTestNumber(22), Name: "Bo"}, {ParticipantID: objectids.ParticipantIDFromTestNumber(23), Name: "Cy"},
			},
		},
	}
}

var handFloorClaim = ContentClaim{ExecutionID: "e-1", Generation: 1}

func TestHandFloorQueuesTheHandedAgents(t *testing.T) {
	sink := handFloorSink()
	result, err := handFloorService(t, sink).Hand(context.Background(), handFloorClaim,
		RuntimeHandFloorRequest{ParticipantIDs: []objectids.ParticipantID{objectids.ParticipantIDFromTestNumber(23), objectids.ParticipantIDFromTestNumber(22)}, Message: "  please review  "})
	if err != nil {
		t.Fatal(err)
	}
	if result.SchemaVersion != RuntimeHandFloorSchemaVersion || result.Stopped != "" || len(result.HandedTo) != 2 ||
		result.HandedTo[0].ParticipantID != objectids.ParticipantIDFromTestNumber(23) || result.HandedTo[0].Name != "Cy" || result.Message == "" {
		t.Fatalf("result = %+v", result)
	}
	if len(sink.writes) != 1 || len(sink.writes[0].Queue) != 2 || sink.writes[0].Message != "please review" ||
		sink.writes[0].Stop != "" {
		t.Fatalf("writes = %+v", sink.writes)
	}
}

func TestHandFloorGuardStopsTheExchange(t *testing.T) {
	sink := handFloorSink()
	// Bo already took two turns for this message.
	sink.view.Exchange.Turns = []turntaking.Turn{{From: objectids.ParticipantIDFromTestNumber(21), To: objectids.ParticipantIDFromTestNumber(22)}, {From: objectids.ParticipantIDFromTestNumber(23), To: objectids.ParticipantIDFromTestNumber(22)}}
	result, err := handFloorService(t, sink).Hand(context.Background(), handFloorClaim,
		RuntimeHandFloorRequest{ParticipantIDs: []objectids.ParticipantID{objectids.ParticipantIDFromTestNumber(22)}, Message: "again"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Stopped != turntaking.StopAgentTurns || len(result.HandedTo) != 0 ||
		!strings.Contains(result.Message, "Bo already took 2 turns") {
		t.Fatalf("result = %+v", result)
	}
	if len(sink.writes) != 1 || sink.writes[0].Stop != turntaking.StopAgentTurns || len(sink.writes[0].Queue) != 0 ||
		!strings.HasPrefix(sink.writes[0].StopText, "Loop guard stopped the exchange") {
		t.Fatalf("writes = %+v", sink.writes)
	}
}

func TestHandFloorInvalidCallHandsNothing(t *testing.T) {
	sink := handFloorSink()
	service := handFloorService(t, sink)
	for _, request := range []RuntimeHandFloorRequest{
		{ParticipantIDs: []objectids.ParticipantID{objectids.ParticipantIDFromTestNumber(21)}, Message: "me"},
		{ParticipantIDs: []objectids.ParticipantID{objectids.ParticipantIDFromTestNumber(99)}, Message: "who"},
		{ParticipantIDs: []objectids.ParticipantID{objectids.ParticipantIDFromTestNumber(22)}, Message: "   "},
		{ParticipantIDs: []objectids.ParticipantID{objectids.ParticipantIDFromTestNumber(22)}, Message: strings.Repeat("x", turntaking.MaxHandMessageBytes+1)},
	} {
		result, err := service.Hand(context.Background(), handFloorClaim, request)
		if err != nil {
			t.Fatal(err)
		}
		if result.Stopped != "" || len(result.HandedTo) != 0 || result.Message == "" {
			t.Fatalf("result = %+v", result)
		}
	}
	for _, write := range sink.writes {
		if len(write.Queue) != 0 || write.Stop != "" {
			t.Fatalf("an invalid call wrote %+v", write)
		}
	}
}

func TestHandFloorAlreadyStoppedExchange(t *testing.T) {
	sink := handFloorSink()
	sink.view.Stopped = turntaking.StopHops
	result, err := handFloorService(t, sink).Hand(context.Background(), handFloorClaim,
		RuntimeHandFloorRequest{ParticipantIDs: []objectids.ParticipantID{objectids.ParticipantIDFromTestNumber(22)}, Message: "go"})
	if err != nil || result.Stopped != turntaking.StopHops || len(sink.writes[0].Queue) != 0 || sink.writes[0].Stop != "" {
		t.Fatalf("result=%+v err=%v writes=%+v", result, err, sink.writes)
	}
}

func TestHandFloorRefusesARunWithoutAnExchangeOrAnotherConversation(t *testing.T) {
	sink := handFloorSink()
	sink.applyErr = ErrContentRejected
	if _, err := handFloorService(t, sink).Hand(context.Background(), handFloorClaim,
		RuntimeHandFloorRequest{ParticipantIDs: []objectids.ParticipantID{objectids.ParticipantIDFromTestNumber(22)}, Message: "go"}); !errors.Is(err, ErrContentRejected) {
		t.Fatalf("err = %v", err)
	}
	sink = handFloorSink()
	sink.run.ConversationUUID = "c-2"
	if _, err := handFloorService(t, sink).Hand(context.Background(), handFloorClaim,
		RuntimeHandFloorRequest{ParticipantIDs: []objectids.ParticipantID{objectids.ParticipantIDFromTestNumber(22)}, Message: "go"}); !errors.Is(err, ErrContentUnauthorized) {
		t.Fatalf("err = %v", err)
	}
	sink = handFloorSink()
	sink.applyErr = errors.New("db down")
	if _, err := handFloorService(t, sink).Hand(context.Background(), handFloorClaim,
		RuntimeHandFloorRequest{ParticipantIDs: []objectids.ParticipantID{objectids.ParticipantIDFromTestNumber(22)}, Message: "go"}); !errors.Is(err, ErrContentUnavailable) {
		t.Fatalf("err = %v", err)
	}
}

// The write asks for the floor's return, and the model reads that it gets
// the floor back (issue 3931).
func TestHandFloorTellsTheModelThatTheFloorReturns(t *testing.T) {
	sink := handFloorSink()
	hand := func(to ...objectids.ParticipantID) RuntimeHandFloorResult {
		t.Helper()
		result, err := handFloorService(t, sink).Hand(context.Background(), handFloorClaim,
			RuntimeHandFloorRequest{ParticipantIDs: to, Message: "go"})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	if result := hand(objectids.ParticipantIDFromTestNumber(22)); !sink.writes[0].Return || result.Message != turntaking.ReturnsMessage {
		t.Fatalf("result=%+v write=%+v", result, sink.writes[0])
	}
	// Bo waits for the floor: handing it back asks for nothing.
	sink.view.Exchange = turntaking.Exchange{First: objectids.ParticipantIDFromTestNumber(22), Owed: []objectids.ParticipantID{objectids.ParticipantIDFromTestNumber(22)},
		Turns: []turntaking.Turn{{From: objectids.ParticipantIDFromTestNumber(22), To: objectids.ParticipantIDFromTestNumber(21)}, {From: objectids.ParticipantIDFromTestNumber(22), To: objectids.ParticipantIDFromTestNumber(22)}}}
	if result := hand(objectids.ParticipantIDFromTestNumber(22)); sink.writes[1].Return || result.Message != turntaking.HandBackMessage {
		t.Fatalf("result=%+v write=%+v", result, sink.writes[1])
	}
	// The calling agent has no turn left: the floor could not return, so
	// nothing is handed and no guard stops the exchange.
	sink.view.Exchange = turntaking.Exchange{First: objectids.ParticipantIDFromTestNumber(21), Turns: []turntaking.Turn{{From: objectids.ParticipantIDFromTestNumber(22), To: objectids.ParticipantIDFromTestNumber(21)}}}
	if result := hand(objectids.ParticipantIDFromTestNumber(23)); len(sink.writes[2].Queue) != 0 || sink.writes[2].Return || sink.writes[2].Stop != "" ||
		len(result.HandedTo) != 0 || result.Stopped != "" || result.Message != turntaking.NoReturnMessage {
		t.Fatalf("result=%+v write=%+v", result, sink.writes[2])
	}
}
