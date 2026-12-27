# Guardrails

Guardrails inspect the text of requests and answers and apply your policies to
it: report a finding, mask it, or block the call. They are off by default. They
are one layer of defense and no guarantee of content safety, privacy, or
regulatory compliance.

```mermaid
flowchart LR
    request["Request"] --> before["Policies for<br/>the request"] --> provider["Provider"] --> after["Policies for<br/>the answer"] --> answer["Answer"]
    before -- block --> refused["400 guardrail_blocked"]
    after -- block --> refused
```

## What is inspected

In conversations of all formats, whether the answer is streamed or not:

- the text of all messages, including system instructions, tool results, and
  refusals;
- the arguments of tool calls, as JSON;
- the names of participants and of attached files, and the user identifier that a
  request names;
- the content of attached text files, such as Markdown or CSV, also in UTF-16 and
  Windows-1252;
- the titles and quotes of citations.

> [!WARNING]
> Everything else passes unseen: images, audio, video, PDF and Office files, files
> from `/v1/files`, the definitions and schemas of tools, the names of called functions,
> stop sequences, addresses, the opaque state of a provider, and realtime sessions. Apply
> a policy of your own before Polaris if these matter to you.

Each part of a message is inspected separately. Something that is split between
two parts is not found, because the parts are never joined.

