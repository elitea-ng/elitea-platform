package mcpoauth

import (
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"testing"
	"time"
)

// The authenticated data of a sealed client or grant is the JSON of its
// binding. The ids are written as canonical GUID text; a change of these bytes
// makes every stored secret fail to open.
func TestClientAADBytesAreStable(t *testing.T) {
	got := string(aad("ref", Binding{ProjectID: objectids.ProjectIDFromTestNumber(2), ActorID: objectids.UserIDFromTestNumber(11), ClientID: "c", TokenEndpoint: "https://i.example/t", Resource: "https://r.example/m"}))
	want := `{"Reference":"ref","Binding":{"ProjectID":"00000000-0000-0000-0000-000000000002","ActorID":"00000000-0000-0000-0000-000000000011","ClientID":"c","TokenEndpoint":"https://i.example/t","Resource":"https://r.example/m"}}`
	if got != want {
		t.Fatalf("client AAD changed\n got %s\nwant %s", got, want)
	}
}

func TestTokenAADBytesAreStable(t *testing.T) {
	got := string(tokenAAD("ref", TokenBinding{ProjectID: objectids.ProjectIDFromTestNumber(2), ActorID: objectids.UserIDFromTestNumber(11), ToolkitID: objectids.ToolkitIDFromTestNumber(4), Resource: "https://r.example/m"}, time.UnixMicro(1700000000123456)))
	want := `{"Reference":"ref","Revision":1,"Binding":{"ProjectID":"00000000-0000-0000-0000-000000000002","ActorID":"00000000-0000-0000-0000-000000000011","ToolkitID":"00000000-0000-0000-0000-000000000004","Resource":"https://r.example/m"},"Expires":1700000000123456}`
	if got != want {
		t.Fatalf("token AAD changed\n got %s\nwant %s", got, want)
	}
}
