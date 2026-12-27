# Governance

The maintainers lead Polaris, with as few rules as possible.

## Roles

| Role | Who | What they do |
| --- | --- | --- |
| Maintainers | the people in `.github/CODEOWNERS` | review and merge changes, publish releases, set the technical direction |
| Contributors | everyone who opens an issue or a pull request | report, propose, and improve |

## Decisions

| A change | Needs |
| --- | --- |
| of the ordinary kind | the review of at least one maintainer |
| of the architecture: a new kind of operation, middleware for everything, a new way to connect providers, the format of the API | the consensus of the maintainers, and a [decision record](./docs/adr/README.md) |
| that breaks something | a way to migrate, and the version number that semantic versioning demands before 1.0 |

The contracts for HTTP, events, and configuration decide how Polaris behaves in public, and
accepted decision records decide how it is built. Plans and notes do not override them.
[Contributing](./docs/CONTRIBUTING.md#what-belongs-into-one-change) lists what has to change
together.

## The way of a change

1. Discuss it in an issue first, unless it is trivial.
2. Open a pull request against `main`, with one provider at most.
3. All workflows have to pass. They run the targets of the Makefile that
   [Contributing](./docs/CONTRIBUTING.md#commands) describes.
4. A maintainer reviews and merges it.

## Releases

Releases follow semantic versioning. A maintainer signs a tag, and a public workflow does the
rest, as the [release runbook](./docs/RELEASE_RUNBOOK.md) describes.

## Changes to this document

They are pull requests, too, and need the consensus of the maintainers.
