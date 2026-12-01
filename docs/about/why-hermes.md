# Why Talaria builds on Hermes Agent

Talaria is a personal agent for a household. Its requirements were:

- **Code stays on the user's computer:** commands and file edits run on the computer where a chat started, not on remote copies.
- **One agent per person, on a server:** each person's chats, memory and skills live on a server, and each computer runs a thin client that does the work locally.
- **Any model:** a model served from a local GPU is required, along with Claude through an API key, and other providers later.
- **Memory and skills that follow you:** across computers, and across models and providers.
- **Delegation:** easy tasks go to smaller, cheaper models.
- **Every interface:** a code editor, a terminal, a web app, a phone and Telegram, with the same features in each where possible.
- **Moving a live chat:** for example from the editor to a phone browser, and back.
- **Nothing hidden:** reasoning, tool calls and all other model activity are shown live, everywhere. A view that hides activity or needs a refresh is not acceptable.
- **More than one person:** each with their own login, memory and skills, and the same capabilities.
- **One interface for everyone:** simple by default, with advanced controls out of the way.
- **One entry point:** a single address reaches every computer's chats.
- **The user's real browser:** an agent can use the user's own Firefox, including sites they're signed in to.
- **Self-hosted memory at full quality:** embeddings run on a CPU, so the GPU stays free for people.
- **People before background work:** on a shared local GPU, people's turns go first.
- **Isolated sandboxes:** commands from chats not bound to a computer run in a sandbox that can't read the server's secrets or data.
- **Updates without downtime:** running work survives a restart.
- **Nothing exposed publicly.**

The rule was to reuse existing software where it fits, and to write new software only where it doesn't fit.

Hermes Agent was the closest fit:

- **A server process:** it already runs as a long-lived gateway with Telegram built in.
- **Any model:** it works with any model provider, so local models and hosted ones sit side by side.
- **The basics built in:** it has skills, persistent memory, scheduled jobs and subagents.
- **Plugins:** a plugin system can add new places to run commands, new tools and new model providers without changing the core.
- **MIT licensed.**

Talaria added three parts on top:

- **A device plugin and a small client on each computer:** an agent's commands, file edits and browser actions run on the computer its chat is bound to, while the agent itself stays on the server. Reverse SSH was rejected because it needs a separate Hermes profile per computer, which splits sessions and memory.
- **A hub:** a web app and Telegram front end behind single sign-on. It gives each person their own login, and shows every chat with live tool calls and approvals, from any device.
- **A browser extension:** it lets an agent use the user's real browser, including sites the user is signed in to, with an approval step for anything risky.

What was rejected:

- **Pi:** a web interface would have had to be built from scratch.
- **hermes-workspace:** it held back the agent's activity and looked unresponsive while the agent was still working.
- **hermes-webui:** it showed activity live, but it was built for one user. Adding per-person login, Telegram sign-in and one view of every computer's chats would have meant bending it out of shape. A separate hub was the cleaner fit.
- **Writing a new agent:** a rewrite would have taken months.
- **Moving to another open-source agent:** that would have taken weeks, and none had a better fit.
- **The Claude Agent SDK:** it only runs Anthropic models.

## Why a fork instead of patches

At first, Talaria kept a small set of patches on a pinned Hermes release, applied at build time. That worked while the set was small. As Talaria grew, so did the set: compaction that keeps the user's rules and decisions, approvals with more choices than allow or deny, steering a running turn, restarts that carry running work across, and more. The set reached about 190 patches, and keeping it up became a job of its own:

- **Upgrades meant re-porting by hand:** a single upstream release changed code under most of the patches.
- **Patch numbers collided:** changes made in parallel claimed the same numbers.
- **The code was only readable as diffs:** each patch had to be read against a tree that was built first.

A fork keeps the same changes as ordinary commits on top of upstream. Taking a new upstream release becomes one rebase, which git can repeat with the conflict fixes it remembers. The code can be read and searched directly.

Each commit notes its origin, and commits that could be useful upstream are listed below so they can be offered back. Talaria-agent tracks upstream Hermes Agent and is not a separate project from it. It is a downstream with Talaria's changes on top.
