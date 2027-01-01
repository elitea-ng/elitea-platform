package repos

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
)

// asciiPunctuation becomes spaces before a text is read as words. Without it
// PostgreSQL's parser takes "CI/CD", "sales@desk" or "report-2026" as one token
// of its own kind, which a word of a query never matches.
const asciiPunctuation = "!\"#$%&'()*+,-./:;<=>?@[\\]^_`{|}~"

// wantedItemsSQL is the visible items of the asked kinds and tags with their
// words by field. %s is findableApplications.sql.
const wantedItemsSQL = `
WITH visible (id, version_id, kind, name, description, tags, is_foreign) AS MATERIALIZED (%s
), wanted AS MATERIALIZED (
    SELECT v.*,
           setweight(to_tsvector('simple', translate(v.name, %[2]s, repeat(' ', 32))), 'A') ||
           setweight(to_tsvector('simple', translate(array_to_string(v.tags, ' '), %[2]s, repeat(' ', 32))), 'B') ||
           setweight(to_tsvector('simple', translate(left(v.description, 8000), %[2]s, repeat(' ', 32))), 'C') AS words
    FROM visible AS v
    WHERE v.kind = ANY (%[3]s::text[])
      AND NOT EXISTS (
          SELECT 1 FROM unnest(%[4]s::text[]) AS asked(tag)
          WHERE NOT EXISTS (SELECT 1 FROM unnest(v.tags) AS has(tag) WHERE lower(btrim(has.tag)) = asked.tag))
)`

// searchByWordsSQL ranks the visible agents and pipelines by the words of a
// query, on top of wantedItemsSQL.
//
// The words are joined with OR, not AND as websearch_to_tsquery does: a model
// writes a need ("something that can summarise travel bookings"), and one word
// that no field holds would then hide the right item. A row's score is the sum
// over the words of
//
//   - where the word is: name 4, tag 2, description 1, and 2 when it is only
//     inside a word of the name ("mail" in "Email Sender"; not for two ASCII
//     letters, which are inside many words); and
//   - how rare it is among the visible items, ln(1 + items / items with the
//     word), so that "that", "for" or a team name shared by hundreds of items
//     weigh little, in any language and with no list of stop words.
//
// Each word matches the start of a word. The words are parameters, made of
// letters, digits and marks only (agentexecution.SearchTerms), so no text of a
// query is an operator of to_tsquery and none is an error. Ties go to the name.
//
// Nothing is stored or indexed: the text is read per search, which took
// about 20 ms for 1,000 items and 110 ms for 5,000.
const searchByWordsSQL = wantedItemsSQL + `, terms AS MATERIALIZED (
    SELECT n, term,
           to_tsquery('simple', term || ':*A') AS in_name,
           to_tsquery('simple', term || ':*B') AS in_tag,
           to_tsquery('simple', term || ':*') AS anywhere,
           char_length(term) > 2 OR octet_length(term) > char_length(term) AS inside
    FROM unnest(%[5]s::text[]) WITH ORDINALITY AS asked(term, n)
), placed AS MATERIALIZED (
    SELECT w.*, ARRAY(
        SELECT CASE WHEN w.words @@ t.in_name THEN 4
                    WHEN w.words @@ t.in_tag THEN 2
                    WHEN t.inside AND strpos(lower(w.name), t.term) > 0 THEN 2
                    WHEN w.words @@ t.anywhere THEN 1
                    ELSE 0 END
        FROM terms AS t
        ORDER BY t.n) AS places
    FROM wanted AS w
), rarity AS MATERIALIZED (
    SELECT p.n, ln(1 + count(*)::float8 / nullif(count(*) FILTER (WHERE p.place > 0), 0)) AS weight
    FROM placed
    CROSS JOIN LATERAL unnest(placed.places) WITH ORDINALITY AS p(place, n)
    GROUP BY p.n
), scored AS (
    SELECT placed.*, (
        SELECT sum(p.place * r.weight ORDER BY p.n)
        FROM unnest(placed.places) WITH ORDINALITY AS p(place, n)
        JOIN rarity AS r USING (n)
        WHERE p.place > 0) AS score
    FROM placed
)
SELECT id, version_id, kind, name, description, tags, is_foreign, count(*) OVER ()
FROM scored
WHERE %[6]s::boolean OR score IS NOT NULL
ORDER BY score DESC NULLS LAST, name, kind, description
LIMIT %[7]s`

