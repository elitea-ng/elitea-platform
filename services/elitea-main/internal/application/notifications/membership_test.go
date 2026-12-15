package notifications

import (
	"reflect"
	"testing"
)

func TestChatAudienceDropsTheActorNobodyAndRepeats(t *testing.T) {
	rows := []ChatUserAdded{
		{ProjectID: 7, RecipientUserID: 2, ActorUserID: 1},
		{ProjectID: 7, RecipientUserID: 1, ActorUserID: 1},
		{ProjectID: 7, RecipientUserID: 0, ActorUserID: 1},
		{ProjectID: 0, RecipientUserID: 3, ActorUserID: 1},
		{ProjectID: 7, RecipientUserID: 2, ActorUserID: 1},
		{ProjectID: 7, RecipientUserID: 4, ActorUserID: 1},
	}
	got := ChatAudience(rows)
	want := []ChatUserAdded{rows[0], rows[5]}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("audience = %+v, want %+v", got, want)
	}
}

func TestProjectAudienceKeepsOneRowPerProjectAndPerson(t *testing.T) {
	rows := []UserAddedToProject{
		{ProjectID: 7, RecipientUserID: 2, ActorUserID: 1},
		{ProjectID: 8, RecipientUserID: 2, ActorUserID: 1},
		{ProjectID: 7, RecipientUserID: 2, ActorUserID: 1},
		{ProjectID: 7, RecipientUserID: 1, ActorUserID: 1},
	}
	got := ProjectAudience(rows)
	want := []UserAddedToProject{rows[0], rows[1]}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("audience = %+v, want %+v", got, want)
	}
}
