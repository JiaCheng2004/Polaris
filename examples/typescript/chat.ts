// Asks a model and prints the answer. See examples/README.md.
import {
  INTERACTION_PROTOCOL_VERSION,
  PolarisClient,
  type InteractionRequest,
} from '@jiacheng2004/polaris';

const client = new PolarisClient({
  baseURL: process.env.POLARIS_BASE_URL ?? 'http://localhost:8080',
  apiKey: process.env.POLARIS_API_KEY,
});

const request: InteractionRequest = {
  protocol_version: INTERACTION_PROTOCOL_VERSION,
  model: process.env.POLARIS_MODEL ?? 'default-chat',
  input: [
    {
      id: 'message_1',
      type: 'message',
      message: {
        role: 'user',
        content: [{ type: 'input_text', text: 'Say hello in one word.' }],
      },
    },
  ],
  output: { modalities: ['text'], text: { format: 'text' } },
  execution: { loss: { mode: 'error' } },
};

const response = await client.createInteraction(request);
for (const item of response.output ?? []) {
  if (item.type !== 'message') continue;
  for (const content of item.message.content) {
    if (content.type === 'output_text') process.stdout.write(content.text);
  }
}
process.stdout.write('\n');