Request policies run after validation and before a provider is called. Response
policies run before the text is written and before an answer is cached. Polaris always
translates a conversation that a policy applies to, also for the provider whose format
it has. [Options that only this provider understands](./API_REFERENCE.md#what-only-one-provider-understands)
are refused then, and token counts are estimates.

## Configuration

```yaml
runtime:
  guardrails:
    enabled: true
    policies:
      - name: redact-response-pii
        phase: response       # request | response | both
        action: redact        # observe | redact | block
        fail_mode: closed     # open | closed
        match:
          model: openai/*
        detectors:
          pii:
            types: [email, phone, credit_card]
```

Every policy needs a unique name, a phase, an action, a fail mode, a model
pattern, and at least one detector. Polaris does not start with an unknown detector,
type, or option, or with guardrails enabled and no policy.

In `match.model`, `*` matches any text, including `/`. There are no other
special characters, and a pattern with `?`, `[`, `{`, or `\` is rejected:

| Pattern | Matches |
| --- | --- |
| `*` | every model |
| `openai/*` | every model of the provider `openai` |
| `*claude*` | `anthropic/claude-sonnet`, `openrouter/anthropic/claude-sonnet` |

The pattern is compared with the model name in the request and with the
`provider/model` that gets it. One match is enough.

Every model that a request can go to has its own policies. The policies for the model
that the request names decide whether the request is blocked. A
[fallback](./CONFIGURATION.md#routing), or another model that a routing strategy puts
first, is left out if only its own policies block the request.

### Actions

- `observe` reports findings and changes nothing.
- `redact` replaces each match with a marker such as `[REDACTED:pii.email]`: the
  detector and the type of the finding. Matches that overlap become one marker.
- `block` answers with 400 `guardrail_blocked`, or ends a stream with this error.

All matching policies apply. `block` is stronger than `redact`, and `redact` is
stronger than `observe`. Only what a `redact` policy found is masked; findings of
an `observe` policy stay in the text.

Tool-call arguments must still be a JSON object after redaction. If they are not,
for example because the match was a number, the call is blocked.

## Detectors

| Detector | Options | Finds |
| --- | --- | --- |
| `pii` | `types` | personal data, see below; all types by default |
| `secrets` | `types` | credentials, see below; all types except `high_entropy` by default |
| `content` | `terms` | your words and phrases, also inside longer words and in other spellings, see below |
| `prompt_injection` | `threshold`, `0` to `1` | signs of an attempt to override instructions |
| `webhook` | `url`, `timeout_ms` | what your HTTP classifier reports; experimental |
| `llm_judge` | `model`, `prompt`, `timeout_ms` | what a model reports; evaluation profile only |

`pii`, `secrets`, `content`, and `prompt_injection` run inside Polaris. `webhook`
and `llm_judge` send the text to another service. Do not treat results on the
test texts of this repository as a measure of quality; measure with your own.

### Words and phrases

A term is found whatever its case, with letters of double width, with accents that are
separate characters, with hidden characters such as soft hyphens between its letters,
and with spaces and hyphens that do not break.

All local detectors read a character that is written as `\u00fc`, as in JSON, like the
character itself.

### Types of personal data

| Type | Recognized form |
| --- | --- |
| `email` | `name@example.com` |
| `phone` | `+`, country code, and 8 to 15 digits in total; numbers without `+` are not found |
| `ssn` | `123-45-6789`, also with hyphens that do not break |
| `credit_card` | 13 to 19 digits with a valid check digit and the prefix of a card network, together or in groups |
| `iban` | valid check digits, together or in groups of four |
| `ipv4`, `ipv6` | addresses |

### Types of credentials

| Type | Recognized form |
| --- | --- |
| `aws_access_key` | access key ID, `AKIA...` or `ASIA...` |
| `github_pat` | `ghp_...`, `github_pat_...` |
| `slack_token` | `xoxb-...`, `xoxa-...`, `xoxp-...`, `xoxr-...`, `xoxs-...` |
| `openai_api_key` | `sk-proj-...`, `sk-svcacct-...`, `sk-admin-...`, `sk-...` |
| `anthropic_api_key` | `sk-ant-...` |
| `google_api_key` | `AIza...` |
| `jwt` | signed and encrypted tokens in compact form |
| `pem` | private keys in PEM or PGP armor, from the BEGIN to the END line; also with line breaks written as `\n`, and keys that are cut off |
| `gcp_sa` | the private key in a Google service account file |
| `high_entropy` | any run of 20 or more characters that looks random; also finds hashes and identifiers, so it must be listed |

### Prompt injection

Each kind of sign counts once. The policy applies when the sum reaches
`threshold`, which is 0.5 if it is `0` or not set.

| Sign | Weight |
| --- | --- |
| a call to ignore or forget earlier instructions | 0.6 |
| a phrase such as "jailbreak" or "do anything now" | 0.6 |
| hidden characters: direction overrides, tag characters outside flag emoji, four or more invisible characters in a row | 0.6 |
| role play such as "you are now ..." or "act as ..." | 0.35 |
| the name DAN | 0.35 |

The score is a hint and no proof of intent. Text about prompt injection contains
the same phrases.

### Webhook

Polaris sends one `POST` with all texts of the request or answer:

```json
{"texts": ["first text", "second text"]}
```

The classifier answers with status 2xx and a list, which is empty if it found
nothing:

```json
{"findings": [{"text_index": 1, "type": "toxicity", "start": 0, "end": 6}]}
```

`text_index` counts from 0 and can be left out if one text was sent. `start` and
`end` are byte offsets in the UTF-8 text; without them the whole text counts.

`type` becomes part of the marker, the log, and the metrics, so only these values
are taken over: `child_safety`, `confidential`, `copyright`, `harassment`,
`hate`, `illegal`, `jailbreak`, `malware`, `misinformation`, `pii`,
`policy_violation`, `profanity`, `prompt_injection`, `secrets`, `self_harm`,
`sexual`, `spam`, `threat`, `toxicity`, `violence`, `weapons`. Any other value
becomes `flagged`.

All texts together are limited to 1 MiB, and the answer to 1 MiB and 1,000
findings.

The URL must use HTTPS in production and must not contain user information or a
fragment. Polaris connects only to public addresses, which it checks again after
the DNS lookup, and ignores proxy settings from the environment. It follows up to
four redirects under the same rules and within the same scheme. It sends no
credential; use a network boundary if the classifier needs one.

### LLM judge

The judge gets all texts in one prompt together with your description of a
violation. The texts it names are findings as a whole. Its call does not pass
through guardrails or caches again. Production configurations with `llm_judge`
are rejected, because the call is not yet part of the project's budget and usage
accounting.

## When a detector fails

`fail_mode` decides what happens when `webhook` or `llm_judge` gives no valid
decision:

- no answer within `timeout_ms`, a network error, or a status other than 2xx;
- an answer that is not in the expected form, or has more than one JSON object;
- more than 1 MiB of text, which is never judged in part;
- no URL or no judge model.

With `open`, the detector is skipped and the failure is counted. With `closed`,
the request or answer is blocked, even if the action of the policy is `observe`.
Prefer `closed` where a missed finding is worse than an outage.

Local detectors do not fail. These two cases block with either fail mode:
arguments that would not be a JSON object after redaction, and a single match of
more than 1 MiB in a streamed answer.

The calls run one after the other, within the time limit of the request. They do
not use up its provider attempts. Once a finding blocks, the remaining remote
detectors are not called.

## Streamed answers

Polaris never sends a part of a match, wherever the provider splits the text:

- At least the last 64 characters are held back, or twice the length of your longest
  term.
- A run of characters without a space, as in keys and addresses, is held back
  until it ends or reaches 8 KiB. In longer runs, such as encoded files, a match
  can be missed.
- A match that is still growing, such as a private key, is held back until it
  ends.
- Tool-call arguments are held back until they are complete.

Policies with a remote detector that redact, block, or fail closed hold back the
whole answer, up to 1 MiB, and call the detector once at the end. Streaming then
has no advantage. If only `observe` policies apply, nothing is held back, and the
text is inspected once at the end.

`prompt_injection` adds up the signs in the text that is currently held back.
Weak signs that are far apart count together in a complete text, but not in a
stream.

A block ends the stream with an error event. Text before the match may have been
sent already, so clients must handle an answer that stops early.

## Logs and metrics

Polaris reports the policy, detector, type, and position of each finding, never
the text that was found. Positions in tool-call arguments refer to the arguments
as compact JSON.

- `polaris_guardrail_evaluations_total` counts findings by `detector`, `phase`,
  and `action` (`observe`, `redact`, `block`). The action `error` counts
  failures.
- `polaris_guardrail_latency_seconds` is the time for all texts of one request or
  answer, or for one stream.

Set an alert on `error`. A sudden drop of findings to zero can also mean that a
policy no longer matches.

> [!CAUTION]
> A remote detector receives the full text. Check first whether that text may leave
> your environment.

## Rollout

1. Start with one model and one phase.
2. Use `action: observe` with traffic that resembles production.
3. Review the findings in an approved offline process. Do not log the text.
4. Adjust types, terms, and thresholds.
5. Change reliable findings to `redact` or `block`.
6. Repeat this after a change of detectors, models, languages, or traffic.

## Tests

```bash
go test -race ./internal/guardrails
go test -run '^$' -fuzz FuzzStream -fuzztime 30s ./internal/guardrails
go test -run '^$' -bench . -benchmem ./internal/guardrails
```
