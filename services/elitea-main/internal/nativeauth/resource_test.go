package nativeauth

import (
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

const tableOrigin = "https://elitea.example.test"

// Projects the tests name by their GUID, never by a number.
var (
	project1  = objectids.ProjectIDFromTestNumber(1)
	project7  = objectids.ProjectIDFromTestNumber(7)
	project9  = objectids.ProjectIDFromTestNumber(9)
	project10 = objectids.ProjectIDFromTestNumber(10)
	project42 = objectids.ProjectIDFromTestNumber(42)
)

func TestTheTableHoldsTheThreeResourcesWithTheirLifetimes(t *testing.T) {
	resources := NewResources(tableOrigin)
	coding := ResourceLifetimes{Access: 15 * time.Minute, Idle: 14 * 24 * time.Hour, Session: 30 * 24 * time.Hour}
	for _, test := range []struct {
		uri       string
		kind      ResourceKind
		project   objectids.ProjectID
		lifetimes ResourceLifetimes
	}{
		// The administration lifetimes are the ones of before this table grew.
		{tableOrigin + "/mcp/console", ResourceAdminMCP, objectids.ProjectID{}, ResourceLifetimes{Access: 10 * time.Minute, Idle: 8 * time.Hour, Session: 8 * time.Hour}},
		{tableOrigin + "/app/" + project42.String() + "/mcp", ResourceProjectMCP, project42, coding},
		{tableOrigin + "/llm", ResourceModel, objectids.ProjectID{}, coding},
	} {
		got, ok := resources.Lookup(test.uri)
		if !ok || got.Kind != test.kind || got.ProjectID != test.project || got.Lifetimes != test.lifetimes || got.URI != test.uri {
			t.Errorf("Lookup(%q) = %+v, %v", test.uri, got, ok)
		}
	}
}

func TestEveryWritingOfOneResourceIsTheSameResource(t *testing.T) {
	resources := NewResources(tableOrigin)
	for resource, spellings := range map[string][]string{
		tableOrigin + "/mcp/console": {
			// trailing slash
			tableOrigin + "/mcp/console/",
			// case of scheme and host
			"HTTPS://Elitea.Example.TEST/mcp/console", "https://ELITEA.example.test/mcp/console",
			// default port
			"https://elitea.example.test:443/mcp/console",
			// percent-encoding of unreserved characters, in either case of the digits
			tableOrigin + "/%6dcp/console", tableOrigin + "/mcp/%63onsole", tableOrigin + "/m%63p/console",
		},
		tableOrigin + "/app/" + project7.String() + "/mcp": {
			// trailing slash, the first digit of the GUID encoded, the first letter of the path encoded
			tableOrigin + "/app/" + project7.String() + "/mcp/", tableOrigin + "/app/%30" + project7.String()[1:] + "/mcp",
			tableOrigin + "/%61pp/" + project7.String() + "/mcp",
		},
		tableOrigin + "/llm": {tableOrigin + "/llm/", tableOrigin + "/%6clm", "https://elitea.example.test:443/llm/"},
	} {
		want, _ := resources.Lookup(resource)
		for _, spelling := range spellings {
			got, ok := resources.Lookup(spelling)
			if !ok || got.URI != resource || got.Kind != want.Kind || got.ProjectID != want.ProjectID {
				t.Errorf("%q = %+v, %v; want %q", spelling, got, ok, resource)
			}
		}
	}
	if got, ok := NewResources("http://127.0.0.1:8080").Lookup("http://127.0.0.1:8080/llm/"); !ok || got.URI != "http://127.0.0.1:8080/llm" {
		t.Errorf("a custom port = %+v, %v", got, ok)
	}
	if got, ok := NewResources("https://elitea.example.test:443").Lookup(tableOrigin + "/llm"); !ok || got.URI != tableOrigin+"/llm" {
		t.Errorf("an origin written with its default port = %+v, %v", got, ok)
	}
}

func TestNoOtherWritingNamesAResource(t *testing.T) {
	resources := NewResources(tableOrigin)
	// A GUID with letters: the project of a test number has none, so its upper
	// case would be the lower case, and the case would test nothing.
	const lettered = "0000000a-0000-4000-8000-00000000000b"
	if _, ok := resources.Lookup(tableOrigin + "/app/" + lettered + "/mcp"); !ok {
		t.Fatal("the control: the lower case GUID names no resource")
	}
	for name, uri := range map[string]string{
		"empty":                    "",
		"a path only":              "/mcp/console",
		"the origin only":          tableOrigin,
		"the origin and a slash":   tableOrigin + "/",
		"another scheme":           "http://elitea.example.test/mcp/console",
		"another host":             "https://other.example.test/mcp/console",
		"a subdomain":              "https://a.elitea.example.test/llm",
		"a host with a dot at end": "https://elitea.example.test./llm",
		"another port":             "https://elitea.example.test:8443/llm",
		"userinfo":                 "https://user@elitea.example.test/llm",
		"a query":                  tableOrigin + "/llm?x=1",
		"an empty query":           tableOrigin + "/llm?",
		"a fragment":               tableOrigin + "/llm#x",
		"an empty fragment":        tableOrigin + "/llm#",
		"upper case path":          tableOrigin + "/LLM",
		"upper case admin":         tableOrigin + "/mcp/Admin",
		"two slashes at the end":   tableOrigin + "/llm//",
		"a double slash":           tableOrigin + "//llm",
		"a dot segment":            tableOrigin + "/mcp/./admin",
		"a dot dot segment":        tableOrigin + "/app/" + project1.String() + "/../" + project7.String() + "/mcp",
		"a dot dot to the admin":   tableOrigin + "/llm/../mcp/admin",
		"an encoded dot":           tableOrigin + "/mcp/%2e/admin",
		"an encoded dot dot":       tableOrigin + "/app/" + project1.String() + "/%2E%2e/" + project7.String() + "/mcp",
		"an encoded slash":         tableOrigin + "/mcp%2Fadmin",
		"an encoded slash, lower":  tableOrigin + "/mcp%2fadmin",
		"an encoded backslash":     tableOrigin + "/mcp%5Cadmin",
		"a backslash":              tableOrigin + "/mcp\\admin",
		"an encoded NUL":           tableOrigin + "/llm%00",
		"an encoded space":         tableOrigin + "/llm%20",
		"a space":                  tableOrigin + "/llm ",
		"a bad escape":             tableOrigin + "/ll%6",
		"a bad hex digit":          tableOrigin + "/ll%zz",
		"a non-ASCII letter":       tableOrigin + "/llm\u00e9",
		"a prefix":                 tableOrigin + "/llm/v1",
		"a suffix":                 tableOrigin + "/mcp/console/extra",
		"the admin of a project":   tableOrigin + "/app/" + project1.String() + "/mcp/console",
		"a tool path":              tableOrigin + "/app/" + project1.String() + "/mcp/tools",
		"the nil GUID":             tableOrigin + "/app/00000000-0000-0000-0000-000000000000/mcp",
		"an old number":            tableOrigin + "/app/1/mcp",
		"an old number, large":     tableOrigin + "/app/2147483647/mcp",
		"a GUID in upper case":     tableOrigin + "/app/" + strings.ToUpper(lettered) + "/mcp",
		"a GUID without dashes":    tableOrigin + "/app/" + strings.ReplaceAll(project1.String(), "-", "") + "/mcp",
		"a GUID in braces":         tableOrigin + "/app/{" + project1.String() + "}/mcp",
		"a signed number":          tableOrigin + "/app/+1/mcp",
		"a text project":           tableOrigin + "/app/x/mcp",
		"no project":               tableOrigin + "/app//mcp",
		"a long project":           tableOrigin + "/app/" + strings.Repeat("9", 400) + "/mcp",
		"a very long URI":          tableOrigin + "/" + strings.Repeat("a", 3000),
		"a control character":      tableOrigin + "/llm\x01",
		"an opaque URI":            "https:elitea.example.test/llm",
		"a relative URI":           "//elitea.example.test/llm",
		"another scheme, ftp":      "ftp://elitea.example.test/llm",
	} {
		if got, ok := resources.Lookup(uri); ok {
			t.Errorf("%s: %q names %+v", name, uri, got)
		}
	}
	if _, ok := NewResources("").Lookup("/llm"); ok {
		t.Error("a deployment without a public origin has a resource")
	}
	if _, ok := NewResources("not an origin").Lookup(tableOrigin + "/llm"); ok {
		t.Error("a bad public origin has a resource")
	}
	var none Resources
	if _, ok := none.Lookup(tableOrigin + "/llm"); ok {
		t.Error("the zero value has a resource")
	}
	if _, ok := none.ByPath("/llm"); ok {
		t.Error("the zero value has a path")
	}
}

func TestAPathIsOnlyEverTheCanonicalOne(t *testing.T) {
	resources := NewResources(tableOrigin)
	if got, ok := resources.ByPath(ProjectMCPPath(project9)); !ok || got.Path != "/app/"+project9.String()+"/mcp" || got.ProjectID != project9 {
		t.Errorf("ByPath(project) = %+v, %v", got, ok)
	}
	for _, path := range []string{"", "/", "/llm/", "/LLM", "/app/" + project9.String() + "/mcp/", "/app/9/mcp", "/app/09/mcp", "mcp/admin"} {
		if got, ok := resources.ByPath(path); ok {
			t.Errorf("ByPath(%q) = %+v", path, got)
		}
	}
}

func TestOneProjectIsOneAudienceAndTwoProjectsAreTwo(t *testing.T) {
	resources := NewResources(tableOrigin)
	one, _ := resources.Lookup(tableOrigin + "/app/" + project1.String() + "/mcp")
	ten, _ := resources.Lookup(tableOrigin + "/app/" + project10.String() + "/mcp")
	if one.URI == ten.URI || one.ProjectID == ten.ProjectID {
		t.Fatalf("projects 1 and 10 share an audience: %+v %+v", one, ten)
	}
}

func TestConfiguredLifetimesUpToTheCeilingAndNeverCut(t *testing.T) {
	configured, err := NewResourcesWithLifetimes(tableOrigin, map[ResourceKind]ResourceLifetimes{
		ResourceProjectMCP: {Session: 90 * 24 * time.Hour, Idle: 45 * 24 * time.Hour},
		ResourceModel:      {Access: 30 * time.Minute},
	})
	if err != nil {
		t.Fatal(err)
	}
	project, _ := configured.Lookup(tableOrigin + "/app/" + project1.String() + "/mcp")
	if want := (ResourceLifetimes{Access: 15 * time.Minute, Idle: 45 * 24 * time.Hour, Session: 90 * 24 * time.Hour}); project.Lifetimes != want {
		t.Errorf("project MCP = %+v, want %+v (a zero field keeps the default)", project.Lifetimes, want)
	}
	model, _ := configured.Lookup(tableOrigin + "/llm")
	if want := (ResourceLifetimes{Access: 30 * time.Minute, Idle: 14 * 24 * time.Hour, Session: 30 * 24 * time.Hour}); model.Lifetimes != want {
		t.Errorf("model = %+v, want %+v", model.Lifetimes, want)
	}
	admin, _ := configured.Lookup(tableOrigin + "/mcp/console")
	if want := (ResourceLifetimes{Access: 10 * time.Minute, Idle: 8 * time.Hour, Session: 8 * time.Hour}); admin.Lifetimes != want {
		t.Errorf("a setting of the others changed the administration lifetimes: %+v", admin.Lifetimes)
	}

	for name, test := range map[string]struct {
		set  map[ResourceKind]ResourceLifetimes
		want string
	}{
		"cap past the ceiling":     {map[ResourceKind]ResourceLifetimes{ResourceModel: {Session: 91 * 24 * time.Hour}}, "session cap of model"},
		"idle past the ceiling":    {map[ResourceKind]ResourceLifetimes{ResourceProjectMCP: {Session: 90 * 24 * time.Hour, Idle: 91 * 24 * time.Hour}}, "idle timeout of project_mcp"},
		"idle past the cap":        {map[ResourceKind]ResourceLifetimes{ResourceModel: {Session: 7 * 24 * time.Hour, Idle: 8 * 24 * time.Hour}}, "must not exceed its session cap"},
		"access past the ceiling":  {map[ResourceKind]ResourceLifetimes{ResourceModel: {Access: 2 * time.Hour}}, "access token of model"},
		"access under the floor":   {map[ResourceKind]ResourceLifetimes{ResourceModel: {Access: time.Minute}}, "access token of model"},
		"a negative cap":           {map[ResourceKind]ResourceLifetimes{ResourceModel: {Session: -time.Hour}}, "session cap of model"},
		"the administration":       {map[ResourceKind]ResourceLifetimes{ResourceAdminMCP: {Access: time.Hour}}, "have no setting"},
		"a resource that is none":  {map[ResourceKind]ResourceLifetimes{"other": {Access: time.Hour}}, "is not a resource"},
		"the administration, zero": {map[ResourceKind]ResourceLifetimes{ResourceAdminMCP: {}}, "have no setting"},
	} {
		resources, err := NewResourcesWithLifetimes(tableOrigin, test.set)
		if !errors.Is(err, ErrLifetime) || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: error = %v, want one that says %q", name, err, test.want)
		}
		if _, ok := resources.Lookup(tableOrigin + "/llm"); ok {
			t.Errorf("%s: a refused setting still produced resources", name)
		}
	}
}

