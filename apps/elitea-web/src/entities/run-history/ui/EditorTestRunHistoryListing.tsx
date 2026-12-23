/** The run history's list read (server-filtered, client contract 1.147) and what to say when it has no rows. */
import type { ReactNode } from "react";

import { useListConversations } from "@/shared/api/generated/chat/chat";
import type { ConversationListing } from "@/shared/api/generated/model";
import { t } from "@/shared/i18n";
import { NoResultsMessage } from "@/shared/ui/NoResultsMessage";

import type { RunHistoryFilterValue } from "./EditorTestRunHistoryFilters";

export const PAGE_SIZE = 50;
// Receipts can settle while History is closed. Read each mounted page again.
export const HISTORY_QUERY_OPTIONS = {
  query: { staleTime: 0, refetchOnMount: "always" },
} as const;

/**
 * The page of the entity's runs the filter asks for. The server filters and counts: a Test context is the editor's
 * hidden `editor_test` conversation; a run a schedule or a webhook started is a visible conversation of its trigger.
 */
export function useRunHistoryListing(
  projectId: string,
  applicationId: string,
  filter: RunHistoryFilterValue,
  offset: number,
) {
  const query = useListConversations(
    projectId,
    {
      entity_name: "application",
      entity_meta_id: applicationId,
      ...(filter.start === "test"
        ? { source: "editor_test", hidden: "only", mine: true }
        : { trigger: filter.start }),
      ...(filter.versionId === "" ? {} : { version_id: filter.versionId }),
      limit: PAGE_SIZE,
      offset,
    },
    HISTORY_QUERY_OPTIONS,
  );
  return { query, listing: query.data?.data as ConversationListing | undefined };
}

/** What the list says when it cannot be read, or has no row for the first page. */
export function HistoryListNotice({
  failed,
  filtered,
}: {
  readonly failed: boolean;
  readonly filtered: boolean;
}): ReactNode {
  if (failed)
    return (
      <NoResultsMessage
        title={t("entities.runHistory.unavailable", "Run history unavailable")}
        description={t(
          "entities.runHistory.unavailableDetail",
          "This Test history could not be loaded.",
        )}
      />
    );
  return (
    <NoResultsMessage
      title={t("entities.runHistory.emptyTitle", "No runs yet")}
      description={
        filtered
          ? t("entities.runHistory.noMatchingRuns", "No runs match these filters.")
          : t("entities.runHistory.noTestRuns", "No admitted Test runs yet.")
      }
    />
  );
}