// similarWordsSQL is the second pass: the items with a word that is similar to a
// word of the query (agentexecution.SimilarWordRunes), without the ones the
// first pass found. The score is made as in searchByWordsSQL. The rule finds the
// forms of a word that differ after its stem and the compounds that begin with
// it. The places of the words stay with their item, as in the first pass: a join
// by item made the time grow with the square of the items found.
const similarWordsSQL = wantedItemsSQL + `, asked AS MATERIALIZED (
    SELECT n, word, char_length(word) AS letters FROM unnest(%[5]s::text[]) WITH ORDINALITY AS asked(word, n)
), placed AS MATERIALIZED (
    SELECT w.*, ARRAY(
        SELECT max(CASE WHEN l.lexeme IS NULL THEN 0 WHEN 'A' = ANY (l.weights) THEN 4 WHEN 'B' = ANY (l.weights) THEN 2 ELSE 1 END)
        FROM asked AS a
        LEFT JOIN unnest(w.words) AS l
               ON left(l.lexeme, %[6]s::int) = left(a.word, %[6]s::int)
              AND char_length(l.lexeme) >= greatest(%[6]s::int, (least(char_length(l.lexeme), a.letters) * 3 + 4) / 5)
              AND left(l.lexeme, greatest(%[6]s::int, (least(char_length(l.lexeme), a.letters) * 3 + 4) / 5)) = left(a.word, greatest(%[6]s::int, (least(char_length(l.lexeme), a.letters) * 3 + 4) / 5))
        GROUP BY a.n
        ORDER BY a.n) AS places
    FROM wanted AS w
), rarity AS MATERIALIZED (
    SELECT p.n, ln(1 + count(*)::float8 / nullif(count(*) FILTER (WHERE p.place > 0), 0)) AS weight
    FROM placed
    CROSS JOIN LATERAL unnest(placed.places) WITH ORDINALITY AS p(place, n)
    GROUP BY p.n
), scored AS (
    SELECT placed.*, (
        SELECT sum(p.place * r.weight ORDER BY p.n)
        FROM unnest(placed.places) WITH ORDINALITY AS p(place, n)
        JOIN rarity AS r USING (n)
        WHERE p.place > 0) AS score
    FROM placed
)
SELECT id, version_id, kind, name, description, tags, is_foreign, count(*) OVER ()
FROM scored
WHERE score IS NOT NULL AND id <> ALL (%[7]s::uuid[])
ORDER BY score DESC, name, kind, description
LIMIT %[8]s`

// projectNamesSQL is the number of visible items and some of their names, spread
// evenly over the names in order, so that they show the languages in use better
// than the first ones do.
const projectNamesSQL = `
WITH visible (id, version_id, kind, name, description, tags, is_foreign) AS MATERIALIZED (%s
), numbered AS (
    SELECT name, row_number() OVER (ORDER BY name, kind, description) - 1 AS place, count(*) OVER () AS total
    FROM visible
)
SELECT total, name
FROM numbered
WHERE total <= %[2]s::int OR place = 0 OR place * %[2]s::int / total <> (place - 1) * %[2]s::int / total
ORDER BY place`

