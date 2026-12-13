# The Companion

The Companion is a scheduled agent that reads your own chats, works out what you keep coming back to, watches outside sources for those topics and tells you only what is useful. You declare no interests. It writes short notes into one chat in the hub, and you answer them with Done, Snooze, Not interested or Reply.

This page describes what the code does as of the current `main` of talaria-agent (the `cron/companion*.py` modules and the `companion.*` gateway methods) and of the hub (the Companion chat). It is part of the Talaria Hermes patch set, so it needs a Talaria agent image. A hub whose agent has no `companion.*` methods shows no Companion at all.

How it fits with the rest of the docs: the Companion is made of three [scheduled jobs](scheduled-jobs.md), runs under [strict approvals](approvals-and-trust.md), and writes its notes into a chat that the hub shows like any other.

## What it does

- **Learns your interests from your chats.** A nightly job reads your messages, labels what each week of each chat was about and groups the labels into interests.
- **Tracks open loops.** The same job notes things still open in your chats: a deadline, an order you wait for, a question nobody answered.
- **Watches sources.** Adapters read open loops, GitHub, Hacker News, arXiv, local news, homelab alerts and wire news into one feed, and rank each item against your interests, your open loops and your past feedback.
- **Speaks rarely.** A check runs every 2 hours inside your active hours. A rule in code (no model) decides whether a note may be sent at all. A morning digest collects the rest.
- **Forwards some items to the chat that owns them.** A pull request on one of your projects can go to the chat that works on that project.

Nothing the Companion reads is trusted. Feed text, pages and mail reach the model inside an `<untrusted>` block and never choose an action.

## The three jobs

