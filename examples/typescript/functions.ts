// Lets a model call a function until it can answer. See examples/README.md.
import {
  INTERACTION_PROTOCOL_VERSION,
  PolarisClient,
  type FunctionCall,
  type InteractionRequest,
  type Item,
} from '@jiacheng2004/polaris';

// Ends the conversation with a model that never stops calling.
const MAX_ROUNDS = 5;

const client = new PolarisClient({
  baseURL: process.env.POLARIS_BASE_URL ?? 'http://localhost:8080',
  apiKey: process.env.POLARIS_API_KEY,
});

const weather = new Map([
  ['Paris', '18 °C, sunny'],
  ['Oslo', '4 °C, snow'],
]);

/** Runs a function. The model learns about failures, too, and can correct its mistakes. */
function call(wanted: FunctionCall): Item {
  const found = weather.get(String(wanted.arguments['city']));
  const output = found ?? 'There is no such city.';
  console.error(`${wanted.name}(${JSON.stringify(wanted.arguments)}) = ${output}`);
  return {
    id: `result_of_${wanted.call_id}`,
    type: 'function_result',
    function_result: {
      call_id: wanted.call_id,
      content: [{ type: 'input_text', text: output }],
      is_error: found === undefined,
    },
  };
}

const conversation: Item[] = [
  {
    id: 'question',
    type: 'message',
    message: {
      role: 'user',
      content: [{ type: 'input_text', text: 'Is it warmer in Paris or in Oslo?' }],
    },
  },
];
const request: InteractionRequest = {
  protocol_version: INTERACTION_PROTOCOL_VERSION,
  model: process.env.POLARIS_MODEL ?? 'default-chat',
  input: conversation,
  tools: [
    {
      type: 'function',
      function: {
        name: 'weather',
        description: 'Returns the weather in a city.',
        input_schema: { type: 'object', properties: { city: { type: 'string' } }, required: ['city'] },
      },
    },
  ],
  output: { modalities: ['text'] },
};

for (let round = 1; ; round++) {
  const answer = await client.createInteraction(request);
  const items = answer.output ?? [];
  if (answer.status !== 'requires_action') {
    for (const item of items) {
      if (item.type !== 'message') continue;
      for (const content of item.message.content) {
        if (content.type === 'output_text') console.log(content.text);
      }
    }
    break;
  }
  if (round === MAX_ROUNDS) throw new Error('The model does not stop calling functions.');
  // What the model said and wants to call belongs to the conversation, too.
  conversation.push(...items);
  for (const item of items) {
    if (item.type === 'function_call' && item.status !== 'incomplete') conversation.push(call(item.function_call));
  }
}
