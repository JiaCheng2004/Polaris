const NEWLINE = 0x0a;

/** SSEDecoder turns the chunks of a response into the data of server-sent events. */
export class SSEDecoder {
  private readonly text = new TextDecoder('utf-8', { fatal: true });
  private line = '';
  private dataLines: string[] = [];
  private eventBytes = 0;

  constructor(private readonly maxEventBytes: number) {}

  /** Returns the data of the events that this chunk completes. */
  decode(chunk: Uint8Array): string[] {
    const events: string[] = [];
    let start = 0;
    while (start < chunk.length) {
      const newline = chunk.indexOf(NEWLINE, start);
      const end = newline < 0 ? chunk.length : newline + 1;
      this.eventBytes += end - start;
      if (this.eventBytes > this.maxEventBytes) {
        throw new Error(`an event is larger than ${this.maxEventBytes} bytes`);
      }
      this.line += this.text.decode(chunk.subarray(start, end), { stream: true });
      if (newline >= 0) events.push(...this.endLine());
      start = end;
    }
    return events;
  }

  /** Returns the data of a last event that no blank line follows. */
  end(): string[] {
    this.line += this.text.decode();
    return [...this.endLine(), ...this.endEvent()];
  }

  private endLine(): string[] {
    const line = this.line.replace(/\r?\n?$/, '');
    this.line = '';
    if (line === '') return this.endEvent();
    const field = /^data(: ?|$)/.exec(line);
    if (field) this.dataLines.push(line.slice(field[0].length));
    return [];
  }

  private endEvent(): string[] {
    const data = this.dataLines.join('\n').trim();
    this.dataLines = [];
    this.eventBytes = 0;
    return data === '' ? [] : [data];
  }
}