// searchCapabilitiesByWords is the search of the modes after legacy (ADR-0080).
// The rule of what can be found is part of the statement. An empty
// query lists the items by name; one with no word in it finds nothing. The
// second pass runs only when the first fills fewer rows than asked, and the
// names are read only when neither found anything.
func (r *OrchestratorCapabilitiesRepository) searchCapabilitiesByWords(
	ctx context.Context,
	req agentexecutionapp.SearchCapabilitiesRequest,
) (agentexecutionapp.SearchCapabilitiesOutcome, error) {
	var none agentexecutionapp.SearchCapabilitiesOutcome
	schema, err := tenantSchema(req.ProjectID.String())
	if err != nil {
		return none, agentexecutionapp.ErrCapabilityNotFound
	}
	access, err := r.resolveAccessOrPropagate(ctx, schema, req.ActorUserID)
	if err != nil {
		return none, err
	}
	rule, err := r.findable(ctx, schema, req.ProjectID, access)
	if err != nil || rule.allStopped {
		return none, err
	}
	toolkits := findToolkits(ctx, r.toolkits, schema, req.ProjectID, access, req.Mode)
	visible, visibleArgs := rule.sql()
	tags := make([]string, 0, len(req.Tags))
	for _, tag := range req.Tags {
		if tag = strings.ToLower(strings.TrimSpace(tag)); tag != "" {
			tags = append(tags, tag)
		}
	}
	listsAll := strings.TrimSpace(req.Query) == ""
	var outcome agentexecutionapp.SearchCapabilitiesOutcome
	err = r.projects.WithinProjectTx(ctx, req.ProjectID,
		pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadOnly},
		func(tx sqlExecutor) error {
			foundToolkits, err := toolkits.list(ctx, tx)
			if err != nil {
				return err
			}
			visible, visibleArgs := withToolkitRows(visible, visibleArgs, foundToolkits)
			defer func() { useToolkitLines(outcome.Items, foundToolkits) }()
			first := statementArgs{args: slices.Clone(visibleArgs)}
			query := fmt.Sprintf(searchByWordsSQL, visible, first.bind(asciiPunctuation)+"::text", first.bind(req.Kinds), first.bind(tags),
				first.bind(agentexecutionapp.SearchTerms(req.Query)), first.bind(listsAll), first.bind(req.Limit))
			if err := readSearchRows(ctx, tx, query, first.args, false, &outcome); err != nil {
				return err
			}
			if listsAll || len(outcome.Items) >= req.Limit {
				return nil
			}
			if words := agentexecutionapp.SimilarWords(req.Query); len(words) > 0 {
				found := make([]string, 0, len(outcome.Items))
				for _, item := range outcome.Items {
					found = append(found, item.ID.String())
				}
				second := statementArgs{args: slices.Clone(visibleArgs)}
				query = fmt.Sprintf(similarWordsSQL, visible, second.bind(asciiPunctuation)+"::text", second.bind(req.Kinds), second.bind(tags),
					second.bind(words), second.bind(agentexecutionapp.SimilarWordRunes), second.bind(found), second.bind(req.Limit-len(found)))
				if err := readSearchRows(ctx, tx, query, second.args, true, &outcome); err != nil {
					return err
				}
			}
			if len(outcome.Items) > 0 {
				return nil
			}
			names := statementArgs{args: slices.Clone(visibleArgs)}
			query = fmt.Sprintf(projectNamesSQL, visible, names.bind(agentexecutionapp.ProjectNamesShown))
			return readProjectNames(ctx, tx, query, names.args, &outcome)
		})
	if err != nil {
		return none, fmt.Errorf("search visible capabilities by words: %w", err)
	}
	return outcome, nil
}

// statementArgs are the parameters of one statement, in order.
type statementArgs struct{ args []any }

func (s *statementArgs) bind(value any) string {
	s.args = append(s.args, value)
	return fmt.Sprintf("$%d", len(s.args))
}

// readSearchRows adds the rows of one pass and its number of matches.
func readSearchRows(ctx context.Context, tx sqlExecutor, query string, args []any, similar bool, outcome *agentexecutionapp.SearchCapabilitiesOutcome) error {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	var matching uint32
	for rows.Next() {
		var (
			id        objectids.ApplicationID
			versionID objectids.ApplicationVersionID
			entry     = agentexecutionapp.CapabilityEntry{Trust: "trusted", Similar: similar}
			foreign   bool
		)
		if err := rows.Scan(&id, &versionID, &entry.Kind, &entry.Name, &entry.Summary, &entry.Tags, &foreign, &matching); err != nil {
			return err
		}
		if foreign {
			entry.Trust = "untrusted"
		}
		entry.ID, entry.VersionID = objectids.ObjectID(id), objectids.ObjectID(versionID)
		outcome.Items = append(outcome.Items, entry)
	}
	outcome.TotalMatching += matching
	return rows.Err()
}

func readProjectNames(ctx context.Context, tx sqlExecutor, query string, args []any, outcome *agentexecutionapp.SearchCapabilitiesOutcome) error {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&outcome.ProjectItems, &name); err != nil {
			return err
		}
		outcome.ProjectNames = append(outcome.ProjectNames, name)
	}
	return rows.Err()
}
