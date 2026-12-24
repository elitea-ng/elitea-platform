package mcpoauth

import (
	"testing"
	"time"
)

// The authenticated data of a sealed client or grant is the JSON of its
// binding. The bytes must not change when the ids move to typed ids, or
// every stored secret fails to open.
func TestClientAADBytesAreStable(t *testing.T) {
	got := string(aad("ref", Binding{ProjectID: 2, ActorID: 11, ClientID: "c", TokenEndpoint: "https://i.example/t", Resource: "https://r.example/m"}))
	want := `{"Reference":"ref","Binding":{"ProjectID":2,"ActorID":11,"ClientID":"c","TokenEndpoint":"https://i.example/t","Resource":"https://r.example/m"}}`
	if got != want {
		t.Fatalf("client AAD changed\n got %s\nwant %s", got, want)
	}
}

func TestTokenAADBytesAreStable(t *testing.T) {
	got := string(tokenAAD("ref", TokenBinding{ProjectID: 2, ActorID: 11, ToolkitID: 4, Resource: "https://r.example/m"}, time.UnixMicro(1700000000123456)))
	want := `{"Reference":"ref","Revision":1,"Binding":{"ProjectID":2,"ActorID":11,"ToolkitID":4,"Resource":"https://r.example/m"},"Expires":1700000000123456}`
	if got != want {
		t.Fatalf("token AAD changed\n got %s\nwant %s", got, want)
	}
}
