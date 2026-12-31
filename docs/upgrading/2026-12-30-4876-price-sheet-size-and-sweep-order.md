# The price sync reads a bounded sheet and the tombstone sweep rotates its start (ADR-0078, #4876)

**What changed.**

- The price sync reads the public price sheet through a size limit: 16 MiB by default, set with `PRICE_SYNC_LITELLM_MAX_BYTES` (`scheduler.env` in the chart, the scheduler environment in the compose files). A longer answer is an error that is logged and tried again at the next run; the catalogue stays as it was. The real sheet is about a tenth of the limit.
- The sheet is decoded once for both the model prices and the image prices.
- The sync-tombstone sweep remembers, in the scheduler's memory, the last table it finished, and starts the next pass after it, so tenants at the end of the name order are reached when a pass is cut short.

**Who is affected.** Operators who run the price sync (on by default) and the sync-tombstone sweep.

**What to do.** Nothing. If you point `PRICE_SYNC_LITELLM_URL` at a sheet larger than 16 MiB, raise `PRICE_SYNC_LITELLM_MAX_BYTES`.
