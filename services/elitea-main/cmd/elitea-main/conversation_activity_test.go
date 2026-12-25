package main

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/conversationactivity"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/events"
)

// A conversation activity frame goes onto the conversations family with its
// audience for the SSE relay to filter on.
func TestConversationActivityFramesCarryTheirAudience(t *testing.T) {
	if newConversationActivity(nil, nil, nil) != nil {
		t.Fatal("no bus must publish nothing")
	}
	bus := &capturedBus{}
	activity := conversationActivityBus{publisher: events.NewConversationsPublisher(bus)}
	unread := true
	if err := activity.Publish(context.Background(), objectids.ProjectIDFromTestNumber(7), conversationactivity.Audience{Project: true},
		conversationactivity.Frame{ConversationID: objectids.ConversationIDFromTestNumber(3), State: "idle", Since: "2026-10-20T00:00:00Z",
			LastActivityAt: "2026-10-20T00:00:00Z", UnreadHint: &unread}); err != nil {
		t.Fatal(err)
	}
	if bus.channel != "project:"+objectids.ProjectIDFromTestNumber(7).String()+":conversations" || bus.eventType != conversationactivity.EventType {
		t.Fatalf("published on %q as %q", bus.channel, bus.eventType)
	}
	var fields map[string]any
	if err := json.Unmarshal(bus.payload, &fields); err != nil {
		t.Fatal(err)
	}
	if fields["audience_project"] != true || fields["audience"] != nil || fields["state"] != "idle" ||
		fields["unread_hint"] != true || fields["conversation_id"] != objectids.ConversationIDFromTestNumber(3).String() {
		t.Fatalf("payload = %s", bus.payload)
	}

	read := false
	if err := activity.Publish(context.Background(), objectids.ProjectIDFromTestNumber(7), conversationactivity.Audience{Users: []objectids.UserID{objectids.UserIDFromTestNumber(11)}},
		conversationactivity.Frame{ConversationID: objectids.ConversationIDFromTestNumber(3), UnreadHint: &read, ReadAt: "2026-10-20T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	fields = nil
	if err := json.Unmarshal(bus.payload, &fields); err != nil {
		t.Fatal(err)
	}
	if fields["audience_project"] != nil || fmt.Sprint(fields["audience"]) != "[00000000-0000-0000-0000-000000000011]" || fields["unread_hint"] != false || fields["state"] != nil {
		t.Fatalf("read payload = %s", bus.payload)
	}
}
