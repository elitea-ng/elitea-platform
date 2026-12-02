package scimdirectory

// The administration roles a binding editor offers (ADR-0059 R4.4b, issue
// 2622): every administration role of the deployment, each with whether a
// group may give it and, when not, the reason. The rule is the one
// bindableAdministrationRole applies at the write and at every push; this
// file only lists its answers, so the console re-implements no rule.

import (
	"context"
	"fmt"
	"slices"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
)

// The codes of a role a group may not give. Clients key their message on
// these, so they are stable.
const (
	// NotBindableTopRole: super_admin or admin.
	NotBindableTopRole = "top_role"
	// NotBindableCustom: no built-in seed row (a custom role, or a custom
	// role that uses a built-in name).
	NotBindableCustom = "custom_role"
	// NotBindableMarker: a built-in role whose set the registry does not
	// declare (as_found, unassignable).
	NotBindableMarker = "not_declared"
)

// AdministrationRoleOption is one administration role, as a binding editor
// offers it.
type AdministrationRoleOption struct {
	Name string
	// DisplayName is the built-in role's console name, "" for a custom role.
	DisplayName string
	Bindable    bool
	// Code and Reason say why the role is not bindable; both "" when it is.
	Code   string
	Reason string
}

// AdministrationRoleOptions answers every administration role of the
// deployment: the built-in ones in console order, then the custom ones by
// name.
func AdministrationRoleOptions(ctx context.Context, q adminaccess.Querier) ([]AdministrationRoleOption, error) {
	var seeded bool
	if err := q.QueryRow(ctx,
		`SELECT to_regclass('elitea_auth.admin_role_seeds') IS NOT NULL`).Scan(&seeded); err != nil {
		return nil, fmt.Errorf("scimdirectory: look for the built-in role record: %w", err)
	}
	// Without the built-in record no role is built-in, so no role is
	// bindable: the same answer the write gives (bindableAdministrationRole).
	marker := `NULL::text`
	join := ``
	if seeded {
		marker = `seed.marker`
		join = `LEFT JOIN elitea_auth.admin_role_seeds AS seed ON seed.role_id = role.id`
	}
	rows, err := q.Query(ctx, `
SELECT role.name, `+marker+`
FROM public.auth_core__role AS role
`+join+`
WHERE role.mode = $1
ORDER BY role.name`, adminaccess.ModeAdministration)
	if err != nil {
		return nil, fmt.Errorf("scimdirectory: list the administration roles: %w", err)
	}
	defer rows.Close()
	var builtIn, custom []AdministrationRoleOption
	order := map[string]int{}
	for i, role := range adminaccess.BuiltInRoles() {
		order[role.Name] = i
	}
	for rows.Next() {
		var (
			option AdministrationRoleOption
			seed   *string
		)
		if err := rows.Scan(&option.Name, &seed); err != nil {
			return nil, fmt.Errorf("scimdirectory: list the administration roles: %w", err)
		}
		classifyOption(&option, seed)
		if seed != nil {
			builtIn = append(builtIn, option)
		} else {
			custom = append(custom, option)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("scimdirectory: list the administration roles: %w", err)
	}
	sortByConsoleOrder(builtIn, order)
	return append(builtIn, custom...), nil
}

// classifyOption applies the rule of bindableAdministrationRole to one role
// with its seed marker (nil without a seed row).
func classifyOption(option *AdministrationRoleOption, seed *string) {
	if seed != nil {
		if role, ok := adminaccess.LookupBuiltInRole(option.Name); ok {
			option.DisplayName = role.DisplayName
		}
	}
	switch {
	case option.Name == adminaccess.RoleSuperAdmin || option.Name == adminaccess.RoleAdmin:
		option.Code, option.Reason = NotBindableTopRole, notBindableTopRole
	case seed == nil:
		option.Code, option.Reason = NotBindableCustom, notBindableCustom
	case *seed != string(adminaccess.MarkerDeclared):
		option.Code, option.Reason = NotBindableMarker, notBindableMarker
	default:
		option.Bindable = true
	}
}

func sortByConsoleOrder(options []AdministrationRoleOption, order map[string]int) {
	rank := func(name string) int {
		if i, ok := order[name]; ok {
			return i
		}
		return len(order)
	}
	slices.SortStableFunc(options, func(a, b AdministrationRoleOption) int {
		return rank(a.Name) - rank(b.Name)
	})
}