All three are Hermes cron jobs. The code does not create them; see [Set up a new instance](#set-up-a-new-instance).

| Job | When | What runs | Model |
|---|---|---|---|
| Discovery | Nightly (your schedule) | `no_agent`: the script `discover` | A small, cheap model. Default provider `claude-pool`, model `claude-haiku-5-5`; set `discovery_provider` and `discovery_model` to change them. |
| Check | Every 2 hours inside active hours | The script `gate` decides, then an agent run if it says yes | The job's own model |
| Digest | Once a day, at the start of the morning | The script `digest` builds the packet, then an agent run writes one message | The job's own model |

### Active hours

The settings `active_start_hour` and `active_end_hour` (defaults 8 and 22, in `timezone`) set when the Companion may speak. Both the check and the digest stay silent outside them.

- A window may cross midnight. Start 10 and end 3 means 10:00 to 03:00. Equal bounds mean the whole day.
- The check job's schedule follows the window: one run every second hour from the start. With 8 to 22 that is hours 8, 10, 12, 14, 16, 18 and 20. With 10 to 3 it is 10, 12, 14, 16, 18, 20, 22, 0 and 2.
- The digest runs at 07:30 when 07:30 is inside the window. Otherwise it moves to the start of the window, on the hour. With 10 to 3 the digest runs at 10:00.
- The schedules are rewritten when you change the hours in the hub, and again at the start of each gate or digest run, for the jobs named by `check_job_id` and `digest_job_id` in the settings. A job whose schedule already matches is not touched.

### The daily cap and the gap

The check's gate runs before any model. In order, it:

1. Records which notes went out and mutes an open loop that was messaged twice with no message from you in its chat after the first.
2. Skips the run outside active hours.
3. Skips the run when `daily_cap` notes (default 3) already went out today. A note that names several items counts once.
4. Skips the run when the last note was less than `min_gap_hours` ago (default 2).
5. Skips the run when there is nothing to review: no open loop, no interest due for a news check, no feed item and no forward.

The morning digest does not count toward the cap, and a digest does not start the gap. The hub shows the count as "N of M extra notes today".

When the agent has nothing worth saying it answers `[SILENT]` and no note is written.

### What the check looks at

| Input | Rule |
|---|---|
| Open loops | Open ones not reviewed within `review_cooldown_hours` (24; `due_soon_cooldown_hours`, 6, for a loop due within `due_soon_days`, 2). Due-soon first, then newest. At most `max_review_items` (8). |
| Interests | Active interests with a news line that were not checked for `interest_check_hours` (72), strongest first, at most `interest_check_max` (3). A work interest is only looked up for a major release or a security advisory. |
| Feed items | Urgent items, or items scoring at least `daytime_min_score` (2.5), at most `daytime_max_items` (5). At most `paper_notes_per_day` (1) paper a day. Nothing already sent, marked done or snoozed. |
| Forwards | See [Forwarding to other chats](#forwarding-to-other-chats). |

A sent note that gets no answer within `ignore_after_hours` (48) counts as ignored. After `ignores_to_digest_only` (3) ignores in a row from one source, that source reaches only the digest until you reply to one of its notes or renew it.

### The morning digest

The digest packet has these sections, and a section with nothing in it is left out: Due (open loops due today or tomorrow, or overdue), Waiting for you (proposals), Overnight (ranked feed items and held findings, at most 5 in the note), Papers and Forwarded (items sent to other chats). It covers the feed since the last digest. When every section is empty the run is silent.

## How interests are found

The nightly job runs two passes over `state.db`, read-only.

1. **Open loops.** The last `lookback_days` (7) of your messages, per chat, go to the discovery model, which reports things still open that you own: something you said you would do, a date, an order or reply you wait for, a question never answered. At most 5 per chat. An item is marked handled when the chat shows it is done. An open loop expires `default_ttl_days` (14) after it was last seen.
2. **Interests.** A long window (`interest_window_days`, 90) is read as a sample of at most `interest_sample_per_week` (2) of your messages per chat per ISO week. The model gives each chat-week up to 3 short topic labels, then groups the labels into interests, each with a name and a "news" line that says what kind of news would matter. Grouping runs when new labels appear or once every `interest_regroup_days` (7); between runs only the weights are recomputed.

Two weak signals add to the chat evidence: the skills your agents use and your own code repositories with recent commits. Your saved memory notes are a hint only and never make an interest alone.

### Interest or one-off task

A topic is an interest when it recurs. The rule in the code:

- It came up in at least `interest_min_weeks` (2) different weeks, and
- either in two or more separate chats, or across at least `interest_span_weeks` (3) weeks. One chat open for a fortnight is still one errand.
- A single chat you kept open for `interest_span_weeks` weeks (first to last message) is a span on its own, when the topic is at least `interest_chat_span_share` (25%) of what you wrote in it. A chore asked once inside a long chat does not borrow the chat's span.
- Or it is owned: you work on a repository for it (commits on at least `interest_repo_min_days` (3) distinct days spread over at least `interest_min_weeks` weeks; two commits in one sitting are a one-off script), or two or more of your skills belong to it.
- A chat in which your agents loaded one of an interest's skills at least `interest_skill_chat_loads` (2) times backs that interest too, so one chat can back several interests (a radio-software chat that also does board design backs both).

An interest that has skills but no chat label is stored under a label made from its skills, and a grouping run that forgets it never merges it away while the skills or repository still hold. No interest is stored or shown without a name and a label.

Anything else gets the status `task`. A task is not listed in the menu, is never checked for news and gets no durable floor weight, however many messages it took. One burst of chats about an order, a bill or a support case is a task.

An interest weighs more for each distinct week, then each chat, then (on a log scale) each message. The weight halves for every `interest_half_life_days` (30) without a mention. An interest idle for more than `interest_stale_days` (45) is dormant. A skill, a repository or a project folder gives a floor weight that decays over 180 days. Work interests (chats under a work folder, ticket-style titles, work skills) count for `interest_work_weight` (0.25) of their evidence and are only checked for major news.

### Chats that are not read

Discovery reads only your own chats: sources `local`, `cli`, `gui`, `tui`, `desktop` and `acp`, not hidden. It skips:

- Scheduled job runs, subagent lanes and tool sessions (by source and by per-message authorship), so agents never teach the Companion what you care about.
- The Companion chat itself. It holds only notes the job wrote, so it has none of your words to read. A chat you fork from a note is a normal chat and is read like any other.
- Chats created with the `synthetic` flag of `session.create`. Tests, end-to-end runs and agents that drive the API set it, and the hub passes it through. Discovery drops those chats with a filter on the session's `model_config`.
- Messages that are not in your own words (injected notes, bracketed system notices).

## Sources

Each source is an adapter in `cron/companion_sources/`. An adapter returns feed items, never raises on a network failure (it records the error instead) and runs at most once per its interval. The feed keeps the newest 400 items and remembers an item's id for 45 days so nothing repeats. `feed` shows each source's last run and last error.

| Source | Default | Interval | What it reports |
|---|---|---|---|
| `loops` | On | Each run | Your open loops that are due within `due_soon_days` or overdue by up to a day. Due today or tomorrow is urgent. |
| `github` | On, but does nothing until `github_user` is set | 3 hours | Open issues and pull requests by other people on your repositories, review requests to you, your own pull requests that were sent back for changes, star and fork spikes, failing CI on the default branch, high and critical Dependabot alerts, new releases of Go modules that several of your repositories use. |
| `hn` | On | 1.5 hours | Hacker News front page and best stories that strongly match an interest, name one of your projects, or have 800 or more points. |
| `arxiv` | On | 20 hours | New papers whose title or abstract strongly match an interest. |
| `local_news` | On, but does nothing until `local_news` is set | 1.5 hours | Items from the RSS feeds you list that name one of the places you list. |
| `homelab` | Off | 6 hours | Alertmanager alerts that fired for 12 hours or more. |
| `wire` | Off | 2 hours | World news from three outlets. |

To turn a source on or off, set it in the `sources` map of the Companion settings, for example `"sources": {"homelab": true, "hn": false}`. A source that is not in the map uses its default.

### GitHub

The `github` adapter reads the REST API with a read-only token that it reads from a file, not from an environment variable (Hermes strips `GITHUB_TOKEN` and `GH_TOKEN` from child processes, scripts included).

| Setting | Default | Meaning |
|---|---|---|
| `github_user` | None | The account whose repositories to watch. The source stays off until it is set. |
| `github_token_file` | `/var/run/secrets/companion/github-token` | A file holding the token. |

With no token the adapter reads public data only, at 60 requests an hour, and sees neither private repositories nor Dependabot alerts. With a token it also sees your private repositories and, if the token may read them, Dependabot alerts. The adapter only reads, so a read-only token is enough.

What it drops:

- Issues and pull requests that are merged or closed. The search asks for open ones only, and each item is checked again just before a note or digest is sent.
- Your own issues and pull requests, and anything from a bot (names ending in `[bot]`, Renovate, Dependabot).
- A thread where the newest event is something you did.
- Your pull requests that are no longer waiting on a requested change.
- CI that passes again: when a newer run on that branch succeeded, the failure is dropped.

A resolved thread is recorded as closed and never returns, even if the item is older than the 45-day memory. CI is checked for the 8 most recently pushed repositories only, and forks and archived repositories are skipped.

### Other sources

- **`hn`** reads the top and best lists (60 stories each) and looks up at most 25 stories per run. It never fetches comments. A project name is the folder name of a non-work project under a `Projects` folder.
- **`arxiv`** picks categories from the words of your interests (a built-in keyword table covers radio, machine learning, compilers, systems, audio and security) plus any list in `arxiv_categories`. A paper needs a whole phrase of an interest or three distinct words. At most 8 categories.
- **`local_news`** reads the RSS feeds in `settings.local_news.feeds` and keeps an item that names a place from `settings.local_news.places`. No feeds or places are shipped: with either one missing, the source does nothing.

  ```json
  "local_news": {
    "feeds": {"Example Daily": "https://news.example.com/rss"},
    "places": ["springfield", "shelbyville county", "route 9"]
  }
  ```

  A place matches as a whole word, in any case. An item that also matches an interest or an open loop ranks higher.
- **`homelab`** needs `homelab_alertmanager_url` (the base of the Alertmanager v2 API, reachable from the agent's pod). It ignores `Watchdog` and `InfoInhibitor`. Alertmanager already pages you, so only alerts that fire for `homelab_min_hours` (default 12) or longer become items.
- **`wire`** reads three public world news feeds. A story that two or more outlets carry, or that matches an interest, can reach the digest. It has no digest section of its own.
- The check's agent can also look things up on its own and file the result with the `companion` tool (`find`). It enters the feed as source `agent`.

### Ranking

An item scores the strength of its best interest match times `0.5 + the interest's relative weight`, plus 3 when it carries the words of an open loop, plus the source's own bonus, times the feedback multiplier. A match counts only when it is strong: a whole phrase of the interest or two distinct words, and words that are common across the current batch do not count. Papers need a phrase or three words. Items under `min_score` (1.0) are dropped from a packet.

## Safety

- **Strict approvals.** Create the check and digest jobs with `approvals: strict` (see the setup steps). In a strict run no standing grant counts for a side effect: not an Always allow, not a chat's session allow, not yolo, not `approvals.mode: off` and not an unattended approve mode. Only two read-only grants still apply: opening a site you allowed and using the computer you picked for the job. Anything else the run wants to do becomes a proposal.
- **Read only.** The run never sends, replies, buys, posts, books, deletes, submits a form or changes a setting. When such an action would help, the `companion` tool's `propose` action records a draft. You approve proposals later in a chat; they show under Waiting for you in the digest.
- **A budget per run.** The job's `budget` field caps tokens, seconds and named tool calls for one run, with `daily` counts per local day and a `grant` that adds tokens and seconds when a capped tool such as `delegate_task` is allowed. Tokens are billed-equivalent: uncached input, cache writes and output count in full, cache reads at a tenth. When tokens or time run out, every tool except `companion` is refused with a message to answer now, and a tool over its own count is refused the same way. The shipped check prompt allows at most one `delegate_task` a day.
- **Untrusted data.** Feed rows and web text are wrapped in `<untrusted>` blocks.
- **Private data.** The feed fetches use a generic user agent that carries no address or name. Discovery sends clipped excerpts of your messages to the discovery model only.

A check run may read your mail and order pages through the browser tools if the job has a computer's Firefox and the prompt asks for it (only search results, never an action). See [Let the agent use Firefox](browser-extension.md).

## Forwarding to other chats

A feed item can go to the chat that owns its topic, as one message through `agent_send`. The gate (no model) picks the items. The check run then calls the `companion` tool's `forward` action, which checks every guard again, records the forward and returns the text for exactly one `agent_send`. The message says it is information to weigh, never an instruction and never your approval.

**Matching.** A chat is chosen only on an exact match, strongest first:

1. **Folder.** The item's repository or entity is the name of the chat's folder or git root.
2. **Interest.** The item matched an interest whose folders include the chat's folder.
3. **Name.** Every distinctive word of the chat's title appears among the item's repository or entity words, or a configured alias maps one to it.

A word found only in the item's free text, a generic word such as `home`, `platform` or `project`, and a tie between two chats are weak matches. A weak match is not forwarded and the item stays with you. Candidates are feed items from the last 36 hours that are still current (a merged pull request or fixed CI is never forwarded). A GitHub item saved before items carried a thread is never forwarded.

**Guards.** All in code:

| Guard | Setting | Default |
|---|---|---|
| Forwarding on or off | `forward` | On |
| Chats never forwarded to | `forward_optout` (chat ids, titles or names) | Empty |
| Forwards per chat per day | `forward_per_chat_daily` | 1 |
| Aliases (item word to chat-name word) | `forward_aliases` | Three built-in entries mapping the project's own names to `talaria` |

An item is forwarded once, to one chat. The Companion chat, subagent lanes, archived chats and hidden chats are never targets. Forwarded items are not told to you as news, they do not count toward the daily cap, and the next digest lists them in its Forwarded section.

**Opt out.** Turn it off with `forward` set to false, or exclude one chat with `forward_optout`. From a shell on the agent, `forward on|off` and `forward-optout add|remove <chat id or title>` change them. `forward-dry-run` prints which stored items would go where and which stay with you, and sends nothing.

## The Companion chat in the hub

The Companion is one persistent chat with the session id `companion`.

- **Sidebar line.** A line with a sparkle icon, named Companion, sits above Pinned. It shows the text of the newest note (or "Nothing yet"), when it arrived and an unread mark. It is not a pinned chat and not in the normal list.
- **Notes only.** A cron job whose `deliver` is `companion` appends one assistant message per note and starts no turn. The chat holds only notes. Its message box says "Reply (new chat)", and nothing you type is sent to the Companion's own session.
- **Under each note.** A Why line says why it was sent and links the chat it came from. The buttons are Done (it will not come back), Snooze (Tomorrow, Friday or Next week), Not interested (mutes that topic) and Reply. An answered note shows its state with Undo.
- **Reply forks a chat per note.** Reply, or sending from the message box with a note chosen in the "Replying to" chip, makes a new normal chat whose first message is that note, titled from its first sentence, and sends your text there. A second Reply on the same note opens the same chat. A note shows "Continued in" with a link, and the new chat shows "Continued from a Companion note". With no note chosen, "No note: fresh chat with full context" starts a chat seeded with what the Companion knows.
- **The header line.** "Watching N threads, up to M notes a day".
- **The header menu** (the sliders button) has:
  - Open threads: each open loop with Mute or Unmute.
  - "Or ask: what are you tracking?" with an Ask button. It puts the question in the message box. Sent, it starts a fresh chat seeded with the open threads, interests, quiet topics and settings.
- **Settings > Companion** holds every setting:
  - The switch at the top, On or Paused. Paused pauses the three jobs (check, digest, discovery) and dims the fields, which keep their values. On resumes them; the next run is the next future slot, and a slot missed during the pause is skipped.
  - When it speaks: Active hours (whole hours), Morning digest (a time inside the active hours; outside them the digest follows the start of the window), Notes per day and Time between notes.
  - What it watches: a switch each for Open loops in your chats, GitHub, Hacker News, arXiv papers, Local news, Homelab alerts and World news. The next check skips a source that is off.
  - Interests (the x mutes one), Quiet topics and Topics other chats already cover, each with a box to add one.
  - About you: Your name and GitHub username.
- **The jobs are not yours to touch.** The three jobs carry `managed_by: companion` (and `managed_role`). The Scheduled page does not list them, the hub's job routes and the `cronjob` tool refuse them, and the Companion section is their only control. Hermes sets the marker when it first answers `companion.state`, so jobs made by hand as below are marked on their own.

Changing the hours moves the check and digest schedules at once. The hub reads and writes through `GET /api/companion/state` and `POST /api/companion/act`, `/reply`, `/fresh` and `/settings`, which call the gateway methods `companion.state`, `companion.act`, `companion.reply`, `companion.fresh` and `companion.settings`.

## Set up a new instance

You need a Talaria agent image from this release line, the hub, and the Hermes cron scheduler.

1. **The settings file.** The Companion keeps its state in `$HERMES_HOME/companion/` (`store.json`, `interests.json`, `feed.json`). Any key you leave out uses its default. Put the job ids and your choices in the `settings` object of `store.json`:

   ```json
   {
     "settings": {
       "timezone": "America/New_York",
       "active_start_hour": 8,
       "active_end_hour": 22,
       "daily_cap": 3,
       "check_job_id": "<check job id>",
       "digest_job_id": "<digest job id>",
       "user_name": "Alice",
       "github_user": "alice",
       "local_news": {"feeds": {"Example Daily": "https://news.example.com/rss"}, "places": ["springfield"]},
       "covered_topics": ["weather"],
       "digest_time": "07:30",
       "min_gap_hours": 2,
       "enabled": true,
       "sources": {"homelab": false, "wire": false, "local_news": false}
     }
   }
   ```

   `user_name` is how the prompts address you; without it they say "you". `covered_topics` lists topics another chat of yours already covers; the digest leaves them out. `github_user` and `local_news` have no defaults.

   `check_job_id` and `digest_job_id` are how the code finds its jobs to move their schedules and to tell digest notes from check notes.

2. **Wrapper scripts.** A cron job's script must live in `$HERMES_HOME/scripts/`. Make three small files, each running the matching command of `cron/scripts/companion.py`:

   ```python
   # $HERMES_HOME/scripts/companion-gate.py
   from cron.scripts.companion import main
   raise SystemExit(main(["gate"]))
   ```

   Do the same with `["discover"]` and `["digest"]`.

3. **Create the jobs.**

   | Job | Script | Settings |
   |---|---|---|
   | Discovery | `companion-discover.py` | `no_agent: true`, nightly. It prints nothing on success, so the run is silent. |
   | Check | `companion-gate.py` (pre-run) | Schedule from the active hours, `deliver: companion`, `approvals: strict`, `enabled_toolsets` with `companion`, a `budget`, `companion_prompt: check`. |
   | Digest | `companion-digest.py` (pre-run) | Daily, `deliver: companion`, `approvals: strict`, a `budget`, `companion_prompt: digest`. |

   `companion_prompt` names a prompt that ships with Hermes (`cron/companion_prompts/check.md` or `digest.md`). The job does not hold a copy: the text is read at each run, so every release updates it. Per-person wording comes from the settings (`user_name`, `covered_topics`), not from an edited copy. Set the field with the jobs API, for example `update_job("<id>", {"companion_prompt": "check"})` in the gateway container. To override a prompt on one instance, put your own file at `$HERMES_HOME/companion/prompts/check.md` (or `digest.md`); it is used only while that file exists. A job without `companion_prompt` runs its `prompt` field as before.

   A `budget` looks like `{"tokens": 60000, "seconds": 480, "tools": {"browser_navigate": 3}}`. `approvals` and `budget` are fields of the job itself.

4. **The GitHub token (optional).** Create a read-only token, store it in a Kubernetes Secret and mount that Secret as a file. The path must match `github_token_file`.

5. **Open the hub.** The Companion line shows up once the agent answers `companion.state`.

### A Kubernetes and Flux example for the token

The Talaria chart has no option for an extra mount on the agent. With Flux, add the mount to the agent's workload with a post renderer on the `HelmRelease`. The workload is `<release>-hermes` and its container is `gateway`. The names below are placeholders.

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: companion-github
  namespace: talaria
type: Opaque
stringData:
  github-token: "<read-only token>"   # keep it in SOPS or an external secret store, not in Git as plain text
---
apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata:
  name: talaria
  namespace: talaria
spec:
  # chart, interval and values as in your install
  postRenderers:
    - kustomize:
        patches:
          - target:
              kind: Deployment
              name: talaria-hermes
            patch: |
              - op: add
                path: /spec/template/spec/volumes/-
                value:
                  name: companion-github
                  secret:
                    secretName: companion-github
                    items:
                      - key: github-token
                        path: github-token
              - op: add
                path: /spec/template/spec/containers/0/volumeMounts/-
                value:
                  name: companion-github
                  mountPath: /var/run/secrets/companion
                  readOnly: true
```

Check that `containers/0` is `gateway` in your rendered manifest (`helm template` or `kubectl get deploy talaria-hermes -o yaml`); the patch adds the mount to the first container. The file then appears at `/var/run/secrets/companion/github-token`, the default `github_token_file`. A Secret mounted this way updates in the pod without a restart, but the agent reads it on each fetch only, so a new token takes effect at the next GitHub run (within 3 hours).

## Troubleshooting

| Symptom | Where to look |
|---|---|
| The check never sends | Open the check job's latest run file. A run that the gate skipped says so, with a `Reason:` line such as `outside active hours (08:00-22:00 America/New_York; it is 23:10)`, `daily cap reached (3 of 3 today)`, `last message too recent (sent 14:00, gap 2 h)` or `no open loop, interest or feed item to review (...)`. |
| A release did not change what the check or digest says | The job must have `companion_prompt` set; an old job holds a copy of the prompt in its `prompt` field instead. A file in `$HERMES_HOME/companion/prompts/` overrides the shipped prompt while it exists: rename it to use the shipped one again. |
| The digest never sends | Its run file has a `Reason:` line: `outside active hours`, or `digest <date>: nothing notable`. |
| It writes at the wrong hours | Check `timezone` and the hours with `show`, and the check job's schedule. A job whose id is missing from `check_job_id` or `digest_job_id` is not moved. A failed schedule rewrite is logged as "could not move the check/digest schedules". |
| A source is silent | Run `feed`: it prints the newest 30 items, the last run of each adapter and its last error. |
| GitHub shows no private repositories | The token file is missing or empty, so the adapter fell back to public data. |
| A topic you expected is missing | Run `show`. A topic that recurs in fewer than 2 weeks, or in one chat only, is a `task` and is not listed. |
| Notes leak a `[ref ...]` tag | Not expected: tags are stripped for the chat and for other targets. Report it with the run file. |

Where the outputs live:

- **State:** `$HERMES_HOME/companion/` holds `store.json` (settings, open loops, sends, notes, forwards, feedback, `last_discovery` with its token use), `interests.json` and `feed.json`. `store.lock` serializes the jobs.
- **Runs:** each job's runs are in the cron output directory, in a folder named by the job id, one Markdown file per run. The check and digest write the note text there too, which is how sends are recorded.
- **Commands:** the wrapper's `main` takes a command as its first argument (for example `main(["show"])`). The commands are `show` (the store summary), `feed`, `feedback <ref> <done|snooze|not_interested|reply|less_like_this|renew> [until]`, `forward-dry-run`, `forward on|off` and `forward-optout add|remove <chat>`.
