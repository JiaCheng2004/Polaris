/** One page of a list, as the list methods return it. */
export interface Page<T> {
  data: T[];
  has_more: boolean;
  next_cursor?: string | undefined;
}

/**
 * Yields the entries of a list across all of its pages.
 *
 * ```ts
 * for await (const key of paginate((cursor) => client.listProjectApiKeys({ cursor }))) {
 *   console.log(key.name);
 * }
 * for await (const file of paginate((after) => client.listFiles({ after }))) {
 *   console.log(file.filename);
 * }
 * ```
 */
export async function* paginate<T extends { id: string }>(
  fetchPage: (cursor: string | undefined) => Promise<Page<T>>,
): AsyncGenerator<T, void, undefined> {
  let cursor: string | undefined;
  for (;;) {
    const page = await fetchPage(cursor);
    yield* page.data;
    if (!page.has_more) return;
    // Files have no cursor of their own. Their next page starts after the last ID.
    const next = page.next_cursor ?? page.data.at(-1)?.id;
    if (!next || next === cursor) throw new Error('The list has more pages, but no new cursor for them');
    cursor = next;
  }
}
