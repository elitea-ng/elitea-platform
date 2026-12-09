package skills_test

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/skills"
)

// The paging rule the skills reader applies (#3391). A PageSize with no Page
// is refused; an explicit Limit reads up to 1000 rows from offset 0.
func TestListParamsWindow(t *testing.T) {
	cases := []struct {
		name          string
		params        skills.ListParams
		limit, offset int
		wantErr       bool
	}{
		{name: "page and size", params: skills.ListParams{Page: 3, PageSize: 20}, limit: 20, offset: 40},
		{name: "size with no page", params: skills.ListParams{PageSize: 50}, wantErr: true},
		{name: "size over a page", params: skills.ListParams{Page: 1, PageSize: 200}, wantErr: true},
		{name: "explicit limit", params: skills.ListParams{Limit: 200}, limit: 200},
		{name: "limit over the cap", params: skills.ListParams{Limit: 1001}, wantErr: true},
		{name: "negative offset", params: skills.ListParams{Limit: 10, Offset: -1}, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			limit, offset, err := tc.params.Window()
			if tc.wantErr {
				if err == nil {
					t.Fatalf("Window() = %d, %d, nil; want an error", limit, offset)
				}
				return
			}
			if err != nil || limit != tc.limit || offset != tc.offset {
				t.Fatalf("Window() = %d, %d, %v; want %d, %d, nil", limit, offset, err, tc.limit, tc.offset)
			}
		})
	}
}
