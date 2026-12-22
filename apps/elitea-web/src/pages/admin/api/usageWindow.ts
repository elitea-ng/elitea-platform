/**
 * The reporting window of the LLM proxy screens. It imports nothing, so every
 * API module and the query builder can share it without a cycle.
 */
/** The reporting windows the server accepts. An unknown value falls back to 24h. */
export const USAGE_WINDOWS = ['24h', '7d', '30d'] as const;

export type UsageWindow = (typeof USAGE_WINDOWS)[number];
