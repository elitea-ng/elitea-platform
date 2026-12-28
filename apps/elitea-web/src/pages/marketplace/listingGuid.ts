import { parseObjectId } from '@elitea/client-core/ids';

const NIL_GUID = '00000000-0000-0000-0000-000000000000';

/**
 * The id of a Marketplace listing or of one of its versions, as a pin by reference and the upgrade plan take it: a
 * GUID that is not the nil one, in lower case, or no id. The page's address holds both, so this is the one place they
 * are read.
 */
export function listingGuid(text: string | undefined): string | undefined {
  const id = parseObjectId(text);
  return id === null || id === NIL_GUID ? undefined : id;
}
