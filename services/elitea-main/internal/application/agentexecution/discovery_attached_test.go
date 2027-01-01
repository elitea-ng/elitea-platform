package agentexecution

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

type attachedStub struct {
	toolkits []objectids.ToolkitID
	err      error
	asked    []objectids.ConversationID
}

func (s *attachedStub) ToolkitsAttachedByDiscovery(
	_ context.Context, _ objectids.ProjectID, conversation objectids.ConversationID,
) ([]objectids.ToolkitID, error) {
	s.asked = append(s.asked, conversation)
	return s.toolkits, s.err
}

// The toolkits that Auto-discovery attached are named in a turn with and
// without Auto-discovery, and only then.
func TestATurnNamesTheToolkitsThatDiscoveryAttached(t *testing.T) {
	kit := objectids.ToolkitIDFromTestNumber(5)
	for name, test := range map[string]struct {
		discovery bool
		toolkits  []objectids.ToolkitID
	}{
		"Auto-discovery on":           {true, []objectids.ToolkitID{kit}},
		"Auto-discovery off":          {false, []objectids.ToolkitID{kit}},
		"on, nothing attached by it":  {true, nil},
		"off, nothing attached by it": {false, nil},
	} {
		service, admissions := discoveryStartService(t, nil)
		attached := &attachedStub{toolkits: test.toolkits}
		service.WithDiscoveryAttachments(attached)
		request := leadAdhocRequest()
		request.OrchestratorEnabled, request.OrchestratorExplicitlyDisabled = test.discovery, !test.discovery
		if _, err := service.StartCurrentAdhoc(context.Background(), request); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		config := admissions.requests[0].Input.GetOrchestratorConfig()
		var want []string
		if test.toolkits != nil {
			want = []string{kit.String()}
		}
		if !slices.Equal(config.GetFlooredToolkitIds(), want) || config.GetEnabled() != test.discovery ||
			(config != nil) != (test.discovery || want != nil) {
			t.Errorf("%s: config = %v", name, config)
		}
		if len(attached.asked) != 1 || attached.asked[0].String() != request.ConversationUUID {
			t.Errorf("%s: asked for %v", name, attached.asked)
		}
	}
}

// Without the list the toolkits would run without their questions.
func TestATurnDoesNotStartWithoutTheListOfAttachedToolkits(t *testing.T) {
	service, admissions := discoveryStartService(t, nil)
	service.WithDiscoveryAttachments(&attachedStub{err: errors.New("database down")})
	if _, err := service.StartCurrentAdhoc(context.Background(), leadAdhocRequest()); err == nil || len(admissions.requests) != 0 {
		t.Fatalf("err = %v, admitted = %d", err, len(admissions.requests))
	}
}
