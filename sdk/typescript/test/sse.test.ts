import { describe, expect, it } from 'vitest';
import { SSEDecoder } from '../src/sse';

const encoder = new TextEncoder();

function decode(chunks: Uint8Array[], maxEventBytes = 1024): string[] {
  const decoder = new SSEDecoder(maxEventBytes);
  return [...chunks.flatMap((chunk) => decoder.decode(chunk)), ...decoder.end()];
}

/** Splits bytes into chunks of one size. */
function split(bytes: Uint8Array, size: number): Uint8Array[] {
  const chunks: Uint8Array[] = [];
  for (let start = 0; start < bytes.length; start += size) chunks.push(bytes.subarray(start, start + size));
  return chunks;
}

describe('SSEDecoder', () => {
  const streams = [
    { name: 'one event', text: 'data: a\n\n', events: ['a'] },
    { name: 'an event name', text: 'event: x\ndata: a\n\n', events: ['a'] },
    { name: 'no space after the colon', text: 'data:a\n\n', events: ['a'] },
    { name: 'several data lines', text: 'data: a\ndata: b\ndata\ndata: c\n\n', events: ['a\nb\n\nc'] },
    { name: 'CRLF line ends', text: 'event: x\r\ndata: a\r\ndata: b\r\n\r\ndata: c\r\n\r\n', events: ['a\nb', 'c'] },
    { name: 'multi-byte characters', text: 'data: é世界👋🏽\n\n', events: ['é世界👋🏽'] },
    { name: 'a byte order mark', text: '\uFEFFdata: a\n\n', events: ['a'] },
    { name: 'comments', text: ': keep-alive\n\ndata: a\n: note\ndata: b\n\n: end\n\n', events: ['a\nb'] },
    { name: 'other fields', text: 'id: 1\nretry: 5\ndatabase: x\nunknown\ndata: a\n\n', events: ['a'] },
    { name: 'events without data', text: 'event: x\n\ndata:\n\ndata: \n\ndata: a\n\n', events: ['a'] },
    { name: 'no blank line at the end', text: 'data: a\n\ndata: b', events: ['a', 'b'] },
    { name: 'a lone line end at the end', text: 'data: a\r\n', events: ['a'] },
    { name: 'nothing', text: '', events: [] },
  ];

  it.each(streams)('reads $name, split at every position', ({ text, events }) => {
    const bytes = encoder.encode(text);
    expect(decode([bytes])).toEqual(events);
    for (let position = 0; position <= bytes.length; position += 1) {
      expect(decode([bytes.subarray(0, position), bytes.subarray(position)])).toEqual(events);
    }
    for (const size of [1, 2, 3, 5]) expect(decode(split(bytes, size))).toEqual(events);
  });

  it('counts the bytes of each event, with its framing', () => {
    const event = encoder.encode('data: 世界\n\n');
    const limit = event.length;

    expect(decode([event, event, event], limit)).toEqual(['世界', '世界', '世界']);
    expect(decode([encoder.encode(': x\n\n'.repeat(limit)), event], limit)).toEqual(['世界']);
    expect(() => decode([event], limit - 1)).toThrow('larger than');
    expect(() => decode(split(event, 1), limit - 1)).toThrow('larger than');
    expect(() => decode([encoder.encode('data: a\n'.repeat(limit))], limit)).toThrow('larger than');
  });

  it('rejects malformed UTF-8', () => {
    const data = encoder.encode('data: ');
    expect(() => decode([data, new Uint8Array([0xff, 0x0a, 0x0a])])).toThrow(TypeError);
    expect(() => decode([data, new Uint8Array([0xe4, 0xb8])])).toThrow(TypeError);
  });
});
