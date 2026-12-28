package notifications

import (
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"reflect"
	"testing"
)

func TestChatAudienceDropsTheActorNobodyAndRepeats(t *testing.T) {
	rows := []ChatUserAdded{
		{ProjectID: objectids.ProjectIDFromTestNumber(7), RecipientUserID: objectids.UserIDFromTestNumber(2), ActorUserID: objectids.UserIDFromTestNumber(1)},
		{ProjectID: objectids.ProjectIDFromTestNumber(7), RecipientUserID: objectids.UserIDFromTestNumber(1), ActorUserID: objectids.UserIDFromTestNumber(1)},
		{ProjectID: objectids.ProjectIDFromTestNumber(7), RecipientUserID: objectids.UserID{}, ActorUserID: objectids.UserIDFromTestNumber(1)},
		{ProjectID: objectids.ProjectIDFromTestNumber(0), RecipientUserID: objectids.UserIDFromTestNumber(3), ActorUserID: objectids.UserIDFromTestNumber(1)},
		{ProjectID: objectids.ProjectIDFromTestNumber(7), RecipientUserID: objectids.UserIDFromTestNumber(2), ActorUserID: objectids.UserIDFromTestNumber(1)},
		{ProjectID: objectids.ProjectIDFromTestNumber(7), RecipientUserID: objectids.UserIDFromTestNumber(4), ActorUserID: objectids.UserIDFromTestNumber(1)},
	}
	got := ChatAudience(rows)
	want := []ChatUserAdded{rows[0], rows[5]}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("audience = %+v, want %+v", got, want)
	}
}

func TestProjectAudienceKeepsOneRowPerProjectAndPerson(t *testing.T) {
	rows := []UserAddedToProject{
		{ProjectID: objectids.ProjectIDFromTestNumber(7), RecipientUserID: objectids.UserIDFromTestNumber(2), ActorUserID: objectids.UserIDFromTestNumber(1)},
		{ProjectID: objectids.ProjectIDFromTestNumber(8), RecipientUserID: objectids.UserIDFromTestNumber(2), ActorUserID: objectids.UserIDFromTestNumber(1)},
		{ProjectID: objectids.ProjectIDFromTestNumber(7), RecipientUserID: objectids.UserIDFromTestNumber(2), ActorUserID: objectids.UserIDFromTestNumber(1)},
		{ProjectID: objectids.ProjectIDFromTestNumber(7), RecipientUserID: objectids.UserIDFromTestNumber(1), ActorUserID: objectids.UserIDFromTestNumber(1)},
	}
	got := ProjectAudience(rows)
	want := []UserAddedToProject{rows[0], rows[1]}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("audience = %+v, want %+v", got, want)
	}
}
