package repos

import "testing"

func TestChatUserAddedMessage(t *testing.T) {
	cases := []struct{ actor, conversation, project, want string }{
		{"Alice", "Release plan", "QA TEAM", "Alice added you to [Release plan]() in the QA TEAM project."},
		{"", "Release plan", "QA TEAM", "You were added to [Release plan]() in the QA TEAM project."},
		{"Alice", "", "", "Alice added you to [a conversation]()."},
		{"A[1]", "x [y]\n z", "p]q", "A(1) added you to [x (y) z]() in the p)q project."},
	}
	for _, c := range cases {
		if got := ChatUserAddedMessage(c.actor, c.conversation, c.project); got != c.want {
			t.Errorf("ChatUserAddedMessage(%q, %q, %q) = %q, want %q", c.actor, c.conversation, c.project, got, c.want)
		}
	}
}

func TestUserAddedToProjectMessage(t *testing.T) {
	if got := UserAddedToProjectMessage("QA TEAM"); got != "You have been added to [QA TEAM]() project." {
		t.Errorf("got %q", got)
	}
	if got := UserAddedToProjectMessage(""); got != "You have been added to a [project]()." {
		t.Errorf("got %q", got)
	}
}
