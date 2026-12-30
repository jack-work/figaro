# Providers: routing a model to a transport

`copilot`, `gateway`, `openrouter`, `azure` and every declared provider are
one provider, `internal/provider/routed`, given different specs. A spec names a host, the headers to send, and how
to choose a transport for each model. `anthropic` (native OAuth) is separate.

## Transports

| Name | Wire | Endpoint |
|---|---|---|
| `messages` | Anthropic Messages | `base_url` + `messages_path` (default `/messages`) |
| `chat` | OpenAI Chat Completions | `base_url` + `/chat/completions` |
| `responses` | OpenAI Responses, HTTP SSE | `base_url` + `/responses` |
| `responses-ws` | OpenAI Responses, WebSocket | `ws(s)://` `base_url` + `/responses` |

## A stream cut mid-reply

Requests that fail before the body starts are retried by the transport. A
stream that ends before its last event (`message_stop` on `messages`, a
finish reason or `[DONE]` on `chat`, `response.completed` on `responses` and
`responses-ws`) is a stream cut: an HTTP/2 reset, a dropped connection or
socket, a clean close too early. The error names the provider, the events
read and the cause. If no tool from that reply has
started, the turn keeps what streamed (the prose; a tool call still being
written is dropped), appends a `continue:` notice from `angelus` saying what
was cut, and sends again after 1 s, then 3 s. A third cut in the same turn
fails it. A tool that already started is never sent twice: that cut fails the
turn as before.

A request that gets no byte at all (no headers, or headers and then nothing)
within `system.first_byte_timeout` (a Go duration, default `90s`; `0` turns
it off) is a stream cut with no events, and is resent the same way. A
keep-alive line counts as a byte. Raise it for a model on the `chat` wire that
thinks for minutes before it sends anything. The idle timer between events is
separate.

## Images, per model

