/** The runs a schedule or a webhook started: one conversation each, with the trace of the selected one. */
import type { ReactNode } from "react";

import type { ConversationSummary } from "@/shared/api/generated/model";
import { t } from "@/shared/i18n";
import { ListRow, ListRows } from "@/shared/ui/list-row";

import { RunHistoryTrace } from "./RunHistoryTrace";

export function TriggerRunList({
  projectId,
  rows,
  selected,
  onSelect,
}: {
  readonly projectId: string;
  readonly rows: readonly ConversationSummary[];
  readonly selected: ConversationSummary | undefined;
  readonly onSelect: (id: number) => void;
}): ReactNode {
  return (
    <>
      <ListRows dense data-testid="trigger-runs" aria-label={t("entities.runHistory.triggerRuns", "Runs")}>
        {rows.map((row) => (
          <ListRow
            key={row.id}
            selected={row.id === selected?.id}
            onClick={() => onSelect(row.id)}
            data-testid="trigger-run"
            primary={row.name}
            secondary={new Date(row.created_at).toLocaleString()}
          />
        ))}
      </ListRows>
      {selected !== undefined && (
        <RunHistoryTrace
          key={selected.id}
          projectId={projectId}
          conversationId={String(selected.id)}
        />
      )}
    </>
  );
}
