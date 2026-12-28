package mcp

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
	"regexp"
	"strconv"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// guidText is the canonical text of the test GUID for the number n: what an
// argument or a JSON body carries where the number of a row once stood.
func guidText(n uint64) string { return objectids.ObjectIDFromTestNumber(n).String() }

// homeProjectText is the GUID text of the project every PostgreSQL test starts
// with (dbtest.DefaultProject).
var homeProjectText = guidText(1)

// otherProjectText is the GUID text of the second project of the tests that
// need one.
var otherProjectText = guidText(2)

// homeSchemaText is the tenant schema of the home project.
var homeSchemaText = "p_" + strings.ReplaceAll(homeProjectText, "-", "")

var guidMark = regexp.MustCompile(`@(\d+)`)

// withGUIDs gives every @N of a SQL text as the quoted GUID of the test number N.
func withGUIDs(sql string) string {
	return guidMark.ReplaceAllStringFunc(sql, func(mark string) string {
		n, err := strconv.ParseUint(mark[1:], 10, 64)
		if err != nil {
			panic(err)
		}
		return "'" + guidText(n) + "'"
	})
}

var placeholderMark = regexp.MustCompile(`\$(\d+)`)

// execEach runs the statements of a SQL text one by one: a statement with
// parameters cannot share a prepared call with another. Every statement gets
// only the arguments that its placeholders name, renumbered from $1.
func execEach(ctx context.Context, pool *pgxpool.Pool, sql string, args ...any) error {
	for _, statement := range strings.Split(sql, ";") {
		if strings.TrimSpace(statement) == "" {
			continue
		}
		var own []any
		number := map[string]int{}
		statement = placeholderMark.ReplaceAllStringFunc(statement, func(mark string) string {
			if n, seen := number[mark]; seen {
				return "$" + strconv.Itoa(n)
			}
			index, _ := strconv.Atoi(mark[1:])
			own = append(own, args[index-1])
			number[mark] = len(own)
			return "$" + strconv.Itoa(len(own))
		})
		if _, err := pool.Exec(ctx, statement, own...); err != nil {
			return err
		}
	}
	return nil
}
