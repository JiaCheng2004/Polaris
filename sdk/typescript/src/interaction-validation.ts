import { isRecord, reportedError } from './errors';
import {
  isInteractionEventType,
  type ContentType,
  type Event,
  type EventType,
  type InteractionRequest,
  type InteractionResponse,
  type ItemType,
} from './interactions';
import type { Protocol } from './streaming';

// The gateway may be newer than this version of the SDK. Object members, event
// types, item types, content types, and enum values that are not known here are
// therefore accepted. Data that a caller could not use safely is still an error,
// such as a known item type without its payload.

type JSONRecord = Record<string, unknown>;

/** The member that every event of a type must have. */
const EVENT_PAYLOADS: Record<EventType, string> = {
  'interaction.created': 'state',
  'interaction.queued': 'state',
  'interaction.in_progress': 'state',
  'interaction.requires_action': 'state',
  'interaction.completed': 'state',
  'interaction.incomplete': 'state',
  'interaction.failed': 'state',
  'interaction.cancelled': 'state',
  'output_item.added': 'item',
  'output_item.completed': 'item',
  'content_part.added': 'part',
  'content_part.completed': 'part',
  'text.delta': 'delta',
  'refusal.delta': 'delta',
  'reasoning_summary.delta': 'delta',
  'function_arguments.delta': 'delta',
  'audio.delta': 'blob_delta',
  'mcp.tools.listed': 'item',
  'mcp.approval.requested': 'item',
  'mcp.approval.resolved': 'item',
  'mcp.call.started': 'item',
  'mcp.call.completed': 'item',
  'mcp.call.failed': 'item',
  'continuation.updated': 'continuation',
  'usage.delta': 'usage',
  'usage.final': 'usage',
  warning: 'warning',
  provider_extension: 'extension',
  error: 'error',
};

/** The member that every item of a type must have. */
const ITEM_PAYLOADS: Record<ItemType, string> = {
  message: 'message',
  function_call: 'function_call',
  function_result: 'function_result',
  mcp_list_tools: 'mcp_list_tools',
  mcp_approval_request: 'mcp_approval_request',
  mcp_approval_response: 'mcp_approval_response',
  mcp_call: 'mcp_call',
  hosted_tool_call: 'hosted_tool_call',
  hosted_tool_result: 'hosted_tool_result',
  computer_action: 'computer_action',
  computer_result: 'computer_result',
  code_execution: 'code_execution',
  code_result: 'code_result',
  provider_extension: 'provider_extension',
};

/** The member that every content part of a type must have. */
const CONTENT_PAYLOADS: Record<ContentType, string> = {
  input_text: 'text',
  output_text: 'text',
  refusal: 'text',
  reasoning_summary: 'text',
  input_image: 'blob',
  output_image: 'blob',
  input_audio: 'blob',
  output_audio: 'blob',
  input_video: 'blob',
  output_video: 'blob',
  input_file: 'blob',
  citation: 'citation',
  annotation: 'annotation',
  safety_result: 'safety_result',
  provider_extension: 'provider_extension',
};

/** Items that hold content parts, with the member that lists them. */
const CONTENT_LISTS: ReadonlyArray<[item: string, list: string]> = [
  ['message', 'content'],
  ['function_result', 'content'],
  ['mcp_call', 'output'],
  ['hosted_tool_result', 'content'],
  ['computer_result', 'content'],
];

const FINAL_EVENTS: ReadonlySet<string> = new Set<EventType>([
  'interaction.requires_action',
  'interaction.completed',
  'interaction.incomplete',
  'interaction.failed',
  'interaction.cancelled',
]);

/** Events arrive in sequence, the first known one being `interaction.created`. */
export function interactionProtocol(): Protocol<Event> {
  let nextSequence = 0;
  let created = false;
  return (value) => {
    const event = requireRecord(value, 'event');
    if (typeof event['type'] !== 'string') {
      const error = reportedError(value);
      if (error) return { error };
    }
    checkEvent(event);
    if (event['sequence'] !== nextSequence) {
      throw new Error(`event ${String(event['sequence'])} arrived in place of event ${nextSequence}`);
    }
    nextSequence += 1;
    if (isInteractionEventType(event['type'])) {
      if (created === (event['type'] === 'interaction.created')) {
        throw new Error('interaction.created must be the first event and must not repeat');
      }
      created = true;
    }
    return {
      event: event as unknown as Event,
      progress: FINAL_EVENTS.has(event['type'] as string) ? 'ended' : 'open',
    };
  };
}

export function readInteractionResponse(value: unknown): InteractionResponse {
  const response = requireRecord(value, 'response');
  requireText(response, 'id', 'response');
  requireText(response, 'status', 'response');
  for (const [index, item] of requireList(response, 'output', 'response').entries()) {
    checkItem(item, `response.output[${index}]`);
  }
  return response as unknown as InteractionResponse;
}

function checkEvent(event: JSONRecord): void {
  const type = requireText(event, 'type', 'event');
  if (!isInteractionEventType(type)) return;
  const payload = EVENT_PAYLOADS[type];
  checkPayload(event, payload, type);
  switch (payload) {
    case 'state':
      checkState(event, type);
      break;
    case 'item':
      checkPosition(event, type);
      checkItem(event['item'], type);
      break;
    case 'part':
      checkPosition(event, type, 'content_index');
      checkContentPart(event['part'], type);
      break;
    case 'delta':
    case 'blob_delta':
      checkPosition(event, type, type === 'function_arguments.delta' ? 'tool_call_index' : 'content_index');
      break;
  }
}

function checkPosition(event: JSONRecord, type: EventType, ...indexes: string[]): void {
  requireText(event, 'item_id', type);
  for (const name of ['output_index', ...indexes]) {
    const index = event[name];
    if (!Number.isSafeInteger(index) || (index as number) < 0) throw new Error(`${type} has no valid ${name}`);
  }
}

