/** The run history's server-side filters (client contract 1.147): how the run started, and which saved version. */
import type { ReactNode } from "react";

import Box from "@mui/material/Box";
import MenuItem from "@mui/material/MenuItem";
import TextField from "@mui/material/TextField";

import { t } from "@/shared/i18n";

import type { RunHistoryPanelProps } from "./RunHistoryPanel.types";

/** `test`: the editor's Test contexts (the history as it always was); the other two are runs a trigger started. */
type RunStart = "test" | "schedule" | "webhook";
const ALL_VERSIONS = "";

export interface RunHistoryFilterValue {
  readonly start: RunStart;
  readonly versionId: string;
}

export const DEFAULT_RUN_FILTER: RunHistoryFilterValue = { start: "test", versionId: ALL_VERSIONS };

export function RunHistoryFilters({
  value,
  onChange,
  versions,
}: {
  readonly value: RunHistoryFilterValue;
  readonly onChange: (next: RunHistoryFilterValue) => void;
  readonly versions: RunHistoryPanelProps["versions"];
}): ReactNode {
  return (
    <Box data-testid="run-history-filters" sx={{ display: "flex", gap: 1.5, flexWrap: "wrap" }}>
      <TextField
        select
        size="small"
        label={t("entities.runHistory.startedBy", "Started by")}
        value={value.start}
        onChange={(event) => onChange({ ...value, start: event.target.value as RunStart })}
        slotProps={{ htmlInput: { "data-testid": "run-history-start-filter" } }}
      >
        <MenuItem value="test">{t("entities.runHistory.startedByTest", "Test in the editor")}</MenuItem>
        <MenuItem value="schedule">{t("entities.runHistory.startedBySchedule", "Schedule")}</MenuItem>
        <MenuItem value="webhook">{t("entities.runHistory.startedByWebhook", "Webhook")}</MenuItem>
      </TextField>
      {versions !== undefined && versions.length > 0 && (
        <TextField
          select
          size="small"
          label={t("entities.runHistory.versionFilter", "Version")}
          value={value.versionId}
          onChange={(event) => onChange({ ...value, versionId: event.target.value })}
          slotProps={{ htmlInput: { "data-testid": "run-history-version-filter" } }}
        >
          <MenuItem value={ALL_VERSIONS}>{t("entities.runHistory.allVersions", "All versions")}</MenuItem>
          {versions.map((version) => (
            <MenuItem key={String(version.id)} value={String(version.id)}>
              {version.name}
            </MenuItem>
          ))}
        </TextField>
      )}
    </Box>
  );
}
