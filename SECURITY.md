# Security Policy

## Supported versions

| Version | Security fixes |
| --- | --- |
| the latest `0.1.x` | yes, as a new patch version |
| `main` | arrive here first, but it is not meant for production |
| older versions and commits | no |

Evaluation configurations are not supported for public or multi-tenant exposure.

## Reporting a vulnerability

> [!CAUTION]
> Please do not open a public issue for security vulnerabilities.

Report privately through GitHub's
[private vulnerability reporting](https://github.com/JiaCheng2004/Polaris/security/advisories/new)
("Report a vulnerability" under the repository's **Security** tab). If GitHub
cannot open the form, contact the maintainer through their GitHub profile to
request a private channel; do not include vulnerability details in a public
issue or discussion.

Please include:

- a description of the issue and its impact,
- steps to reproduce (a minimal proof-of-concept if possible),
- affected version(s) and configuration, and
- any suggested remediation.

## What to expect

- **Acknowledgement** within 3 business days.
- An initial **assessment** (severity, affected versions) within 10 business days.
- Coordinated disclosure: we will agree on a timeline and credit reporters who
  wish to be named. Fixes are released as patch versions with an advisory.

## Scope

In scope: the gateway (`cmd/polaris`, `internal/**`), the Go and TypeScript SDKs,
the administrative console, supported container images, contracts, and the
build/release supply chain. Out of scope: vulnerabilities wholly inside an
upstream provider, and deployments that contradict the documented security
boundary (for example, public evaluation mode, disabled authentication, or a
public readiness/metrics listener). A Polaris bug that mishandles an upstream
failure, credential, redirect, or payload remains in scope.

## Hardening references

- [Authentication](./docs/AUTHENTICATION.md): keys and how they are stored,
  permissions, web pages, and a checklist
- [Configuration](./docs/CONFIGURATION.md#production): what production requires
- [Verify a release](./docs/RELEASE_RUNBOOK.md#verify-a-release) before you
  install it
