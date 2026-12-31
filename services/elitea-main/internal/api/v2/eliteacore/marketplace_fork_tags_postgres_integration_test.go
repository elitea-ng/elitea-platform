package eliteacore_test

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"testing"
)

// TestHireForkKeepsTheTagsOfThePublishedVersion is #4973: an agent that carries
// tags is published, and a project hires it as a fork. The fork keeps the tags,
// so it passes the "no tags defined" check of its own publish.
func TestHireForkKeepsTheTagsOfThePublishedVersion(t *testing.T) {
	h := newMarketplaceHarness(t)
	agent := h.seedAgent(2, "Tagged Helper", nil)
	ctx := context.Background()
	const schema = "p_00000000000000000000000000000002"
	tags := []string{"qa_parity", "review"}
	for _, name := range tags {
		var tagID string
		if err := h.pool.QueryRow(ctx, fmt.Sprintf(
			`INSERT INTO %s.tags (name, data) VALUES ($1, '{}'::jsonb) RETURNING id::text`, schema), name).Scan(&tagID); err != nil {
			t.Fatalf("seed tag %q: %v", name, err)
		}
		if _, err := h.pool.Exec(ctx, fmt.Sprintf(
			`INSERT INTO %s.application_version_tag_association (version_id, tag_id) VALUES ($1, $2::uuid)`, schema), agent.versionID, tagID); err != nil {
			t.Fatalf("seed association %q: %v", name, err)
		}
	}
	h.publish(agent, "v1", "")
	listing := h.listingID("Tagged Helper")
	version := h.currentVersionID(listing)

	status, body := h.do(h.router, http.MethodPost, "/elitea_core/marketplace_hire/prompt_lib/00000000-0000-0000-0000-000000000002", hireBody(listing, version, "fork"))
	if status != http.StatusCreated {
		t.Fatalf("fork = %d %v", status, body)
	}
	rows, err := h.pool.Query(ctx, `
		SELECT t.name FROM p_00000000000000000000000000000002.application_version_tag_association a
		JOIN p_00000000000000000000000000000002.tags t ON t.id = a.tag_id
		WHERE a.version_id = $1::uuid ORDER BY t.name`, body["version_id"])
	if err != nil {
		t.Fatalf("read the tags of the fork: %v", err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		got = append(got, name)
	}
	if !reflect.DeepEqual(got, tags) {
		t.Errorf("tags of the fork = %v, want %v", got, tags)
	}
	// The catalogue twin carries them too, so the Agent Hub shows the tags.
	var inCatalogue int
	if err := h.pool.QueryRow(ctx, `
		SELECT count(*) FROM p_00000000000000000000000000000001.application_version_tag_association a
		JOIN p_00000000000000000000000000000001.tags t ON t.id = a.tag_id WHERE t.name = $1`, tags[0]).Scan(&inCatalogue); err != nil {
		t.Fatalf("read the catalogue tags: %v", err)
	}
	if inCatalogue != 1 {
		t.Errorf("catalogue versions tagged %q = %d, want 1", tags[0], inCatalogue)
	}
}