Each model on a provider takes images or text only. figaro reads the
model's `images` field in the catalog (below): `[models."<id>"] text_only`
in the provider file, then what the provider's catalog says
(`capabilities.image_input.supported`, Copilot's `supports.vision`), then a
fact in figaro's mapping. When none says, the provider-wide `text_only`
decides, and without it images are sent. A text-only model gets each image
part replaced with a note naming what decided it, on every transport, at
send time; the aria's history keeps its images for the next model.

When nothing says and the provider refuses the images (for example a
gateway's 400 `unsupported_capability`, "carries an image, and the selected
model route accepts text only"), figaro sends once more with the notes in their
place, and treats the model as text-only (`src` `refusal` in `@models`)
until the daemon restarts. Only `text_only = false` in the provider file
outranks a refusal.

```toml
[models."vendor/glm-5.3"]
text_only = true
```

## Image size and count, per model

`max_prompt_image_size` (bytes of the decoded image) and `max_prompt_images`
(per request) are fitted before a send when the provider file or a fact in
figaro's mapping states them. An image over the size is sent smaller, with a
note naming the limit and the factor that maps coordinates back; one that
cannot be made that small is replaced with a note. Over the count, the oldest
images are replaced with a note. A provider's own catalog numbers (Copilot
states one image of 3 MiB) are listed but not enforced up front: Copilot took
two images and a 4.5 MB image on such models on 2026-11-08. When a provider
refuses a request over an image's size (Anthropic's wording, directly or
through Copilot's messages route: "image exceeds 10 MB maximum"), figaro downscales to the
catalog's size, or to the size the refusal names, and sends once more; it
never tries a third time.

```toml
[models."vendor/qwen3.8-max"]
max_prompt_image_size = 5242880
max_prompt_images     = 8
```

## The model catalog

Every provider's model list lands in `@models` (`figaro models`, the
`:models` pit) as one shape: `name`, `context` (`default`, `long`),
`max_prompt`, `max_output`, `images`, `max_prompt_image_size`,
`max_prompt_images`, `tools`, `reasoning`, `hidden`, `endpoints`. A field
the provider does not state is absent, not zero. `src` says where each field
came from: `api` (the provider's list), `mapping` (a fact figaro ships) or
`config` (the provider file). The context % uses `context`, the model's
window; routing uses `endpoints`. `max_prompt` is the prompt cap a provider
states (Copilot's `max_prompt_tokens`, below the window): `figaro models`
lists it, nothing enforces it, because Copilot accepts prompts over it.

A provider's catalog is discovered from the provider itself: figaro lists
whatever models the endpoint returns, including ones it has never seen.
Unknown and unsupported rows stay in the inventory; missing limits or booleans
stay unknown rather than guessed. A non-200 response is never parsed as a
catalog, and a failed refresh keeps the last good list with its original fetch
time, marked stale. A direct provider's raw model record is kept as inert
`provider_metadata`: prompts, tools, policy and unfamiliar fields inside it never
configure requests. The direct ChatGPT provider below is the worked example.

### If you route through rou2

rou2 is an optional proxy in front of subscription providers. If your catalog
comes from a rou2 `/models` endpoint, rows may also carry `rou2_discovery`
(reported availability), `rou2_entitlement` (always `unknown` in this version)
and `rou2_adapter` (supported, unsupported or unknown, with reasons), and the
response may carry `rou2_catalogs`, one status per authorized upstream,
including successful empty sources and quarantine with no rows. A healthy
source survives another source's failure. A typed
`subscription_catalog_unavailable` 503 is read for source status only: an
authentication or permission quarantine, or a reset with no accepted snapshot,
removes the rows of that exact upstream if it once published a successful
snapshot, and never restores seeds. rou2 source snapshots are never restored
from persisted `@models` as current account authority.

Each provider reads its list through a mapping: per field, paths into a
list entry, and the first that holds a value of the field's type wins.
copilot, meta, anthropic and openrouter ship their own; anthropic's carries
the context windows its list leaves out as facts. azure and the `gateway`
preset read the generic one, which knows the usual names (`context_length`,
`context_window`, `max_input_tokens`, `max_output_tokens`, `max_tokens`,
`name`, `display_name`, `capabilities.image_input.supported`,
`supports_tools`, `supported_endpoints` and the like), so a gateway that
serves them needs no catalog config.

A provider file can override a model's numbers, and they win over the list.
They also hold for a model the list never names:

```toml
[models."openai/gpt-6-luna"]
context    = 400000        # long = context unless long is given
max_output = 128000
```

A `[catalog]` table replaces keys of the built-in mapping one by one; a key
set to `[]` reads nothing. Rarely needed: for a gateway whose list uses
names the generic mapping does not know.

```toml
[catalog]
list       = "data"                                      # where the array is
context    = ["limits.prompt", "context_length"]
images     = ["architecture.input_modalities has:image"] # array holds the value
reasoning  = ["capabilities.reasoning_effort nonempty"]  # array or object has members
visible    = ["enabled"]                                 # false hides the model

[catalog.facts."glm-5*"]                                 # what the list doesn't say
context = 1048576
```

A path is a dotted key. A fact applies to a model id lower-cased, without
its vendor prefix and with dots as dashes; `glm-5*` matches `glm-5` and
`glm-5-3`, not `glm-50`; the longest pattern wins. A bad path or pattern
fails the provider's build.

## A body cap

A gateway that cuts request bodies at a size (one such gateway cuts at
8 MiB and then answers "Request body must contain valid JSON") declares it with
`max_request_bytes` in its file. `system.max_request_bytes` overrides it per
aria; `0` means no limit. Over the limit, figaro first sends the oldest
images smaller (re-encoded or resized, with a note giving the factor that maps
coordinates back), and only if that is not enough replaces the oldest image
parts with a note saying so, newest images last. It never touches text. If the text alone is over, the send fails with
"request too large" and names the knob. Only the request changes: the
aria's history keeps its images.

## Thinking on the messages format

With `system.thinking_effort` or `system.thinking_budget` set, a model is asked
for adaptive thinking and an effort. Claude up to 4.5 gets a budget instead, and
so does an `@auto` route whose name has no Claude version in it.
Unsigned thinking goes back to models that are not Claude, as input.

A model that refuses this before it answers is asked again, and what it took is
kept for that model until the daemon restarts. If the refusal names the kind of
thinking, only that changes. If it names no cause, the request goes out with a
budget and without unsigned thinking. If that is refused too, the first refusal
is shown and nothing is kept.

A route that allows one attempt only (`@auto`) is never asked twice. It learns
from a refusal that names the kind of thinking, and nothing from one without a
name. The way out there is to ask for no thinking, or to choose the model by
name instead of `@auto`:

```bash
figaro unset system.thinking_effort system.thinking_budget
```

## Route order

1. The first `[[routing.rule]]` whose `model` glob matches.
2. The catalog: `GET base_url + routing.catalog`, then the model's
   `supported_endpoints`. Preference: `responses-ws` > `responses` > `messages` >
   `chat`. A `ws:` prefix marks a socket. One in-process catalog serves every
   figaro of a provider with the same base URL and catalog configuration; a
   changed configuration starts a cold one. The native ChatGPT catalog is never
   restored from persisted `@models` as current account authority. A generic catalog can seed routing from that historical
   form. A catalog older than 30 minutes is refreshed beside the
   turn, with `If-None-Match` when the last fetch was one page with an `ETag`.
   A matching 304 advances validation time, not content fetch time. A turn
   waits for the catalog only when it knows nothing yet and the model is not
   in it with no default to fall back on, and then for at most 3 s. With a
   default, a catalog that is missing or fails is logged and skipped, and
   asked again after five minutes.
3. `routing.default`.
4. Otherwise the send is refused, and the error names all three.

Known unsupported adapter rows remain visible but refuse dispatch before this
order. Missing capability metadata does not prove incompatibility: an unknown
model can use an explicitly configured generic transport under the existing
permissions.

Only the native ChatGPT catalog is account-scoped. Every read of it is checked
against the credential the reading figaro resolved; a changed credential,
including a token refresh, rotates the shared catalog, drops it, and withdraws
its `@models` rows on the existing catalog worker. Two figaros signed in to
different accounts on one provider make the shared catalog flap; neither reads
the other's rows. Two credential changes within a minute stop the native catalog caching:
each listing is then published from its own fetch, and caching resumes once
one credential has held for a minute. A resolver that mints a token per call
therefore never caches.
Copilot, Gemini and other gateway catalogs get no account isolation in this
version: they keep last-good on 401, and a sign-in change shows the previous
list until the next successful refresh.

Persisted `@models` is historical metadata, never verified current entitlement.
After a restart, catalogs whose sources are memory-only are shown stale and
refreshed at once. There is no global sign-in notification or hard
revocation-latency bound: the resolver has no cancellation context, so a stalled
resolve can delay the catalog worker even after its fetch context is canceled. A
late result or callback cannot overwrite or withdraw a newer generation.

## How often a list is read

The daemon lists each configured provider again once its `@models` entry is
older than that provider's `catalog_refresh`: a Go duration in its file
(`"15m"`, `"6h"`), default `"24h"`, at least `"1m"`. A zero, negative, shorter
or unparsable value refuses the config at load, naming the file. The daemon
checks every 30 seconds, nobody has to ask for a model, and a failed listing is
retried after ten minutes, not on every check. A gateway whose catalog changes
in place (a route's context window, say) wants a short interval; `figaro
models --refresh` lists at once. `[models] poll_minutes` is gone and refused at
load.

## The file: `providers/<name>.toml`

```toml
base_url      = "http://localhost:4000/v1"
api_key       = "..."                       # or the provider's env var
cache_markers = "trusted"                   # chat only; see cache-control.md
messages_path = "/v1/messages"              # when base_url does not end in /v1
text_only     = true                        # every model: send images as a text stand-in
max_request_bytes = 8323072                 # the gateway's body cap, less headroom
headers       = { "X-Team" = "figaro" }     # every request, every transport
send_figaro_id = true                       # Figaro-Id: <aria id> on every model request
catalog_refresh = "15m"                     # how old its @models entry may get; default "24h"

[transport_headers.responses]               # one transport only
"X-Experiment" = "1"

[routing]
catalog = "/models"                         # "off" for none; the gateway preset defaults to /models
default = "chat"

[[routing.rule]]                            # file rules run before the preset's
model     = "grok-*"
transport = "responses"
```

The provider fails to build, rather than guess, on an unknown transport, a rule
with no transport, a bad glob, or a spec with no way to route at all.

`send_figaro_id` (default false) names the sending figaro to the host: a
`Figaro-Id` header carrying the full aria id, on every model request of every
transport (messages, chat, responses, and the responses socket's handshake),
replacing any `Figaro-Id` from `headers`. Catalog fetches and decision calls
do not carry it. It is the header HTTP sandbox providers receive, so a gateway
can attribute calls, tokens and cache state per figaro. `anthropic` reads the
same key from `providers/anthropic.toml`. Leave it off for a public host.

## Presets

| Provider | Built in | The file adds |
|---|---|---|
| `copilot` | catalog `/models`; rule `claude-*` → `messages`; Copilot and identity headers; host from the hush token | rules, headers. `base_url` stays Copilot's own override (`token_mode`, `enterprise_domain`). |
| `gateway` | catalog `/models`; default `chat`; credential optional | everything. `base_url` is required; `FIGARO_GATEWAY_BASE_URL` wins over the file. |
| `openrouter` | default `chat`; OpenRouter host; `anthropic/` model prefix | everything. |
| `azure` | default `chat`; credential from `AZURE_OPENAI_API_KEY`, a stored key, or a Microsoft Entra login | everything. `base_url` is required; `AZURE_BASE_URL` wins over the file. |

## Copilot: models, credentials, Responses settings

The `copilot` provider routes models by the capability advertised in the
Copilot catalog. Claude-compatible models use the Anthropic Messages
transport; Responses-capable models such as `gpt-5.6-terra` use Figaro's
native WebSocket Responses transport. Figaro does not start a Copilot CLI
process.

```bash
figaro models
```

For noninteractive use, Copilot credentials are read in this order:
`COPILOT_GITHUB_TOKEN`, `GH_TOKEN`, then `GITHUB_TOKEN`.

Choose a catalog model in an outfit:

```toml
[system]
provider = "copilot"
model = "gpt-5.6-terra"
context_tier = "long_context"
thinking_effort = "high"
reasoning_context = "all_turns"
verbosity = "low"
max_tokens = 16000
```

Responses settings can change between turns on a live figaro:

```bash
figaro set system.model '"gpt-5.6-luna"'
figaro set system.context_tier '"default"'
figaro set system.reasoning_context '"current_turn"'
figaro set system.reasoning_summary '"none"'
figaro set system.max_context_tokens 120000
figaro set system.parallel_tool_calls false
figaro set system.temperature 0.4
```

`system.context_tier` selects the catalog's default or long-context replay
budget; `system.max_context_tokens` can impose a smaller cap. Figaro rejects
a turn that would exceed that budget rather than dropping cached history.
`system.reasoning_context` maps to the Responses API's `auto`,
`current_turn`, or `all_turns` mode. Every Responses model that
reasons is asked for a readable summary of its reasoning: `"auto"` unless
`system.reasoning_summary` says `"concise"`, `"detailed"`, or `"none"`, which
asks for none. It does not expose raw private chain-of-thought. A model that
refuses the question is asked again without it, and the figaro leaves the
question out for that model until the daemon restarts.
`system.temperature` and `system.top_p` are mutually exclusive. A model
switch starts a new Responses cache lineage so opaque reasoning is never
replayed under a different model.

### Reasoning on the chat format

A gateway routed to `chat` gets `system.thinking_effort` as `reasoning_effort`,
moved to the nearest level its catalog lists for the model. With the key unset,
a `default_rung` in the provider file is asked in its place. With neither, or
for a model the catalog says does not reason, nothing is asked and the model
keeps its own default. An effort that is part of the model's name is said by the
name alone. Reasoning that comes back is shown and is returned to the provider
with the later requests; it counts as input there.

A gateway may refuse either without saying why. A 400 or 422 that names no
other cause is asked once more with no effort and no earlier reasoning, and if
that is answered the model is asked that way until the daemon restarts.

## What CTX counts

`figaro status` and the `CTX` column in `figaro list` report **context used**:
the last turn's prompt plus that turn's output, i.e.

```
input_tokens + cache_read_input_tokens + cache_creation_input_tokens + output_tokens
```

All three input buckets count: with prompt caching on (the default) most of
the prompt comes back as a cache read, so summing only `input_tokens` would
under-report a long figaro by orders of magnitude. Messages appended after the
last metered turn are estimated at chars/4 and the figure is prefixed `~`.

The window it is measured against comes from the provider (Anthropic reports
`max_input_tokens` on `/v1/models`; `figaro models` shows the same numbers).
`system.max_context_tokens` overrides it in either direction:

```bash
figaro set system.max_context_tokens 200000   # pin the window
figaro unset system.max_context_tokens        # back to the provider's number
```

Unknown models report no window rather than a guessed one, and status then
prints a bare token count.

## Azure AI Foundry, signed in with Microsoft Entra

```sh
figaro provider login azure            # asks for the endpoint and tenant once
figaro set system.provider azure
figaro set system.model <deployment>   # the deployment name, not the model family
```

The login is Entra's device flow: a code to enter at Microsoft's device page,
then hush holds the tokens and refreshes them with its `entra` grant, which
names the scope on every refresh. A hush agent without that grant refuses the
registration, and the login says to update hush.

`providers/azure.toml` keeps what the login asked for. Every key but
`base_url` is optional:

```toml
base_url  = "https://<resource>.openai.azure.com/openai/v1"
tenant    = "contoso.onmicrosoft.com"   # or the tenant id; default organizations
client_id = "..."                        # default: the Azure CLI's public client
scope     = "https://ai.azure.com/.default"   # default: Cognitive Services
authority = "https://login.microsoftonline.us" # sovereign clouds only
```

The account needs the Cognitive Services OpenAI User role on the resource. A
tenant whose policy blocks the Azure CLI's client needs an app registration of
its own (a public client with the Cognitive Services delegated permission),
named by `client_id`.

## Declaring a provider: a gateway of your own, with OAuth

A file in `providers/` that names a `preset` creates a provider of that name.
No Go code per provider; the file is the registration.

```toml
# providers/house.toml
preset   = "gateway"                       # chat, OpenAI-compatible
base_url = "https://llm.example.org/v1"

[oauth]                                    # optional; makes `figaro provider login house` work
issuer    = "https://auth.example"         # its /.well-known/openid-configuration is read
client_id = "house"
scopes    = ["openid", "profile", "groups"]   # the device flow adds offline_access
flow      = "device"                       # the default, or "pkce" (below)
# discovery = "http://.../.well-known/..." # fills issuer, client_id, scopes the file leaves out
```

```sh
figaro provider login house
figaro set system.provider house
figaro set system.model <model>
```

`gateway` is the only preset. Every key the `gateway` row above takes works
here too (`cache_markers`, `headers`, `routing`), and `<NAME>_BASE_URL` wins
over `base_url`. A preset on a built-in's name is ignored with a warning. Files
are read when figaro loads its config; a running daemon picks up a new one when
it restarts.

With `[oauth]`, the credential is the token hush holds under the provider's
name: the login runs the flow against the issuer and hands the pair to
hush, which refreshes it with its `refresh_token` grant and stores each rotated
refresh token. Endpoints off the issuer's origin are refused, the issuer must
be https, and every issuer call carries a `figaro/<version>` User-Agent. No
audience is sent.

`flow = "pkce"` is for an IdP with no device flow (Kanidm): the authorization
code grant with PKCE (S256) as a public client. The login listens on
`127.0.0.1` at a port the OS picks, opens `$BROWSER` or the platform opener on
the authorize URL (and prints it), and waits up to five minutes for the
redirect to `http://127.0.0.1:<port>/callback`, an IP literal rather than
`localhost` per RFC 8252. The IdP must accept any loopback port for the client
(Kanidm: `enable-localhost-redirects` on a public client). A redirect whose
`state` is not this login's is answered 400 and the login keeps waiting.
Scopes go out as written, with no `offline_access` added, and a login that
gets no `refresh_token` fails, since hush could not keep it fresh.

For a registered fixed loopback callback, set `oauth.redirect_uri` to an
HTTP loopback URL with an explicit port and path. Figaro binds that address
before opening the browser, and uses the identical URI for authorization and
exchange. An occupied port fails before the browser opens. With the setting
unset, the random-port flow above is unchanged.

`oauth.authorize_url` and `oauth.token_url` override discovery endpoints. Both
must remain on the HTTPS issuer origin, with no userinfo or fragment; the
token endpoint also refuses query parameters. Setting both for PKCE skips
discovery. `oauth.authorize_params` adds provider-specific authorization
parameters. Protocol-owned names (including state, redirect URI, client ID,
scope and PKCE fields), duplicates and case-folded collisions are refused.

A Responses backend can set `[responses] omit_fields = ["max_output_tokens"]`.
Only named top-level fields are removed: nested tool arguments are unchanged.
The transport fields `model`, `input`, `stream`, `store`, `type`, `headers`,
`agent_task_id` and `initiator` cannot be omitted. Unconfigured providers keep
the existing request shape. `store = false` and HTTP streaming remain intact.

A Responses model that answers 400 or 422 and names no cause is asked once more
without the summary, `include` and its earlier reasoning. When that is answered,
the figaro leaves the summary and `include` out for that model until the daemon
restarts, and the earlier reasoning too once it was the only thing left out.

A route pinned to one attempt (`@auto`) cannot be asked twice. It is never sent
`include`, and is asked for a summary only when `system.reasoning_summary` is
set; if it refuses then, unset that key. Earlier reasoning goes back to it.

Set `[responses] no_replay = true` when a backend must not resume incomplete
output. Its failures carry a no-replay marker through the Agent boundary, so
partial text or an unfinished tool call ends the turn instead of adding a
synthetic continue request. Provider image-refit and catalog-route resends are
also disabled. This is an explicit declared-provider policy, not a model-name
heuristic; the default preserves legacy behavior. A complete tool result can
still start the next ordinary generation. Subscription configurations should
set this policy even when the gateway itself never retries.

A credential-free ChatGPT subscription example is in
`examples/providers/chatgpt.toml`. Its catalog is the fixed metadata GET
`https://chatgpt.com/backend-api/codex/models?client_version=0.177.4`, using the
existing provider credential owner and declarative `[catalog]` mapping. The
version comes from Codex tag `rust-v0.177.4`, peeled source
`50c90d2e9294930c2a5ee77eb106498f1e2a096e`. Source evidence and mocked tests do
not prove account-native availability, entitlement, inference or cache support.
The raw inventory ignores picker visibility, minimum-client and API-visibility
hints. Only explicitly mapped native facts become capabilities; other model
fields stay inert metadata. Unknown models use the configured Responses default
only for an explicit authorized user request, never a discovery trial.

Native ChatGPT discovery is memory-only, rejects redirects, and applies a
2 MiB decoded whole-refresh budget, 10,000 rows, 100 pages and a 10-second
cancellation context; gateway catalogs keep their previous tolerance.
Its GET sends the Responses identity headers except the inference-only
`OpenAI-Beta` and `Content-Type`, as Codex does at that tag. A contextless credential resolve can exceed that deadline;
late canceled results cannot publish. A matching ETag revalidates only existing
same-generation complete content. Direct Anthropic already uses
OAuth-capable `/v1/models`, but its owner isolation, whole-refresh budgets and
error sanitization are a separate follow-up: do not assume equivalent guarantees.

`oauth.claim_headers` maps public request headers to arrays of claim keys in the ID token returned by this login's
HTTPS token exchange. Login checks issuer, audience, expiry and bounded header
values, then saves only the configured public header in the provider file.
The ID token is not written to that file. This metadata is routing attribution,
not an authorization grant or an independently verified bearer. No manual
account header is needed. Mint an independent login chain: never
copy a rotating refresh token from another process or the temporary proxy.
Do not configure a paid API key or fallback in a subscription-only provider.
Until subscription decision endpoints exist, set
`system.methods.enabled = false`; `/decisions` and `/systemone` are not chat
Responses endpoints. A successful plain response does not prove refresh,
tool continuation or subscription capacity.

Without `[oauth]`, the provider takes `api_key`, or the variable
`api_key_env` names, and may run keyless, as `gateway` does.

The key is looked for in this order (`boot.BuildResolver`): the environment;
`api_key_file` (relative to `$CREDENTIALS_DIRECTORY` when not absolute; a
named file that is missing or empty is an error); `$CREDENTIALS_DIRECTORY/<provider>`;
the stored `api_key`, decrypted through hush when it is `AGE-ENC[...]`; then
`[oauth]` through hush.

### A service token instead of a login

A daemon with no user to log in (a container, a server) can authenticate as an
OAuth client with the client_credentials grant:

```toml
# providers/my-gateway.toml
preset        = "gateway"
base_url      = "https://gateway.example.org/v1"
service_token = "my-gateway"

# config.toml
[service_tokens.my-gateway]
issuer            = "https://auth.example.org"   # or token_url
client_id         = "figaro"
secret_credential = "gateway-client-secret"        # a file in $CREDENTIALS_DIRECTORY
audience          = ["https://gateway.example.org"]
```

`service_token` replaces every other source: a failed mint is an error, never a
keyless request, and it cannot sit beside `[oauth]`. The daemon mints one token
per client and shares it across figaros, renews it a minute before expiry, and
mints again when the gateway answers 401. `provider login` refuses such a
provider; `provider ls` shows the client and flags a missing secret.

An IdP that grants no client_credentials (Kanidm) may still exchange a
service account's long-lived API token for a short access token, by RFC 8693
token exchange:

```toml
[service_tokens.my-gateway]
grant              = "token-exchange"
issuer             = "https://idm.example/oauth2/openid/my-gateway"   # or token_url
client_id          = "my-gateway"
subject_credential = "gateway-api-token"          # a file in $CREDENTIALS_DIRECTORY
scopes             = ["openid", "groups", "profile"]
# subject_token_type = "urn:ietf:params:oauth:token-type:access_token" (the default)
```

The client is public: `client_id` goes in the body and nothing else
authenticates it, so `secret_credential` and `auth_method` are refused (Kanidm
answers `invalid_request` to a secret on an exchange). The subject is read
from its file at every exchange and held nowhere else. Caching, sharing,
renewal and the retry on 401 are client_credentials'. systemd copies a
`LoadCredential=` file when the unit starts, so a rotated subject reaches the
daemon at its next restart.

### An external credential socket

A daemon with no user session can take a provider's bearer from an external
minter (`hush cred serve`) over a unix socket:

```toml
# providers/anthropic.toml
[cred]
socket = "/run/hush-cred/anthropic.sock"
name   = "anthropic"
```

`[cred]` works on built-in and declared providers alike and replaces every
other source: a socket that does not answer or refuses is an error, never a
keyless request, and `[cred]` cannot sit beside `[oauth]` or `service_token`.
Figaro caches the access token until 30 s before the expiry the socket reports,
never holds a refresh token, and re-fetches once on an upstream 401.
`provider ls` probes the socket and reports whether it answers or why it
refused; `provider login` points to `hush cred login <name>`; `provider logout`
leaves it in place.

## Credentials

```sh
figaro provider ls                 every provider, the source in use, and the others
figaro provider ls copilot         one provider's sources in order, and who owns each
figaro provider login copilot      sign in
figaro provider logout copilot     remove figaro's copy
```

`login` runs the provider's own flow: OAuth for `anthropic`, a device code for
`copilot`, `meta` and `azure`, and `[oauth]` for a declared provider. A provider
with no flow (`openrouter`, `gateway`) asks for an API key and seals it into
`providers/<name>.toml` as `AGE-ENC[...]`.

A stored sign-in belongs to one address: scheme, host and port of the
provider's `base_url` when it was given. One from an older figaro takes the
address of its first use. If `base_url`, a config base or `<NAME>_BASE_URL`
later names another, the sign-in is not sent there and the error names both
addresses; `figaro provider login <name>` binds it anew. The binding lies in
`figaro-sign-in-address/` in hush's state directory.

A device-code sign-in asks for its answer after 10, 20 and 40 seconds and then
every 30, or at the provider's own interval when that is longer. It shows the
time left and stops by itself when the code ends, after ten minutes at most.
Start it again to get a new code.

`ls` lists sources in the order above, so the first is the one in use. `copilot`
is the exception: unless `token_mode = "direct"`, it uses only the credential
hush holds, and its other sources are what would be handed to hush again the
next time that credential is missing.

`logout` removes what figaro wrote and nothing else:

| Source | logout |
|---|---|
| the hush credential (OAuth, device code, copilot's exchange) | deleted from hush |
| a sealed `api_key` (`AGE-ENC[...]`) | its line removed from `providers/<name>.toml`; the file goes when nothing else is in it |
| a plaintext `api_key` | kept: you wrote it |
| `api_key_file`, `$CREDENTIALS_DIRECTORY/<name>` | kept: the file or the service manager owns it |
| `service_token` | kept: the daemon mints it from config |
| `[cred]` | kept: the external minter owns it |
| the environment | kept: figaro cannot unset its parent's variables |

It names each source it kept and exits 1 while one would still sign figaro in.
It removes figaro's copy only: a token the provider issued, or a key it minted
(`meta`), stays valid there until revoked with the provider. Nothing caches a
token past it, so the daemon's next request already goes without.

## Not a provider: decision models

A decision model (jev, decision-1) is never a figaro's `system.model`; setting
one is refused. It is asked with `figaro decide`, which sends through an
ordinary provider named by `system.decide.provider`. See
[decisions.md](decisions.md).

## Translation channels

`chat` writes `<name>`, `messages` writes `<name>-messages`, and both Responses
transports write `<name>-responses`. The names predate routing, so existing figaros
keep their caches. Entries are translated as they land only when routing is
static (a default, no catalog, no rules); otherwise they are translated at send
time, once the model's transport is known. A gateway is static only with
`catalog = "off"` and no rules.

## Checking a route

`figaro doctor provider --id <id> -j` files Responses streams as `WS` or `SSE`
and HTTP round-trips by path. `figaro models` preserves unknown and unsupported
inventory rows; being listed does not establish an executable route or entitlement.
