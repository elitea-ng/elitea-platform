/** Input, response and status filter of the editor Test history (#3786): all read from data the history already loads. */
import { useMemo, type ReactNode } from "react";

import Box from "@mui/material/Box";
import MenuItem from "@mui/material/MenuItem";
import TextField from "@mui/material/TextField";
import Typography from "@mui/material/Typography";

import type { EditorTestRun } from "@/shared/api/generated/model";
import { t } from "@/shared/i18n";

import { runMessagesOf, type RunMessages } from "../lib/runExchange";

export const ALL_STATES = "all";

/** The Test detail read embeds this many newest message groups, shared by the list rows and the selected run (no extra request). */
export const MESSAGE_WINDOW = 200;

export function messagesOfRun(
  groups: readonly Readonly<Record<string, unknown>>[] | undefined,
  run: EditorTestRun,
): RunMessages {
  return runMessagesOf(groups, run);
}

const entrySx = { whiteSpace: "pre-wrap", overflowWrap: "anywhere" } as const;

function Entry({ label, text, testId }: { readonly label: string; readonly text: string | undefined; readonly testId: string }): ReactNode {
  return (
    <Box data-testid={testId}>
      <Typography variant="labelSmall" color="role.textMuted">
        {label}
      </Typography>
      <Typography variant="bodyMedium" sx={entrySx}>
        {text ?? t("entities.runHistory.messageUnavailable", "Not available in the loaded history.")}
      </Typography>
    </Box>
  );
}

/** What was asked and what came back for the selected run. */
export function EditorTestRunExchange({ messages }: { readonly messages: RunMessages }): ReactNode {
  return (
    <Box sx={{ display: "flex", flexDirection: "column", gap: 1, marginBottom: 2 }} data-testid="editor-test-run-exchange">
      <Entry label={t("entities.runHistory.input", "Input")} text={messages.input} testId="editor-test-run-input" />
      <Entry label={t("entities.runHistory.response", "Response")} text={messages.response} testId="editor-test-run-response" />
    </Box>
  );
}

/** Narrows the loaded page by run state; the states offered are the ones on the page. */
export function RunStateFilter({
  runs,
  value,
  onChange,
}: {
  readonly runs: readonly EditorTestRun[];
  readonly value: string;
  readonly onChange: (next: string) => void;
}): ReactNode {
  const states = useMemo(() => [...new Set(runs.map((run) => run.state))].sort(), [runs]);
  const current = states.includes(value) ? value : ALL_STATES;
  if (states.length < 2 && current === ALL_STATES) return null;
  return (
    <TextField
      select
      size="small"
      label={t("entities.runHistory.statusFilter", "Status")}
      value={current}
      onChange={(event) => onChange(event.target.value)}
      slotProps={{ htmlInput: { "data-testid": "editor-test-run-status-filter" } }}
    >
      <MenuItem value={ALL_STATES}>{t("entities.runHistory.allStatuses", "All statuses")}</MenuItem>
      {states.map((state) => (
        <MenuItem key={state} value={state}>
          {state}
        </MenuItem>
      ))}
    </TextField>
  );
}
