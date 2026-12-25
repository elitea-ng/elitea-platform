package configurations

import (
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

func TestConfigurationIDsQueryAndBoundPredicate(t *testing.T) {
	request := parseConfigurationListQuery(url.Values{"ids": {objectids.ConfigurationIDFromTestNumber(3).String() + "," + objectids.ConfigurationIDFromTestNumber(2).String() + "," + objectids.ConfigurationIDFromTestNumber(3).String()}, "type": {"github"}, "query": {"team"}, "limit": {"1"}})
	if !configurationListQueryInBounds(request) || request.limit != 1 {
		t.Fatalf("request: %#v", request)
	}
	clause, args := configurationRowFilter(request, 2)
	if !strings.Contains(clause, "id = ANY($2::uuid[])") || !strings.Contains(clause, "type = ANY($3)") || !strings.Contains(clause, "$4") || !reflect.DeepEqual(args, []any{[]objectids.ConfigurationID{objectids.ConfigurationIDFromTestNumber(3), objectids.ConfigurationIDFromTestNumber(2)}, []string{"github"}, "team"}) {
		t.Fatalf("predicate: %s %#v", clause, args)
	}
	for _, values := range []url.Values{{"ids": {objectids.ConfigurationIDFromTestNumber(1).String(), objectids.ConfigurationIDFromTestNumber(2).String()}}, {"ids": {"bad"}}, {"ids": {"3"}}} {
		if configurationListQueryInBounds(parseConfigurationListQuery(values)) {
			t.Fatalf("accepted %v", values)
		}
	}
	for _, values := range []url.Values{{}, {"ids": {""}}} {
		clause, _ := configurationRowFilter(parseConfigurationListQuery(values), 1)
		if strings.Contains(clause, "id = ANY") {
			t.Fatalf("empty filter: %s", clause)
		}
	}
}
