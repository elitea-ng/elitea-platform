package api_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// TestOnlyTheProvisionerReachesTheOwnerPool is a source gate for the owner
// seam of issue 2965.
//
// elitea-main serves traffic as the database app role, which has DML rights
// only. It also holds a second, small pool that connects as the OWNER role
// (DATABASE_OWNER_URL), for the tenant schema DDL of project provisioning and
// the save of the platform admin_audit retention policy (issue 3579), and
// nothing else. That pool can CREATE, ALTER and DROP every object. The
// guarantee is only as narrow as the code that can reach it, so this gate
// fails when the pool or its DSN leaks to another place:
//
//   - the string "DATABASE_OWNER_URL" appears only in the composition root
//     file that opens the pool;
//   - the RouterConfig field TenantOwnerPool is named only where main sets it
//     and where the router hands it to the provisioner;
//   - projectprovisioning.WithTenantOwner is called only by the router;
//   - RetentionPolicyRepo.WithAuditPolicyOwner is called only where main
//     builds the retention administration handler (issue 3579): shared 0389
//     lets only the owner write the platform admin_audit retention row, so
//     the app role cannot shorten the audit retention window, and that one
//     row is saved on the owner pool;
//   - Provisioner.ProvisionTenantSchema and Provisioner.DropTenantSchema, which
//     run one owner operation for any project id without the pipeline's
//     checks, are called by no production code at all: they exist for the
//     roles integration test (internal/infra/db) only.
//
// A behavioural test cannot see "nobody else uses this pool", so the gate
// reads the source. To widen the seam, change this list in the same pull
// request and say in it why the new path needs owner rights.
func TestOnlyTheProvisionerReachesTheOwnerPool(t *testing.T) {
	t.Parallel()
	root := repoRootFrom(t)

	allowed := map[string]map[string]bool{
		"DATABASE_OWNER_URL": {"cmd/elitea-main/tenant_owner_pool.go": true},
		"TenantOwnerPool":    {"cmd/elitea-main/main.go": true, "internal/api/router.go": true},
		"WithTenantOwner": {
			"internal/api/router.go": true,
			// The declaration itself.
			"internal/application/projectprovisioning/tenant_owner.go": true,
		},
		// The platform admin_audit retention row (issue 3579): the single
		// injection site in cmd/elitea-main hands the owner pool to the
		// retention store as a narrow AuditPolicyOwner (one transaction to
		// write that row); the store itself never names the owner DSN.
		"WithAuditPolicyOwner": {
			"cmd/elitea-main/main.go": true,
			// The declaration itself.
			"internal/infra/db/repos/retention_policy.go": true,
		},
		// Declared, never called outside tests.
		"ProvisionTenantSchema": {"internal/application/projectprovisioning/tenant_owner.go": true},
		"DropTenantSchema":      {"internal/application/projectprovisioning/tenant_owner.go": true},
	}
	seen := map[string]int{}
	var findings []string
	parsed := 0

	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			switch entry.Name() {
			case "vendor", "testdata", "node_modules":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		parsed++
		note := func(name string) {
			seen[name]++
			if !allowed[name][rel] {
				findings = append(findings, rel+" names "+name)
			}
		}
		ast.Inspect(file, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.BasicLit:
				if n.Kind == token.STRING {
					if value, err := strconv.Unquote(n.Value); err == nil && strings.Contains(value, "DATABASE_OWNER_URL") {
						note("DATABASE_OWNER_URL")
					}
				}
			case *ast.SelectorExpr:
				switch n.Sel.Name {
				case "TenantOwnerPool", "WithTenantOwner", "WithAuditPolicyOwner", "ProvisionTenantSchema", "DropTenantSchema":
					note(n.Sel.Name)
				}
			case *ast.KeyValueExpr:
				if key, ok := n.Key.(*ast.Ident); ok && key.Name == "TenantOwnerPool" {
					note("TenantOwnerPool")
				}
			case *ast.FuncDecl:
				switch n.Name.Name {
				case "WithTenantOwner", "WithAuditPolicyOwner", "ProvisionTenantSchema", "DropTenantSchema":
					note(n.Name.Name)
				}
			case *ast.Field:
				for _, name := range n.Names {
					if name.Name == "TenantOwnerPool" {
						note("TenantOwnerPool")
					}
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatalf("scan %s: %v", root, err)
	}
	if parsed == 0 {
		t.Fatal("parsed no Go files; the gate measured nothing")
	}
	// The gate must see the seam it guards, or a rename hides a leak.
	for name := range allowed {
		if seen[name] == 0 {
			t.Errorf("found no use of %s at all: the seam was renamed. Update this gate with it", name)
		}
	}
	sort.Strings(findings)
	for _, finding := range findings {
		t.Errorf("%s: only the tenant provisioner may reach the database owner pool (issue 2965). "+
			"Keep the owner role to the tenant schema DDL, or widen this gate on purpose and say why", finding)
	}
}
