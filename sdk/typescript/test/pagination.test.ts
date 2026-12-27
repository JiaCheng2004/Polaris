import { describe, expect, it, vi } from 'vitest';
import { paginate, type Page } from '../src/index';
import { clientWith, collect, jsonResponse } from './helpers';

const page = (ids: string[], next_cursor?: string, has_more = next_cursor !== undefined): Page<{ id: string }> => ({
  data: ids.map((id) => ({ id })),
  has_more,
  next_cursor,
});

describe('paginate', () => {
  it('follows the cursor to the last page', async () => {
    const pages = [page(['a', 'b'], 'one'), page([], 'two'), page(['c'])];
    const fetchPage = vi.fn(async (_cursor: string | undefined) => pages.shift()!);

    expect(await collect(paginate(fetchPage))).toEqual([{ id: 'a' }, { id: 'b' }, { id: 'c' }]);
    expect(fetchPage.mock.calls).toEqual([[undefined], ['one'], ['two']]);
  });

  it('loads a page only when it is needed', async () => {
    const fetchPage = vi.fn(async () => page(['a', 'b'], 'one'));

    for await (const entry of paginate(fetchPage)) {
      if (entry.id === 'b') break;
    }

    expect(fetchPage).toHaveBeenCalledOnce();
  });

  it('fails instead of loading a page twice or hiding entries', async () => {
    await expect(collect(paginate(async () => page(['a'], 'same')))).rejects.toThrow('no new cursor');
    await expect(collect(paginate(async () => page([], undefined, true)))).rejects.toThrow('no new cursor');
    await expect(collect(paginate(async () => page([], '', true)))).rejects.toThrow('no new cursor');
  });

  it('reports the failure of a later page', async () => {
    const pages = [Promise.resolve(page(['a'], 'one')), Promise.reject(new Error('broken'))];
    const seen: string[] = [];

    await expect(
      (async () => {
        for await (const entry of paginate(() => pages.shift()!)) seen.push(entry.id);
      })(),
    ).rejects.toThrow('broken');
    expect(seen).toEqual(['a']);
  });

  it('works with the lists of the client', async () => {
    const requests: string[] = [];
    const client = clientWith((url) => {
      requests.push(url.pathname + url.search);
      const second = url.searchParams.has('cursor') || url.searchParams.has('after');
      if (second) return jsonResponse({ object: 'list', data: null, has_more: false });
      const next = url.pathname === '/v1/files' ? undefined : 'next page';
      return jsonResponse({ object: 'list', data: [{ id: 'entry_1' }], has_more: true, next_cursor: next });
    });

    const lists = [
      paginate((cursor) => client.listServiceAccounts({ cursor, limit: 1 })),
      paginate((cursor) => client.listProjectApiKeys({ cursor })),
      paginate((cursor) => client.listAuditEvents({ cursor })),
      paginate((after) => client.listFiles({ after })),
    ];
    for (const list of lists) expect(await collect<{ id: string }>(list)).toEqual([{ id: 'entry_1' }]);
    expect(requests).toEqual([
      '/v1/service-accounts?limit=1',
      '/v1/service-accounts?limit=1&cursor=next+page',
      '/v1/api-keys',
      '/v1/api-keys?cursor=next+page',
      '/v1/admin/audit-events',
      '/v1/admin/audit-events?cursor=next+page',
      '/v1/files',
      '/v1/files?after=entry_1',
    ]);
  });
});
