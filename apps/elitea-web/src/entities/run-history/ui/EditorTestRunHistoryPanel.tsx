/** Durable editor Test receipts reuse conversation admission and run projection. */
import { useState, type ReactNode } from "react";

import CloseIcon from "@mui/icons-material/Close";
import Box from "@mui/material/Box";
import Button from "@mui/material/Button";
import IconButton from "@mui/material/IconButton";
import Typography from "@mui/material/Typography";

import { useGetConversation } from "@/shared/api/generated/chat/chat";
import {
  EditorTestContext,
  EditorTestRunsPage,
  type ConversationDetail,
  type ConversationListing,
  type ConversationSummary,
  type EditorTestRun,
} from "@/shared/api/generated/model";
import { unwrapBody } from "@/shared/api/unwrap";
import { t } from "@/shared/i18n";
import { NoResultsMessage } from "@/shared/ui/NoResultsMessage";

import { ContextList, contextVersionName } from "./EditorTestContextList";
import { EditorTestRunTable, editorTestRunKey } from "./EditorTestRunTable";
import type { RunHistoryPanelProps } from "./RunHistoryPanel.types";
import { RunHistoryTrace } from "./RunHistoryTrace";
import { HistoryLoading, PageControls } from "./EditorTestRunHistoryControls";
import {
  DEFAULT_RUN_FILTER,
  RunHistoryFilters,
  type RunHistoryFilterValue,
} from "./EditorTestRunHistoryFilters";
import {
  HISTORY_QUERY_OPTIONS,
  HistoryListNotice,
  PAGE_SIZE,
  useRunHistoryListing,
} from "./EditorTestRunHistoryListing";
import { TriggerRunList } from "./TriggerRunList";
import { ALL_STATES, EditorTestRunExchange, MESSAGE_WINDOW, messagesOfRun, RunStateFilter } from "./EditorTestRunDetail";

function testContext(
  meta: unknown,
  projectId: string,
  applicationId: string,
): EditorTestContext | undefined {
  if (typeof meta !== "object" || meta === null) return undefined;
  const record = meta as Record<string, unknown>;
  const parsed = EditorTestContext.safeParse(record["editor_test"]);
  if (!parsed.success || record["is_hidden"] !== true) return undefined;
  const identity = parsed.data;
  return identity.project_id === projectId &&
    identity.application_id === applicationId
    ? identity
    : undefined;
}

function runPage(
  detail: ConversationDetail | undefined,
  projectId: string,
  applicationId: string,
  row: ConversationSummary,
): EditorTestRunsPage | undefined {
  const scope: { readonly source?: unknown; readonly is_private?: unknown } | undefined = detail;
  if (detail === undefined || scope?.source !== "editor_test" || scope.is_private !== true)
    return undefined;
  const actual = testContext(detail.meta, projectId, applicationId);
  const expected = testContext(row.meta, projectId, applicationId);
  if (
    String(detail.id) !== String(row.id) ||
    actual === undefined ||
    expected === undefined
  )
    return undefined;
  if (
    actual.actor_id !== expected.actor_id ||
    actual.application_version_id !== expected.application_version_id
  )
    return undefined;
  const parsed = EditorTestRunsPage.safeParse(detail.editor_test_runs);
  return parsed.success ? parsed.data : undefined;
}

type MessageGroups = readonly Readonly<Record<string, unknown>>[] | undefined;
function RunSelection({
  run,
  projectId,
  conversationId,
  groups,
}: {
  readonly run: EditorTestRun | undefined;
  readonly projectId: string;
  readonly conversationId: string;
  readonly groups: MessageGroups;
}): ReactNode {
  if (run === undefined) {
    return (
      <Typography data-testid="run-history-no-selection">
        {t(
          "entities.runHistory.selectPrompt",
          "Select a run to see its trace.",
        )}
      </Typography>
    );
  }
  return (
    <>
      <EditorTestRunExchange messages={messagesOfRun(groups, run)} />
      <RunHistoryTrace
        projectId={projectId}
        conversationId={conversationId}
        editorTestRun={run}
      />
    </>
  );
}

function ContextRuns({
  row,
  projectId,
  applicationId,
  versionName,
}: {
  readonly row: ConversationSummary;
  readonly projectId: string;
  readonly applicationId: string;
  readonly versionName: string | undefined;
}): ReactNode {
  const [offset, setOffset] = useState(0);
  const [selection, setSelection] = useState<string>();
  const [stateFilter, setStateFilter] = useState(ALL_STATES);
  const detailQuery = useGetConversation(
    projectId,
    String(row.id),
    {
      editor_test_runs: true,
      runs_limit: PAGE_SIZE,
      runs_offset: offset,
      messages_limit: MESSAGE_WINDOW, sort_order: "desc",
    },
    HISTORY_QUERY_OPTIONS,
  );
  const detailBody = unwrapBody(detailQuery.data) as ConversationDetail | undefined;
  const groups = detailBody?.message_groups;
  const page = runPage(
    detailBody,
    projectId,
    applicationId,
    row,
  );
  const selected = page?.rows.find(
    (run) => editorTestRunKey(run) === selection,
  );
  if (detailQuery.isPending) return <HistoryLoading />;
  if (detailQuery.isError || page === undefined) {
    return (
      <NoResultsMessage
        title={t("entities.runHistory.unavailable", "Run history unavailable")}
        description={t(
          "entities.runHistory.unavailableDetail",
          "This Test history could not be loaded.",
        )}
      />
    );
  }
  const onPage = (next: number): void => {
    setSelection(undefined);
    setStateFilter(ALL_STATES);
    setOffset(next);
  };
  return (
    <Box
      data-testid="editor-test-run-history-body"
      sx={{
        display: "flex",
        flexDirection: "column",
        gap: 1.5,
        minHeight: 0,
      }}
    >
      <Box
        data-testid="editor-test-run-history-columns"
        sx={{ display: "flex", gap: 3, minHeight: 0 }}
      >
        <Box sx={{ flex: 1, minWidth: 0 }}>
          <RunStateFilter runs={page.rows} value={stateFilter} onChange={setStateFilter} />
          <EditorTestRunTable
            versionName={versionName}
            rows={page.rows.filter((run) => stateFilter === ALL_STATES || run.state === stateFilter)}
            inputOf={(run) => messagesOfRun(groups, run).input}
            selectedKey={selection}
            onSelect={(run) => setSelection(editorTestRunKey(run))}
          />
          {page.rows.length === 0 && (
            <Typography>
              {t(
                "entities.runHistory.noTestRuns",
                "No admitted Test runs yet.",
              )}
            </Typography>
          )}
        </Box>
        <Box sx={{ flex: 1, minWidth: 0 }}>
          <RunSelection
            run={selected}
            projectId={projectId}
            conversationId={String(row.id)}
            groups={groups}
          />
        </Box>
      </Box>
      <PageControls
        offset={offset}
        hasMore={page.has_more}
        onPage={onPage}
        bounded
      />
    </Box>
  );
}

