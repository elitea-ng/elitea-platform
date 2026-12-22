import type { ReactNode } from "react";

import List from "@mui/material/List";
import ListItemButton from "@mui/material/ListItemButton";
import ListItemText from "@mui/material/ListItemText";

import { EditorTestContext, type ConversationSummary } from "@/shared/api/generated/model";
import { t } from "@/shared/i18n";

import type { RunHistoryPanelProps } from "./RunHistoryPanel.types";

/** The saved version a Test context was made on, by name when the caller knows its versions. */
export function contextVersionName(row: ConversationSummary, versions: RunHistoryPanelProps["versions"]): string {
  const identity = EditorTestContext.safeParse(row.meta?.["editor_test"]);
  const versionId = identity.success ? identity.data.application_version_id : "";
  return versions?.find((version) => String(version.id) === versionId)?.name ?? versionId;
}

export function ContextList({
  rows,
  selected,
  onSelect,
  versions,
}: {
  readonly rows: readonly ConversationSummary[];
  readonly selected: ConversationSummary | undefined;
  readonly onSelect: (id: number) => void;
  readonly versions: RunHistoryPanelProps["versions"];
}): ReactNode {
  return (
    <List dense data-testid="editor-test-contexts">
      {rows.map((row) => {
        const name = contextVersionName(row, versions);
        return (
          <ListItemButton
            key={row.id}
            selected={row.id === selected?.id}
            onClick={() => onSelect(row.id)}
            data-testid="editor-test-context"
          >
            <ListItemText
              primary={row.name}
              secondary={t(
                "entities.runHistory.savedVersion",
                "Saved version {{version}}",
                { version: name },
              )}
            />
          </ListItemButton>
        );
      })}
    </List>
  );
}
