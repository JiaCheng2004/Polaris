# 0003: Use an OpenAI-shaped canonical contract

- Status: superseded by [0006](./0006-canonical-interactions.md)

> [!WARNING]
> This decision is no longer in force. The record stays to explain how Polaris got here.

Making Chat Completions the internal lingua franca silently lost reasoning,
content ordering, signatures, tool-call identity, and provider-native stream
events. Familiar wire compatibility remains useful, but it is now implemented
as a tested projection over a lossless Polaris contract.