function contextRows(
  listing: ConversationListing | undefined,
  projectId: string,
  applicationId: string,
): readonly ConversationSummary[] {
  return (listing?.rows ?? []).filter(
    (row) => testContext(row.meta, projectId, applicationId) !== undefined,
  );
}

function selectedContext(
  rows: readonly ConversationSummary[],
  selectedId: string | undefined,
): ConversationSummary | undefined {
  return rows.find((row) => row.id === selectedId) ?? rows[0];
}

function TestHistoryBody(
  props: RunHistoryPanelProps & {
    readonly projectId: string;
    readonly applicationId: string;
  },
): ReactNode {
  const [offset, setOffset] = useState(0);
  const [selectedId, setSelectedId] = useState<string>();
  const [filter, setFilter] = useState<RunHistoryFilterValue>(DEFAULT_RUN_FILTER);
  const isTest = filter.start === "test";
  const { query, listing } = useRunHistoryListing(
    props.projectId,
    props.applicationId,
    filter,
    offset,
  );
  const onFilter = (next: RunHistoryFilterValue): void => {
    setSelectedId(undefined);
    setOffset(0);
    setFilter(next);
  };
  const filters = (
    <RunHistoryFilters value={filter} onChange={onFilter} versions={props.versions} />
  );
  const rows = isTest
    ? contextRows(listing, props.projectId, props.applicationId)
    : (listing?.rows ?? []);
  const selected = selectedContext(rows, selectedId);
  if (query.isPending) return <HistoryLoading />;
  if (query.isError || (rows.length === 0 && offset === 0))
    return (
      <>
        {filters}
        <HistoryListNotice
          failed={query.isError}
          filtered={!isTest || filter.versionId !== ""}
        />
      </>
    );
  const onPage = (next: number): void => {
    setSelectedId(undefined);
    setOffset(next);
  };
  const pages = (
    <PageControls
      offset={offset}
      hasMore={(listing?.total ?? 0) > offset + PAGE_SIZE}
      onPage={onPage}
    />
  );
  const view = isTest ? (
    <TestContexts
      {...props}
      rows={rows}
      selected={selected}
      onSelect={setSelectedId}
    />
  ) : (
    <TriggerRunList
      projectId={props.projectId}
      rows={rows}
      selected={selected}
      onSelect={setSelectedId}
    />
  );
  return (
    <>
      {filters}
      {view}
      {pages}
    </>
  );
}

function TestContexts(
  props: RunHistoryPanelProps & {
    readonly projectId: string;
    readonly applicationId: string;
    readonly rows: readonly ConversationSummary[];
    readonly selected: ConversationSummary | undefined;
    readonly onSelect: (id: string) => void;
  },
): ReactNode {
  const { selected } = props;
  return (
    <>
      <ContextList
        rows={props.rows}
        selected={selected}
        onSelect={props.onSelect}
        versions={props.versions}
      />
      {selected !== undefined && props.onRestoreConversation !== undefined && (
        <Button
          data-testid="editor-test-restore-context"
          onClick={() => props.onRestoreConversation?.(String(selected.id))}
        >
          {t("entities.runHistory.restoreTest", "Restore Test")}
        </Button>
      )}
      {selected !== undefined && (
        <ContextRuns
          key={selected.id}
          row={selected}
          projectId={props.projectId}
          applicationId={props.applicationId}
          versionName={contextVersionName(selected, props.versions)}
        />
      )}
    </>
  );
}

export function EditorTestRunHistoryPanel(
  props: RunHistoryPanelProps,
): ReactNode {
  return (
    <Box
      data-testid="run-history-panel"
      sx={{
        display: "flex",
        flexDirection: "column",
        gap: 1.5,
        height: "100%",
        overflowY: "auto",
      }}
    >
      <Box
        sx={{
          display: "flex",
          alignItems: "center",
          justifyContent: "space-between",
        }}
      >
        <Typography variant="headingSmall">
          {t("entities.runHistory.title", "Run history")}
        </Typography>
        <IconButton
          data-testid="run-history-close"
          aria-label={t("entities.runHistory.close", "Close run history")}
          onClick={props.onClose}
        >
          <CloseIcon fontSize="small" />
        </IconButton>
      </Box>
      {props.projectId === undefined || props.entityId === undefined ? (
        <HistoryLoading />
      ) : (
        <TestHistoryBody
          key={`${props.projectId}:${String(props.entityId)}`}
          {...props}
          projectId={props.projectId}
          applicationId={String(props.entityId)}
        />
      )}
    </Box>
  );
}
