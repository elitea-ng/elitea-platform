package agentexecution

import (
	"context"
	"errors"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// The audience rules (#977), which are the whole of the policy: every other
// part of this feature only persists what `mentionAudience` returns.

func TestMentionAudienceNamesEveryoneTaggedExactlyOnce(t *testing.T) {
	t.Parallel()

	// The same person named twice in ONE message is one recipient — the count
	// follows MESSAGES, not tags (ELITEA-0396). The route deduplicates before
	// this runs; this pins the rule at the layer that owns it, so a route that
	// stopped deduplicating cannot silently double-notify.
	got := mentionAudience(CurrentApplicationStartRequest{
		ActorUserID:      objectids.UserIDFromTestNumber(7),
		MentionedUserIDs: []objectids.UserID{objectids.UserIDFromTestNumber(11), objectids.UserIDFromTestNumber(11), objectids.UserIDFromTestNumber(12)},
	}, []objectids.UserID{objectids.UserIDFromTestNumber(7), objectids.UserIDFromTestNumber(11), objectids.UserIDFromTestNumber(12)})
	if len(got) != 2 || got[0] != objectids.UserIDFromTestNumber(11) || got[1] != objectids.UserIDFromTestNumber(12) {
		t.Fatalf("mentionAudience = %v, want [11 12]", got)
	}
}

func TestMentionAudienceNeverNotifiesTheSender(t *testing.T) {
	t.Parallel()

	// ELITEA-0399's second half: a notification about your own message is
	// noise the reader cannot act on.
	got := mentionAudience(CurrentApplicationStartRequest{
		ActorUserID:      objectids.UserIDFromTestNumber(7),
		MentionedUserIDs: []objectids.UserID{objectids.UserIDFromTestNumber(7)},
	}, []objectids.UserID{objectids.UserIDFromTestNumber(7), objectids.UserIDFromTestNumber(11)})
	if len(got) != 0 {
		t.Fatalf("the sender must never be notified of their own mention; got %v", got)
	}
}

func TestMentionAudienceForEveryoneUsesTheServersMembership(t *testing.T) {
	t.Parallel()

	// The ids the CLIENT sent alongside `@everyone` are ignored: `9` is not a
	// member, and a stale or tampered client must not be able to notify
	// somebody who is not in the project.
	got := mentionAudience(CurrentApplicationStartRequest{
		ActorUserID:      objectids.UserIDFromTestNumber(7),
		MentionsEveryone: true,
		MentionedUserIDs: []objectids.UserID{objectids.UserIDFromTestNumber(9)},
	}, []objectids.UserID{objectids.UserIDFromTestNumber(7), objectids.UserIDFromTestNumber(11), objectids.UserIDFromTestNumber(12)})
	if len(got) != 2 || got[0] != objectids.UserIDFromTestNumber(11) || got[1] != objectids.UserIDFromTestNumber(12) {
		t.Fatalf("mentionAudience(@everyone) = %v, want the project's members without the sender", got)
	}
}

func TestMentionAudienceDropsNonPositiveIDs(t *testing.T) {
	t.Parallel()

	got := mentionAudience(CurrentApplicationStartRequest{
		ActorUserID:      objectids.UserIDFromTestNumber(7),
		MentionedUserIDs: []objectids.UserID{objectids.UserID{}, -3, objectids.UserIDFromTestNumber(11)},
	}, []objectids.UserID{objectids.UserIDFromTestNumber(7), objectids.UserIDFromTestNumber(11)})
	if len(got) != 1 || got[0] != objectids.UserIDFromTestNumber(11) {
		t.Fatalf("mentionAudience = %v, want [11]", got)
	}
}

/* ── the producer's own behaviour ──────────────────────────────────────── */

type recordingMentionWriter struct {
	rows    []MentionNotification
	members []objectids.UserID
	// memberErr makes the `@everyone` resolution fail, to pin that the turn
	// is not affected and that no row is written from a half-known audience.
	memberErr error
	writeErr  error
	writes    int
}

func (writer *recordingMentionWriter) WriteChatMentionNotifications(
	_ context.Context, rows []MentionNotification,
) error {
	writer.writes++
	writer.rows = append(writer.rows, rows...)
	return writer.writeErr
}

func (writer *recordingMentionWriter) ProjectMemberUserIDs(_ context.Context, _ objectids.ProjectID) ([]objectids.UserID, error) {
	if writer.memberErr != nil {
		return nil, writer.memberErr
	}
	return writer.members, nil
}

func TestNotifyMentionedUsersWritesOneRowPerRecipient(t *testing.T) {
	t.Parallel()

	writer := &recordingMentionWriter{members: []objectids.UserID{objectids.UserIDFromTestNumber(7), objectids.UserIDFromTestNumber(11), objectids.UserIDFromTestNumber(12)}}
	service := (&CurrentApplicationStartService{}).WithMentionNotifications(writer)
	service.notifyMentionedUsers(context.Background(), CurrentApplicationStartRequest{
		ProjectID:        objectids.ProjectIDFromTestNumber(42),
		ActorUserID:      objectids.UserIDFromTestNumber(7),
		ConversationUUID: "11111111-1111-1111-1111-111111111111",
		QuestionID:       "22222222-2222-2222-2222-222222222222",
		MentionedUserIDs: []objectids.UserID{objectids.UserIDFromTestNumber(11), objectids.UserIDFromTestNumber(12)},
	})

	if writer.writes != 1 {
		t.Fatalf("the audience must be written in ONE statement; got %d writes", writer.writes)
	}
	if len(writer.rows) != 2 {
		t.Fatalf("want one row per recipient; got %d", len(writer.rows))
	}
	for _, row := range writer.rows {
		if row.ProjectID != objectids.ProjectIDFromTestNumber(42) || row.SenderUserID != objectids.UserIDFromTestNumber(7) {
			t.Fatalf("row does not carry the project and the sender: %+v", row)
		}
		// The link back to the exact message is the point of the row: a
		// notification the reader cannot follow is barely a notification.
		if row.ConversationUUID == "" || row.MessageID == "" {
			t.Fatalf("row carries no way back to the message: %+v", row)
		}
	}
}

func TestNotifyMentionedUsersWritesNothingForAnOrdinaryMessage(t *testing.T) {
	t.Parallel()

	writer := &recordingMentionWriter{}
	service := (&CurrentApplicationStartService{}).WithMentionNotifications(writer)
	service.notifyMentionedUsers(context.Background(), CurrentApplicationStartRequest{
		ProjectID: objectids.ProjectIDFromTestNumber(42), ActorUserID: objectids.UserIDFromTestNumber(7),
	})
	if writer.writes != 0 {
		t.Fatalf("a message with no mentions must write nothing; got %d writes", writer.writes)
	}
}

func TestNotifyMentionedUsersSurvivesAFailedWrite(t *testing.T) {
	t.Parallel()

	// BEST EFFORT, and the assertion is that this returns at all: the message
	// is already admitted and stored by the time this runs, so a notification
	// that cannot be written must cost the mention and never the turn.
	writer := &recordingMentionWriter{members: []objectids.UserID{objectids.UserIDFromTestNumber(7), objectids.UserIDFromTestNumber(11)}, writeErr: errors.New("nope")}
	service := (&CurrentApplicationStartService{}).WithMentionNotifications(writer)
	service.notifyMentionedUsers(context.Background(), CurrentApplicationStartRequest{
		ProjectID: objectids.ProjectIDFromTestNumber(42), ActorUserID: objectids.UserIDFromTestNumber(7), MentionedUserIDs: []objectids.UserID{objectids.UserIDFromTestNumber(11)},
	})
}

func TestNotifyMentionedUsersWritesNothingWhenMembershipCannotBeResolved(t *testing.T) {
	t.Parallel()

	// A mention whose membership read failed must notify NOBODY rather than
	// fall back to the client's list — the fallback is exactly the tampering
	// this design refuses.
	writer := &recordingMentionWriter{memberErr: errors.New("nope")}
	service := (&CurrentApplicationStartService{}).WithMentionNotifications(writer)
	service.notifyMentionedUsers(context.Background(), CurrentApplicationStartRequest{
		ProjectID: objectids.ProjectIDFromTestNumber(42), ActorUserID: objectids.UserIDFromTestNumber(7), MentionsEveryone: true, MentionedUserIDs: []objectids.UserID{objectids.UserIDFromTestNumber(11)},
	})
	if writer.writes != 0 {
		t.Fatalf("a failed membership read must write nothing; got %d writes", writer.writes)
	}
}

func TestNotifyMentionedUsersIsInertWithoutAWriter(t *testing.T) {
	t.Parallel()

	// A service nobody attached the writer to behaves exactly as it did before
	// #977 — which is what every constructor in this package's older tests
	// produces.
	service := &CurrentApplicationStartService{}
	service.notifyMentionedUsers(context.Background(), CurrentApplicationStartRequest{
		ProjectID: objectids.ProjectIDFromTestNumber(42), ActorUserID: objectids.UserIDFromTestNumber(7), MentionedUserIDs: []objectids.UserID{objectids.UserIDFromTestNumber(11)},
	})
}

/* ── #984: the membership gate applies to a NAMED list too ─────────────── */

func TestMentionAudienceDropsAnIDThatIsNotAProjectMember(t *testing.T) {
	t.Parallel()

	// THE CROSS-TENANT SHAPE. `user_ids` is whatever the caller put on the
	// wire: `maxMentionedUsers` bounds how MANY ids one message may carry and
	// nothing bounded WHICH. A member of project 42 could therefore name any
	// user id in the deployment and write a `centry.notifications` row —
	// carrying this conversation, this project and this sender — onto a
	// stranger's bell in another tenant.
	//
	// 99 is that stranger. It is not in the server's membership answer, so it
	// is not in the audience, and the mention of a real member beside it still
	// lands: the id is dropped, never the message.
	got := mentionAudience(CurrentApplicationStartRequest{
		ActorUserID:      objectids.UserIDFromTestNumber(7),
		MentionedUserIDs: []objectids.UserID{objectids.UserIDFromTestNumber(11), objectids.UserIDFromTestNumber(99)},
	}, []objectids.UserID{objectids.UserIDFromTestNumber(7), objectids.UserIDFromTestNumber(11), objectids.UserIDFromTestNumber(12)})
	if len(got) != 1 || got[0] != objectids.UserIDFromTestNumber(11) {
		t.Fatalf("mentionAudience = %v, want only the member [11]", got)
	}
}

func TestMentionAudienceNotifiesNobodyWhenMembershipIsUnknown(t *testing.T) {
	t.Parallel()

	// An empty membership answer admits NOBODY. It means either a project the
	// sender is alone in or a membership this function was not given, and both
	// must tell a stranger nothing — a named list is a request, never an
	// authorization.
	got := mentionAudience(CurrentApplicationStartRequest{
		ActorUserID:      objectids.UserIDFromTestNumber(7),
		MentionedUserIDs: []objectids.UserID{objectids.UserIDFromTestNumber(11), objectids.UserIDFromTestNumber(12)},
	}, nil)
	if len(got) != 0 {
		t.Fatalf("mentionAudience with no membership = %v, want none", got)
	}
}

func TestNotifyMentionedUsersResolvesMembershipForANamedList(t *testing.T) {
	t.Parallel()

	// The producer half of the same rule: `ProjectMemberUserIDs` used to be
	// consulted ONLY under `@everyone`, so a named list reached the writer
	// unfiltered. Here 99 is named and is not a member; exactly one row is
	// written, for the member.
	writer := &recordingMentionWriter{members: []objectids.UserID{objectids.UserIDFromTestNumber(7), objectids.UserIDFromTestNumber(11)}}
	service := (&CurrentApplicationStartService{}).WithMentionNotifications(writer)
	service.notifyMentionedUsers(context.Background(), CurrentApplicationStartRequest{
		ProjectID:        objectids.ProjectIDFromTestNumber(42),
		ActorUserID:      objectids.UserIDFromTestNumber(7),
		ConversationUUID: "11111111-1111-1111-1111-111111111111",
		QuestionID:       "22222222-2222-2222-2222-222222222222",
		MentionedUserIDs: []objectids.UserID{objectids.UserIDFromTestNumber(11), objectids.UserIDFromTestNumber(99)},
	})
	if len(writer.rows) != 1 || writer.rows[0].UserID != objectids.UserIDFromTestNumber(11) {
		t.Fatalf("rows = %+v, want one row for the member 11", writer.rows)
	}
}

func TestNotifyMentionedUsersWritesNothingWhenANamedListsMembershipFails(t *testing.T) {
	t.Parallel()

	// A failed membership read is not a licence to trust the wire. It notifies
	// nobody, and — as everywhere in this file — it does not fail the turn.
	writer := &recordingMentionWriter{memberErr: errors.New("nope")}
	service := (&CurrentApplicationStartService{}).WithMentionNotifications(writer)
	service.notifyMentionedUsers(context.Background(), CurrentApplicationStartRequest{
		ProjectID: objectids.ProjectIDFromTestNumber(42), ActorUserID: objectids.UserIDFromTestNumber(7), MentionedUserIDs: []objectids.UserID{objectids.UserIDFromTestNumber(11)},
	})
	if writer.writes != 0 {
		t.Fatalf("a failed membership read must write nothing; got %d writes", writer.writes)
	}
}
