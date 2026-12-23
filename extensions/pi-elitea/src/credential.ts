/** The credential of the current Pi session, for the modules that make their own requests. */
import type { ExtensionContext } from "@earendil-works/pi-coding-agent";
import { ApiError } from "./core/api.ts";

/** The Elitea bearer token that Pi holds; throws the usual "not signed in" error when there is none. */
export async function getToken(ctx: ExtensionContext): Promise<string> {
  const token = await ctx.modelRegistry.getApiKeyForProvider("elitea").catch(() => undefined);
  if (!token) throw new ApiError("unauthenticated", "No Elitea credential is available — run /login elitea or set a PAT.");
  return token;
}
