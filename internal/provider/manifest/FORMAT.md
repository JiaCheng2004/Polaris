# Provider manifest document format

Provider support is declared per operation, never as one provider-wide boolean.
Files loaded by this package must be UTF-8 JSON named `*.manifest.json` and use
this envelope:

```json
{
  "format_version": 1,
  "manifest": {
    "provider_id": "example",
    "distribution_tier": "experimental",
    "adapter_revision": "git-or-release-revision",
    "surfaces": []
  }
}
```

`manifest` is exactly `protocol/v1.ProviderManifest`. Unknown fields, trailing
JSON values, duplicate providers, duplicate surface revisions, duplicate
operations, features, limits, or evidence references are rejected. The loader
reads only top-level `*.manifest.json` files; evidence artifacts may live in
subdirectories and are never interpreted as manifests.

## Certification and evidence

`quarantined` is the honest default. A declaration of `certified` becomes
effective only when all of the following are true at load time:

- the provider is core and the upstream surface is GA;
- `exact_models` names every model that was tested. A profile for a `family` can
  only be `quarantined`, because evidence for one model does not cover others;
- the loader is given the running adapter revision and it exactly matches
  `adapter_revision`;
- `certified_at`, `expires_at`, and the upstream revision are current;
- documentation, fixture, live-probe, and security evidence are present;
- every non-documentation evidence artifact has a lowercase SHA-256 checksum,
  resolves beneath the manifest directory, exists, and matches its bytes;
- `fixture_sha256` identifies a verified fixture artifact;
- evidence timestamps fall within the configured freshness window.

Missing, expired, stale, unavailable, or checksum-mismatched evidence does not
silently retain certification. The operation is loaded as `quarantined` with a
diagnostic that names the reason. Structurally malformed documents still fail the
entire load. This distinction lets an unavailable provider proof remove routing
eligibility without making the gateway configuration unreadable.

Documentation evidence uses an absolute HTTPS locator and is timestamped but is
not fetched at gateway startup. Fixture, schema, live-probe, and security
locators are relative artifact paths. Locators cannot be absolute or escape the
manifest directory.

## Eligibility

Eligibility is fail-closed. Only certified operations on GA surfaces of core
providers, with natively supported features, are eligible by default. The operator
must explicitly allow quarantined, preview, experimental, or deprecated profiles,
and faithfully emulated features. Allowing an emulated feature accepts the
conditions that the manifest declares for it. A native feature that declares
conditions is not eligible, since the gateway cannot check a condition in prose.

Each request is judged at the current time: an operation stops being eligible when
its certification expires or its evidence becomes stale, without a restart.
`limits` document a profile and take no part in the decision.
