package repos

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
)

// asciiPunctuation becomes spaces before a text is read as words. Without it
// PostgreSQL's parser takes "CI/CD", "sales@desk" or "report-2026" as one token
// of its own kind, which a word of a query never matches.
const asciiPunctuation = "!\"#$%&'()*+,-./:;<=>?@[\\]^_`{|}~"

// searchByWordsSQL ranks the visible agents and pipelines by the words of a
// query. %s is visibleApplicationsSQL.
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
const searchByWordsSQL = `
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
), terms AS MATERIALIZED (
    SELECT term,
           to_tsquery('simple', term || ':*A') AS in_name,
           to_tsquery('simple', term || ':*B') AS in_tag,
           to_tsquery('simple', term || ':*') AS anywhere,
           char_length(term) > 2 OR octet_length(term) > char_length(term) AS inside
    FROM unnest(%[5]s::text[]) AS asked(term)
), hits AS MATERIALIZED (
    SELECT w.id, t.term,
           CASE WHEN w.words @@ t.in_name THEN 4
                WHEN w.words @@ t.in_tag THEN 2
                WHEN t.inside AND strpos(lower(w.name), t.term) > 0 THEN 2
                ELSE 1 END AS place
    FROM wanted AS w
    CROSS JOIN terms AS t
    WHERE w.words @@ t.anywhere OR (t.inside AND strpos(lower(w.name), t.term) > 0)
), rarity AS (
    SELECT term, ln(1 + (SELECT count(*) FROM wanted)::float8 / count(*)) AS weight
    FROM hits
    GROUP BY term
), scores AS (
    SELECT h.id, sum(h.place * r.weight) AS score
    FROM hits AS h
    JOIN rarity AS r USING (term)
    GROUP BY h.id
)
SELECT w.id, w.version_id, w.kind, w.name, w.description, w.tags, w.is_foreign, count(*) OVER ()
FROM wanted AS w
LEFT JOIN scores AS s ON s.id = w.id
WHERE %[6]s::boolean OR s.score IS NOT NULL
ORDER BY s.score DESC NULLS LAST, w.name, w.kind, w.description
LIMIT %[7]s`

// searchCapabilitiesByWords is the search of the modes after legacy (ADR-0080).
// Rights and filters are part of the statement. An empty query lists the items
// by name; one with no word in it finds nothing.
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
	visible, args := visibleApplicationsSQL(schema, req.ProjectID, access)
	bind := func(value any) string {
		args = append(args, value)
		return fmt.Sprintf("$%d", len(args))
	}
	tags := make([]string, 0, len(req.Tags))
	for _, tag := range req.Tags {
		if tag = strings.ToLower(strings.TrimSpace(tag)); tag != "" {
			tags = append(tags, tag)
		}
	}
	query := fmt.Sprintf(searchByWordsSQL, visible, bind(asciiPunctuation)+"::text", bind(req.Kinds), bind(tags),
		bind(agentexecutionapp.SearchTerms(req.Query)), bind(strings.TrimSpace(req.Query) == ""), bind(req.Limit))
	var outcome agentexecutionapp.SearchCapabilitiesOutcome
	err = r.projects.WithinProjectTx(ctx, req.ProjectID,
		pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadOnly},
		func(tx sqlExecutor) error {
			rows, err := tx.Query(ctx, query, args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var (
					id        objectids.ApplicationID
					versionID objectids.ApplicationVersionID
					entry     = agentexecutionapp.CapabilityEntry{Trust: "trusted"}
					foreign   bool
				)
				if err := rows.Scan(&id, &versionID, &entry.Kind, &entry.Name, &entry.Summary, &entry.Tags,
					&foreign, &outcome.TotalMatching); err != nil {
					return err
				}
				if foreign {
					entry.Trust = "untrusted"
				}
				entry.ID, entry.VersionID = objectids.ObjectID(id), objectids.ObjectID(versionID)
				outcome.Items = append(outcome.Items, entry)
			}
			return rows.Err()
		})
	if err != nil {
		return none, fmt.Errorf("search visible capabilities by words: %w", err)
	}
	return outcome, nil
}
