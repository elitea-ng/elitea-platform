package guidswitch

import "strings"

const onlyInConverted = ": only in the converted database"

// SplitHarmless parts the differences that Compare found into those that stop an
// upgrade and those that it only reports.
//
// Compare is strict, and the tests hold the conversion to it. A real database may
// hold more than the product made: an index that an operator added, a reporting
// view or table, or an index that running the first schema file once more brought
// back. None of these changes how the servers read and write, and all of them were
// there before the upgrade, so none may stop it. What stays blocking is everything
// that is missing or different, and an additional column, constraint, trigger or
// unique index on a table of the product: these take part in each write.
func SplitHarmless(differences []string, converted, fresh Signature) (blocking, harmless []string) {
	for _, d := range differences {
		if key, ok := strings.CutSuffix(d, onlyInConverted); ok && harmlessExtra(key, converted[key], fresh) {
			harmless = append(harmless, d)
			continue
		}
		blocking = append(blocking, d)
	}
	return blocking, harmless
}

func harmlessExtra(key, value string, fresh Signature) bool {
	kind, rest, _ := strings.Cut(key, " ")
	if kind == "table" || kind == "function" {
		return true
	}
	table, _, _ := cutLast(rest, ".")
	if _, ofTheProduct := fresh["table "+table]; !ofTheProduct {
		return true
	}
	return kind == "index" && strings.HasPrefix(value, "unique=false ") && !strings.Contains(value, "unique=true")
}
