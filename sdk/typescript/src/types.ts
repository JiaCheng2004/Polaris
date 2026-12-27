import type {
  ChatCompletionChunk,
  MessagesErrorEvent,
  ResponsesErrorEvent,
  MessagesStreamEvent as ReportedMessagesEvent,
  ResponsesStreamEvent as ReportedResponsesEvent,
} from './generated/types.gen';

/** One choice within a chat chunk. */
export type ChatCompletionChunkChoice = ChatCompletionChunk['choices'][number];

/** What a chat chunk adds to its choice. */
export type ChatCompletionChunkDelta = ChatCompletionChunkChoice['delta'];

// A stream throws the error that an event reports, so nobody sees those events.

/**
 * One event of a streamed `/v1/responses` answer. A provider that has the same
 * format can send events of further types.
 */
export type ResponsesStreamEvent = Exclude<ReportedResponsesEvent, ResponsesErrorEvent>;

/**
 * One event of a streamed `/v1/messages` answer. A provider that has the same
 * format can send events of further types.
 */
export type MessagesStreamEvent = Exclude<ReportedMessagesEvent, MessagesErrorEvent>;
