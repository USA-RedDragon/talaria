# Skills

A skill is a set of instructions the agent loads when a task needs it: a `SKILL.md` file with a name and a one-line description at the top, and optional supporting files. These can sit beside `SKILL.md` or in folders such as `references/`, `templates/`, `scripts/` and `assets/`. The agent sees the name and description of every skill that is on, and reads the rest only when it uses the skill.

Skills live in **Settings, Skills and tools, Skills**. Only the agent admins of a backend (`agent.admins`, or the hub's admins when that is empty) see this page, since a skill changes what the agent does in every chat on that backend.

## The list

Skills are in groups: **Global** (every chat) and one group per project (only chats bound to that project's repository; see [Memory](https://github.com/USA-RedDragon/talaria/blob/main/docs/deploy/memory.md)). Each row shows the skill's name, its description and where it came from:

| Origin | Meaning | Delete |
| ------ | ------- | ------ |
| Came with Talaria | Bundled with the agent | No, only turn it off |
| Added from the catalog | Installed from a skill registry | Yes |
| Made by the agent | Written by the agent, or by you in the hub | Yes |
| Imported from *file or person* | Installed from a file, or accepted from someone on this hub | Yes |
| From a shared folder | Mounted from `skills.external_dirs` | No, and it cannot be edited here |

The switch turns a skill on or off; off means the agent does not see it. Tap a row to open the skill.

## A skill's page

Each row in the list shows the description, the origin and, in plain words, when the skill last changed ("changed 3 days ago"; hover for the full date). The page shows the description, the origin, the scope (Global or the project), when a file of the skill last changed, how often the agent used it, its category and its path. Below that are the linked files, grouped by folder; files in `scripts/`, executable files and files that start with `#!` carry a **script** tag. Tap a file to read it. Everything shows read-only, with Markdown rendered and code highlighted.

- **Copy SKILL.md** copies the text of the open file.
- **Export** downloads the skill as a `.zip` (a folder with `SKILL.md` and its files) or as a single `.skill.md` file, with each linked file embedded as a block after the instructions. Where the skill came from is not part of the file.
- **Share with a user** sends a copy to someone else on this hub (see [Sharing](#sharing)).
- **Edit** opens the editor with the skill's text.
- **Delete** asks first, then removes the skill's folder. Open chats lose it from their next message. Bundled skills and skills from a shared folder have no Delete; project skills use their own delete from the project's page.

## Adding a skill

**Add a skill** has three tabs:

- **Write it** (the default). Name, scope (Global, or a project), description and the `SKILL.md` text. A check runs as you type, without saving anything: the front matter is there and parses, the name is lowercase with hyphens and not taken in that scope, the description is set and fits the skill index, there is text after the front matter, and the file is not too long. **Save skill** writes it through the same path the agent uses, including its security scan.
- **Describe it.** Say what the skill should do, and the agent's helper model writes a `SKILL.md`. It opens in the editor marked "Written by the agent. Review before saving."; nothing is installed until you press **Save skill**.
- **Find in a registry.** Search the skill catalog, check a result (a preview and the install scan), then add it.

## Importing

**Import** accepts a `SKILL.md`, a `.skill.md` export or a ZIP of one skill. The upload limit is <!-- docgen:const pkg=internal/agentcfg name=MaxSkillUpload print=raw code=false -->10485760<!-- /docgen:const --> bytes.

Put `SKILL.md` at the root of the ZIP or inside a single enclosing folder. Its front matter must include a valid name and a nonempty description. Include only files you want to install: the agent keeps files such as `README.md`, `OTHER.md` and `.env.example` even if the instructions never mention them. It skips `.git/`, `.svn/`, `.hg/`, `.DS_Store`, `__MACOSX/`, `__pycache__/` and `.pyc` files.

The agent copies the contents of relative ZIP links to files inside the skill. For example, `SKILL.md` can point to `GUIDE.md`. Absolute paths, paths that escape the skill, broken links and link cycles are refused. Keep the bundle within 200 files and 50 MiB unpacked, including copies made from links.

The agent unpacks the skill in quarantine and runs the same security scan as a catalog install. The preview shows the name, the description, every file, each script with its text (**Read**), and the scan's result. Nothing in the file runs, and nothing is installed until you press **Install**. A skill the scan blocks cannot be installed. An imported skill shows as **Imported from** *the file name*.

## Sharing

**Share with a user** lists every other person on this hub who can install a skill on an agent: with `agent.admins` empty, anyone who uses a backend (each person's own agent); with `agent.admins` set, the people it names. Pick one and add a note if you like. The hub keeps a copy of the skill (as a `.zip`) for them and sends them a notification, "A skill was shared with you", by Telegram or Web Push as their notification settings allow. They do not need to be online.

The dialog lists each file it sends once, and shows the script warning only when the skill has scripts. A skill goes into the agent of the person who accepts it, never the sender's. Agent admins see the share at the top of their Skills list; anyone else on the hub gets a **Skills** tab in Settings that holds only what was shared with them (they cannot change anything else of the agent). The recipient sees with the sender, the note, the files and the script warning. **Preview** runs the same scan and preview as an import on their own agent; **Accept and install** installs it, off, as **Imported from** *the sender*; **Decline** drops it. Nothing is installed without Accept, and nothing else of the sender's (chats, memory, other skills) is shared. A person can have up to <!-- docgen:const pkg=internal/store name=MaxPendingSkillShares code=false -->50<!-- /docgen:const --> shares waiting, and a note is at most <!-- docgen:const pkg=internal/web name=maxShareNote code=false -->500<!-- /docgen:const --> characters. Removing an account removes the shares it sent and received. Only global skills can be shared.

## API

The page uses these hub routes (see [API overview](api.md) for logins and the CSRF token). Every route under `/api/agent/{backend}/` is for the backend's agent admins; the `/api/skill-shares` routes are for anyone who can install on the backend they name (`skill_share_backends` in `/api/me`).

| Route | Does |
| ----- | ---- |
| `GET /api/agent/{backend}/skills` | The list, with origin, source, use count, path and last change |
| `GET /api/agent/{backend}/skills/{name}` | One skill: its `SKILL.md`, linked files and facts (`?project=` for a project skill) |
| `GET /api/agent/{backend}/skills/{name}/file?path=` | One linked file |
| `POST /api/agent/{backend}/skills/validate` | The checks of the editor; never writes |
| `POST /api/agent/{backend}/skills` | Create |
| `PUT /api/agent/{backend}/skills/{name}/content` | Save an edit |
| `DELETE /api/agent/{backend}/skills/{name}` | Delete (catalog, agent-made and imported skills) |
| `GET /api/agent/{backend}/skills/{name}/export?format=zip` or `skill.md` | Download |
| `POST /api/agent/{backend}/skills/import/preview?filename=` | Upload a file (the raw bytes) for a preview |
| `POST /api/agent/{backend}/skills/import/install`, `.../import/discard` | Install or drop a preview |
| `POST /api/agent/{backend}/skills/draft` | Describe it |
| `POST /api/agent/{backend}/skills/{name}/share` | Share with a user |
| `GET /api/skill-shares/recipients` | Who you can share with |
| `GET /api/skill-shares` | Shares waiting for you |
| `POST /api/skill-shares/{id}/preview`, `accept`, `decline` | Review a share |

The agent side of these routes is in talaria-agent's `hermes_cli/web_routers/skills.py`.