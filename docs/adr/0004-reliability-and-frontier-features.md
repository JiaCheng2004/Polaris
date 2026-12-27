# 0004: Bundle reliability and frontier features in core

- Status: superseded by [0009](./0009-provider-certification.md) and
  [0010](./0010-pre1-scope-reset.md)

> [!WARNING]
> This decision is no longer in force. The record stays to explain how Polaris got here.

The original decision accumulated many unrelated modalities and experimental
subsystems in one release. That breadth obscured which paths were durable,
tenant-safe, and validated against real providers. The replacement narrows the
stable surface, moves experimental behavior behind explicit gates, and requires
operation-level certification.
