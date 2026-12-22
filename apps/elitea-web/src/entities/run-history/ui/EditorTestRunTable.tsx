/**
 * The runs of one editor Test as a table (#3894, as v1's Run History): date, input, status, version and
 * duration. Every column is read from data the History already loads; the columns that need the server
 * (Event, Schedule/Webhook, Complexity) and a filter on them are issue #3941.
 */
import type { ReactNode } from "react";

import { t } from "@/shared/i18n";
import type { EditorTestRun } from "@/shared/api/generated/model";
import {
  GridTable,
  GridTableBody,
  GridTableHeader,
  GridTableRow,
  responsiveColumns,
} from "@/shared/ui/grid-table";
import type { GridTableColumn } from "@/shared/ui/grid-table";

import { formatRunDuration } from "../lib/formatRunDuration";
import { formatRunTimestamp } from "../lib/formatRunTimestamp";
import { oneLinePreview } from "../lib/runExchange";

export function editorTestRunKey(run: EditorTestRun): string {
  return `${run.execution_id}:${run.execution_generation}:${run.response_message_id}`;
}

export interface EditorTestRunTableProps {
  readonly rows: readonly EditorTestRun[];
  readonly selectedKey: string | undefined;
  readonly onSelect: (run: EditorTestRun) => void;
  /** The run's input text when it is known: shown so runs can be told apart (#3786). */
  readonly inputOf?: ((run: EditorTestRun) => string | undefined) | undefined;
  /** The saved version these runs were made on. */
  readonly versionName?: string | undefined;
}

/** The state, and the phase while the run has not reached its end: a draining run is not a finished one. */
function statusOf(run: EditorTestRun): string {
  return run.phase === "TERMINAL" ? run.state : `${run.state} · ${run.phase}`;
}

function columnsOf(props: Pick<EditorTestRunTableProps, "inputOf" | "versionName">): readonly GridTableColumn<EditorTestRun>[] {
  const { inputOf, versionName } = props;
  return [
    {
      field: "admitted_at",
      label: t("entities.runHistory.table.date", "Date"),
      width: "1.2fr",
      render: (run) => formatRunTimestamp(run.admitted_at),
    },
    {
      field: "input",
      label: t("entities.runHistory.table.input", "Input"),
      width: "2fr",
      render: (run) => oneLinePreview(inputOf?.(run)) ?? "—",
    },
    {
      field: "state",
      label: t("entities.runHistory.table.status", "Status"),
      width: "1.2fr",
      render: (run) => statusOf(run),
    },
    {
      field: "version",
      label: t("entities.runHistory.table.version", "Version"),
      width: "1fr",
      render: () => versionName ?? "—",
    },
    {
      field: "duration",
      label: t("entities.runHistory.table.duration", "Duration"),
      width: "0.8fr",
      align: "right",
      render: (run) => formatRunDuration(run.admitted_at, run.settled_at ?? undefined),
    },
  ];
}

export function EditorTestRunTable({ rows, selectedKey, onSelect, inputOf, versionName }: EditorTestRunTableProps): ReactNode {
  const columns = columnsOf({ inputOf, versionName });
  const { visibleColumns, gridTemplateColumns } = responsiveColumns(columns, Number.POSITIVE_INFINITY, false);
  return (
    <GridTable data-testid="editor-test-run-history-list" isEmpty={rows.length === 0} emptyMessage={null}>
      <GridTableHeader columns={visibleColumns} gridTemplateColumns={gridTemplateColumns} testIdPrefix="editor-test-run" />
      <GridTableBody>
        {rows.map((run) => (
          <GridTableRow
            key={editorTestRunKey(run)}
            row={run}
            columns={visibleColumns}
            gridTemplateColumns={gridTemplateColumns}
            selected={editorTestRunKey(run) === selectedKey}
            onClick={() => onSelect(run)}
            data-testid="editor-test-run-history-row"
            rowKey={editorTestRunKey(run)}
            dataAttributes={{
              "data-execution-id": run.execution_id,
              "data-execution-generation": run.execution_generation,
              "data-response-id": run.response_message_id,
            }}
          />
        ))}
      </GridTableBody>
    </GridTable>
  );
}