function checkState(event: JSONRecord, type: EventType): void {
  requireText(event, 'interaction_id', type);
  const status = (event['state'] as JSONRecord)['status'];
  if (type !== `interaction.${String(status)}`) throw new Error(`${type} has status ${String(status)}`);
  if (type === 'interaction.failed') checkPayload(event, 'error', type);
}

function checkItem(value: unknown, path: string): void {
  const item = requireRecord(value, path);
  const type = requireText(item, 'type', path);
  if (Object.hasOwn(ITEM_PAYLOADS, type)) checkPayload(item, ITEM_PAYLOADS[type as ItemType], path);
  for (const [payload, list] of CONTENT_LISTS) {
    const holder = item[payload];
    if (!isRecord(holder)) continue;
    for (const [index, part] of requireList(holder, list, `${path}.${payload}`).entries()) {
      checkContentPart(part, `${path}.${payload}.${list}[${index}]`);
    }
  }
}

function checkContentPart(value: unknown, path: string): void {
  const part = requireRecord(value, path);
  const type = requireText(part, 'type', path);
  if (Object.hasOwn(CONTENT_PAYLOADS, type)) checkPayload(part, CONTENT_PAYLOADS[type as ContentType], path);
}

function checkPayload(owner: JSONRecord, name: string, path: string): void {
  const isText = name === 'delta' || name === 'text';
  if (isText ? typeof owner[name] !== 'string' : !isRecord(owner[name])) {
    throw new Error(`${path} has no ${name}`);
  }
}

function requireRecord(value: unknown, path: string): JSONRecord {
  if (!isRecord(value)) throw new Error(`${path} is not a JSON object`);
  return value;
}

function requireText(owner: JSONRecord, name: string, path: string): string {
  const value = owner[name];
  if (typeof value !== 'string' || value === '') throw new Error(`${path} has no ${name}`);
  return value;
}

/** Returns a list. The gateway may leave out an empty one or send it as null. */
function requireList(owner: JSONRecord, name: string, path: string): unknown[] {
  const list = (owner[name] ??= []);
  if (!Array.isArray(list)) throw new Error(`${path}.${name} is not a list`);
  return list;
}

function assertSafeRequestInteger(value: unknown, path: string): void {
  if (value !== undefined && !Number.isSafeInteger(value)) {
    throw new TypeError(`${path} must be a safe integer`);
  }
}

function assertSafeContentIntegers(value: unknown, path: string): void {
  if (!isRecord(value)) return;
  if (isRecord(value['citation'])) {
    assertSafeRequestInteger(value['citation']['start_index'], `${path}.citation.start_index`);
    assertSafeRequestInteger(value['citation']['end_index'], `${path}.citation.end_index`);
  }
  if (isRecord(value['blob'])) {
    assertSafeRequestInteger(value['blob']['size_bytes'], `${path}.blob.size_bytes`);
  }
}

function assertSafeItemIntegers(value: unknown, path: string): void {
  if (!isRecord(value)) return;
  if (isRecord(value['function_call'])) {
    assertSafeRequestInteger(value['function_call']['index'], `${path}.function_call.index`);
  }
  if (isRecord(value['message']) && Array.isArray(value['message']['content'])) {
    value['message']['content'].forEach((part, index) => assertSafeContentIntegers(part, `${path}.message.content[${index}]`));
  }
  for (const payload of ['function_result', 'hosted_tool_result', 'computer_result'] as const) {
    if (isRecord(value[payload]) && Array.isArray(value[payload]['content'])) {
      value[payload]['content'].forEach((part, index) => assertSafeContentIntegers(part, `${path}.${payload}.content[${index}]`));
    }
  }
  if (isRecord(value['mcp_call']) && Array.isArray(value['mcp_call']['output'])) {
    value['mcp_call']['output'].forEach((part, index) => assertSafeContentIntegers(part, `${path}.mcp_call.output[${index}]`));
  }
  if (isRecord(value['code_result'])) {
    assertSafeRequestInteger(value['code_result']['exit_code'], `${path}.code_result.exit_code`);
    if (Array.isArray(value['code_result']['assets'])) {
      value['code_result']['assets'].forEach((asset, index) => {
        if (isRecord(asset)) assertSafeRequestInteger(asset['size_bytes'], `${path}.code_result.assets[${index}].size_bytes`);
      });
    }
  }
}

/**
 * Rejects integers that JavaScript cannot represent exactly, because the gateway
 * would receive a different number.
 */
export function assertInteractionRequestSafeIntegers(request: InteractionRequest): void {
  assertSafeRequestInteger(request.generation?.max_output_tokens, 'request.generation.max_output_tokens');
  assertSafeRequestInteger(request.generation?.seed, 'request.generation.seed');
  assertSafeRequestInteger(request.reasoning?.budget_tokens, 'request.reasoning.budget_tokens');
  assertSafeRequestInteger(request.output.image?.width, 'request.output.image.width');
  assertSafeRequestInteger(request.output.image?.height, 'request.output.image.height');
  assertSafeRequestInteger(request.output.audio?.sample_rate, 'request.output.audio.sample_rate');
  assertSafeRequestInteger(request.output.audio?.channels, 'request.output.audio.channels');
  assertSafeRequestInteger(request.output.video?.width, 'request.output.video.width');
  assertSafeRequestInteger(request.output.video?.height, 'request.output.video.height');
  assertSafeRequestInteger(request.output.video?.fps, 'request.output.video.fps');
  request.instructions?.forEach((part, index) => assertSafeContentIntegers(part, `request.instructions[${index}]`));
  request.input?.forEach((item, index) => assertSafeItemIntegers(item, `request.input[${index}]`));
}
