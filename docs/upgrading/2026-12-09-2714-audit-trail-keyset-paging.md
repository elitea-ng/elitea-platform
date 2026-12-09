# Audit Trail: keyset paging and a capped event count (#2714, ADR-0058)

**What changed.**

- `GET /api/v2/elitea_core/audit/administration` (`listAuditSpans`) sorted
  by `timestamp` returns `next_cursor` on a page that more rows follow (the
  last page has none, even when it is full, so no request answers an empty
  page). A request with
  `cursor` set to it reads the rows after that page's last row, ordered by
  (`timestamp`, `id`): rows written between two requests neither repeat nor
  shift the pages, and each page is an index range read instead of reading
  and discarding every row before an offset. `offset` is ignored with a
  cursor. Any other sort keeps `offset` paging.
- A cursor sent with another sort, the other `sort_order`, or one the list
  did not give out answers `400` with the new code `audit.cursor_invalid`.
- `total` counts at most 10 000 rows; past that it is 10000 with
  `total_capped: true`. `include_total=false` skips the count. `total` is no
  longer a required field of `AuditSpanPage`. Client contract 1.101.
- The admin **Audit Trail** page and the activity drawers page the **Spans**
  view by the cursor and show a capped count as "more than 10 000".

**Who is affected.** Scripts that read the Audit Trail span list through the
API and rely on `total` being exact above 10 000 rows: use the date range or
the filters to stay under it, or the export, which counts every row it
holds. Offset paging still works for every sort.

**What to do.** Nothing. No migration (the indexes are those of shared 0345).
