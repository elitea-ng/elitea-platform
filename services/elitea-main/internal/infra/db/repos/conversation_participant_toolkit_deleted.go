package repos

import (
	"context"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/conversations"
)

const participantEntityToolkit = "toolkit"

// enrichToolkitParticipantDeletion sets `meta.toolkit_deleted` on a toolkit
// participant whose toolkit was deleted from the conversation's own project
// (#4081). An agent turn runs without such a toolkit (ResolveCurrentApplicationTurn),
// so the chat must tell the person which one is gone.
//
// A participant of another project is not judged: this read has no standing in
// that project, and the turn refuses it. A failed read leaves the participants
// as read, like the enrichments of the agent participants.
func (r *ConversationsRepo) enrichToolkitParticipantDeletion(ctx context.Context, s string, items []conversations.Participant) {
	toolkits := map[objectids.ToolkitID][]int{}
	for i := range items {
		if items[i].EntityName != participantEntityToolkit {
			continue
		}
		id, okID := guidOf[objectids.ToolkitID](items[i].EntityMeta["id"])
		project, okProject := guidOf[objectids.ProjectID](items[i].EntityMeta["project_id"])
		if okID && okProject && schema(project.String()) == s {
			toolkits[id] = append(toolkits[id], i)
		}
	}
	if len(toolkits) == 0 {
		return
	}
	ids := make([]objectids.ToolkitID, 0, len(toolkits))
	for id := range toolkits {
		ids = append(ids, id)
	}
	rows, err := r.pool.Query(ctx, fmt.Sprintf(`SELECT id FROM %s.elitea_tools WHERE id = ANY($1::uuid[])`, s), ids)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var id objectids.ToolkitID
		if err := rows.Scan(&id); err != nil {
			return
		}
		delete(toolkits, id)
	}
	if rows.Err() != nil {
		return
	}
	for _, indexes := range toolkits {
		for _, i := range indexes {
			if items[i].Meta == nil {
				items[i].Meta = map[string]any{}
			}
			items[i].Meta["toolkit_deleted"] = true
		}
	}
}
