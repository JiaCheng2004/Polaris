# 0002: Enforce inward package dependencies

- Status: accepted

## Context

Gateway, provider, storage, and protocol changes have different rates and
failure modes. Direct cross-layer imports make provider quirks leak into public
contracts and make testing require the entire runtime.

## Decision

The canonical protocol imports no gateway, provider, or persistence package.
Gateway and provider adapters translate at the boundary. Application services
depend on narrow consumer-owned ports. Concrete stores and upstream transports
implement those ports. Providers never import gateway packages, and store
implementations never contain routing policy.

CI checks forbidden imports and package cycles. Exceptions require an ADR.

## Consequences

Translation is explicit and independently testable. Some small types are
duplicated at true boundaries instead of sharing a broad infrastructure model.
Composition occurs in `cmd/polaris`, so unit tests can replace each port.
