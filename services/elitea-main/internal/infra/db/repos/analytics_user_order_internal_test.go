package repos

// The Users tab row order (legacy issue 6764): calls, then tokens, then display
// name, then the order of the statement. Rows with equal call counts used to come back in user-id
// order, which is on no column of the table, so the order looked random.

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/analytics"
)

func TestSortUserActivityAppliesTheDocumentedTieBreak(t *testing.T) {
	users := []analytics.UserActivity{
		{UserID: "00000000-0000-0000-0000-000000000010", RunCount: 5, TotalTokens: 100, Name: "zoe"},
		{UserID: "00000000-0000-0000-0000-000000000009", RunCount: 5, TotalTokens: 100, Name: ""},
		{UserID: "00000000-0000-0000-0000-000000000003", RunCount: 5, TotalTokens: 100, Name: "Adam"},
		{UserID: "00000000-0000-0000-0000-000000000002", RunCount: 5, TotalTokens: 900, Name: "mike"},
		{UserID: "00000000-0000-0000-0000-000000000008", RunCount: 7, TotalTokens: 1, Name: "kim"},
		{UserID: "00000000-0000-0000-0000-000000000011", RunCount: 5, TotalTokens: 100, Name: "", Email: "bob@example.com"},
		{UserID: "00000000-0000-0000-0000-000000000012", RunCount: 5, TotalTokens: 100, Name: "adam"},
	}
	sortUserActivity(users)

	want := []string{
		"00000000-0000-0000-0000-000000000008", // most calls
		"00000000-0000-0000-0000-000000000002", // same calls, more tokens
		"00000000-0000-0000-0000-000000000003", // same calls and tokens: "adam" by name, then the order of the rows
		"00000000-0000-0000-0000-000000000012", //
		"00000000-0000-0000-0000-000000000011", // "bob@example.com" — the email stands in for a missing name
		"00000000-0000-0000-0000-000000000010", // "zoe"
		"00000000-0000-0000-0000-000000000009", // no name and no email sorts after every named row
	}
	for index, id := range want {
		if users[index].UserID != id {
			got := make([]string, len(users))
			for i, user := range users {
				got[i] = user.UserID
			}
			t.Fatalf("order = %v, want %v", got, want)
		}
	}
}

// A GUID gives no order: rows that tie on everything keep the order of the
// statement.
func TestSortUserActivityKeepsTheStatementOrderOfATie(t *testing.T) {
	users := []analytics.UserActivity{
		{UserID: "00000000-0000-0000-0000-000000000010", RunCount: 1},
		{UserID: "00000000-0000-0000-0000-000000000009", RunCount: 1},
	}
	sortUserActivity(users)
	if users[0].UserID != "00000000-0000-0000-0000-000000000010" {
		t.Fatalf("first = %s, want the first row of the statement", users[0].UserID)
	}
}
