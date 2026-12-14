# subagent-routes

Registers the `model_map` delegation backend with a per-chat choice. It reads the same
`delegation.backends.model_map.options` as Hermes's advanced-delegation plugin (disable that plugin:
`hermes plugins disable advanced-delegation`), so `delegate_task` keeps the same per-task `option`.
Which routes exist, which models they use and how they are described come from your config and from the
hub's Settings (stored in `$HERMES_HOME/model-profiles.json`, see below); the plugin names no model or provider.

## Config

```yaml
delegation:
  backend: model_map
  backends:
    model_map:
      default: standard          # route a task without `option` uses (else the chat's own model)
      options:
        - name: cheap            # required: name, description, model, and provider or base_url
          title: Cheap model     # shown in the hub's picker (default: the model)
          description: "Fast and cheap. Simple single-step work."
          provider: my-provider
          model: model-a
        - name: strong
          title: Strong model
          description: "Hard judgment only."
          provider: my-provider
          model: model-b
          helper: true           # also offered as "<title> when stuck": one helper at a time
          auto: false            # Auto never picks it; only a pin to this route does
          via: My provider, pay per token   # picker line: "... through <via>."
          # line / emphasis replace the whole picker line and its bold part
          # also passed to the child: base_url, api_key, api_mode, reasoning_effort, service_tier, fallback_providers

plugins:
  entries:
    subagent-routes:
      settings:
        wait_guidance: true      # tell subagents (each turn) and chats (once) to wait without sleep polling
        sleep_guard: true        # refuse a foreground `terminal` command that waits by sleeping
```

Route names `auto`, `none` and anything starting with `help-` are reserved. An option without a name, description or model, without a `provider` or `base_url`, with a repeated name or with a reserved name is skipped. The sleep guard refuses a `sleep` of more than 30 seconds, and `while` or `until` loops that sleep, in a foreground `terminal` command; a command run with `background=true` is never refused.

## Per-chat choice

The hub sets it through `GET/PUT /api/plugins/subagent-routes/sessions/<session id>`: `auto`, a route name
(every subagent runs there), `help-<route>` (subagents run on the chat's own model; the model may start one
helper on that route), or `none` (subagents refused). Choices are kept in `$HERMES_HOME/subagent-routes/choices.json`
and follow a chat across context compression. A chat without a choice uses its profile's `subagents` (else `auto`).
The chat's next turn gets one line saying the rule.

## Texts on Auto

Nothing is configured: the line under the hub's picker is "The model picks a route for each subagent: " and the
titles of the routes Auto may pick for this chat, in its order, joined "A, B or C"; the note in the user's message
lists one `- name: description` line per such route, with the description in force for the chat (chat wording,
else the profile's, else the route's own). The `delegate_task` description keeps only its fixed sentences. The
old `guidance` keys are gone and ignored.

## Model profiles store

`$HERMES_HOME/model-profiles.json` (mode 0600, written atomically under `model-profiles.lock` by the dashboard
API only; read by the gateway and by Hermes's `agent/model_profiles.py`). Missing = nothing changes.

```json
{"version": 1,
 "routes": {"<name>": {"title", "description", "provider", "model", "base_url", "auto", "helper",
                       "description_at": 0, "deleted": false}},
 "route_order": ["<name>", "..."],
 "default": {"settings": {}},
 "profiles": [{"id": "p_<hex>", "name": "...", "match": {"providers": [], "models": []}, "settings": {}}],
 "chats": {"<session id>": {"profile": "<id>", "overrides": {"route_auto": {"<route>": true},
           "route_descriptions": {"<route>": "text"}, "auxiliary": {"<task>": {"provider", "model"}}}, "at": 0}}}
```

- `routes` overlays `delegation.backends.model_map.options`: it edits a config route's title, description,
  `auto` and `helper` (never its name, provider, model or base URL), adds hub routes, and `deleted` hides one.
  `route_order` lists names to put first. Editing a description stamps `description_at`.
- Profiles, in match order: the config's `model_profiles` (read-only, id `d_<name>`; `settings.fence: true`
  marks a fence), the store's, then Default (id `default`: the config entry named Default, if any, with
  `default.settings` on top). Settings: `main {provider, model}`, `reasoning_effort`, `approvals`,
  `auxiliary {task: {provider, model}}`, `subagents`, `subagent_routes [names]` (the profile's routes; absent =
  all), `route_auto {name: bool}`, `route_descriptions {name: {text, base_at}}`, `max_spawn_depth`,
  `max_concurrent_children`.
- A chat's profile: a fenced config profile that matches the chat's main provider/model always wins; else the
  one the chat picked; else the first whose `match` names its provider id, model id or `provider/model` (`*` =
  every provider). A fenced chat sees only its profile's routes.
- Auto may pick a route when the chat's switch says so, else the profile's, else the route's `auto`. A task whose
  `option` names a route switched off is refused with the routes allowed; no `option` still takes `default`.
- Chat entries are written at the compression tip and read walking up, like choices, and dropped when the
  session is deleted.

## Dashboard API

All under `/api/plugins/subagent-routes`, JSON; errors are `{error, message}` (400, 404 `not_found`, 409
`exists`). The hub decides who may call what (route writes: admins).

| call | body | answer |
|---|---|---|
| `GET /settings` | | `{routes: [{name, title, model, provider, base_url, description, auto, helper, source, description_at}], profiles: [{id, name, source, match, settings, fence, read_only, shared_changed}]}` |
| `POST /routes`, `PUT /routes/{name}`, `DELETE /routes/{name}` | route fields (`name` renames a hub route) | the `/settings` answer; a config route's name or connection: 400 `read_only` |
| `POST /profiles`, `PUT /profiles/{id}` | `{name, match, settings}` (PUT: any of them) | the profile; 400 `bad_settings`, `read_only` |
| `DELETE /profiles/{id}` | | the `/settings` answer; Default or a config profile: 400 `read_only` |
| `GET /sessions/{id}` | | `{choice, choices, choice_profile, profile, profiles, profile_locked, profile_settings, routes: [{name, title, model, provider, in_profile, auto_profile, auto, description_profile, description}], overrides}` |
| `PUT /sessions/{id}` | any of `{choice}`, `{profile}`, `{route_auto: {name: bool or null}}`, `{route_descriptions: {name: text or null}}`, `{auxiliary: {task: {provider, model} or null}}` | the GET answer; a new profile clears the chat's overrides and choice; 400 `fenced`, `bad_profile`, `bad_choice`, ... |

`shared_changed` lists the routes whose description changed after the profile reworded it. A choice in
`choices` has `id, label, group, line, em`; the first of the routes outside the profile (group "Other routes,
every subagent on") has `sep: true`.
