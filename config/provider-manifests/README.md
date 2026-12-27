# Provider manifests

One file for each provider. It lists the operations of the adapter, their features, and the
evidence that they work with the real API.
[Providers](../../docs/PROVIDERS.md#runtime-gate) explains what the gateway does with it, and
[FORMAT.md](https://github.com/JiaCheng2004/Polaris/blob/main/internal/provider/manifest/FORMAT.md)
every field.

> [!IMPORTANT]
> All operations are `quarantined` in v0.1.0. The tests of the adapters use simulated providers.
> That is no evidence about the real ones, so it never suffices to certify an operation.

[Provider validation](../../docs/PROVIDER_VALIDATION.md#recording-the-result) describes how to
collect evidence. If any of it is missing, too old, or does not match its checksum, the gateway
treats the operation as quarantined, whatever the file says.

The gateway reads the files `*.manifest.json` in this directory, but no subdirectories. Evidence
belongs there.