func TestAShorterCapAloneShortensTheDefaultIdleTime(t *testing.T) {
	configured, err := NewResourcesWithLifetimes(tableOrigin, map[ResourceKind]ResourceLifetimes{
		ResourceModel: {Session: 7 * 24 * time.Hour},
	})
	if err != nil {
		t.Fatal(err)
	}
	model, _ := configured.Lookup(tableOrigin + "/llm")
	if want := (ResourceLifetimes{Access: 15 * time.Minute, Idle: 7 * 24 * time.Hour, Session: 7 * 24 * time.Hour}); model.Lifetimes != want {
		t.Errorf("model = %+v, want %+v", model.Lifetimes, want)
	}
}

func TestTheDefaultCeilingsAreAcceptedExactly(t *testing.T) {
	if _, err := NewResourcesWithLifetimes(tableOrigin, map[ResourceKind]ResourceLifetimes{
		ResourceModel: {Access: MaxAccessTokenTTL, Idle: MaxCodingIdleTTL, Session: MaxCodingSessionTTL},
	}); err != nil {
		t.Fatalf("the ceilings themselves: %v", err)
	}
}

// The SQL of RevokeKind(project_mcp) must match the path ProjectMCPPath writes
// and projectOfPath reads: a compiler cannot see a string in SQL (ADR-0068).
func TestAudienceOfKindProjectMCPMatchesTheGUIDPath(t *testing.T) {
	m := regexp.MustCompile(`'project_mcp' THEN [^~]*~ '([^']+)'`).FindStringSubmatch(audienceOfKind)
	if m == nil {
		t.Fatal("no project_mcp pattern in audienceOfKind")
	}
	re := regexp.MustCompile(m[1])
	const guid = "0190a3b4-5c6d-7e8f-9a0b-1c2d3e4f5a6b"
	id, ok := objectids.Param[objectids.ProjectID](guid)
	if !ok {
		t.Fatal("test GUID not accepted")
	}
	path := ProjectMCPPath(id)
	if !re.MatchString(path) {
		t.Fatalf("revocation SQL does not match the written path %q", path)
	}
	if _, ok := projectOfPath(path); !ok {
		t.Fatalf("projectOfPath does not read %q", path)
	}
	for _, bad := range []string{"/app/12/mcp", "/app/" + guid + "/mcp/console", "/app/" + strings.ToUpper(guid) + "/mcp", "/mcp/console"} {
		if re.MatchString(bad) {
			t.Errorf("revocation SQL matches %q", bad)
		}
	}
}
