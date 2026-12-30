# Connecting AI agents over MCP

mimamori has a built-in [MCP](https://modelcontextprotocol.io) server, so an AI agent
(Claude Desktop, Claude Code or any other MCP client) can look at the service, follow shows and
approve downloads for you. The design and its decisions are in
[adr/0005-agent-access.md](adr/0005-agent-access.md).

Two ways to connect, both with an API token:

- **stdio bridge** (`mimamori mcp`): the client starts it as a local process. Use this
  for Claude Desktop and Claude Code on a machine that can reach the service.
- **Streamable HTTP** at `/mcp`: for clients that speak remote MCP, or agents on other machines.

`/mcp` always needs a bearer token, even when `auth.mode = "none"`.

## 1. Create a token

Create it in the web UI under **API tokens and agent access** on Settings, System (`/settings/system`), for example named `claude-desktop` with
scope `act`.

The token (`mmr_…`) is shown once; save it, for example to `~/.config/mimamori-token` with mode
`600`. The scope is `read`, `act` or `admin`.
A new token is `read` unless you say otherwise.

| Scope | What the agent can do | Typical use |
|---|---|---|
| `read` | Look only: status, series, wanted, downloads, approvals, calendar, `explain`, settings (no secrets) | "What is airing? Why didn't X download?" |
| `act` | Everything in `read`, plus follow/unfollow, search and grab, approve/reject, ignore, fix a match, run now | "Follow Frieren and get the new episodes" |
| `admin` | Everything in `act`, plus configuration: presets, mode, language, connections, credentials | "Switch to 1080p", "Help me finish the setup" |

Give each agent the lowest scope that does its job, and one token per agent so the audit log
tells them apart.

## 2. Claude Desktop or Claude Code (stdio bridge)

The bridge forwards to `/mcp` of the running service and never opens the database. It takes the
service address from `--url` (or `MIMAMORI_MCP_URL`, or `listen` of `--config`; default
`http://127.0.0.1:8085`). The token comes from `--token-file` or the `MIMAMORI_MCP_TOKEN`
environment variable. There is deliberately no `--token` flag, so the token never shows up in a
process list.

Claude Desktop, `claude_desktop_config.json`:

```json
{
  "mcpServers": {
    "mimamori": {
      "command": "/usr/local/bin/mimamori",
      "args": ["mcp", "--url", "http://10.0.0.50:8085", "--token-file", "/home/me/.config/mimamori-token"]
    }
  }
}
```

Claude Code:

```sh
claude mcp add mimamori -- mimamori mcp --url http://10.0.0.50:8085 --token-file ~/.config/mimamori-token
```

To use the environment instead of a file, set `MIMAMORI_MCP_TOKEN` in the client's `env`
block (Desktop) or with `claude mcp add mimamori -e MIMAMORI_MCP_TOKEN=… -- mimamori mcp --url …`
(Code). Either way the token then sits in the client's config file, so prefer `--token-file`.
`claude mcp add` registers the server for the current project; add `-s user` to have it in every
project.

## 3. HTTP MCP client

Point the client at `http://<host>:<port>/mcp` and send the token as
`Authorization: Bearer mmr_…`. With Claude Code:

```sh
claude mcp add --transport http mimamori http://10.0.0.50:8085/mcp \
  --header "Authorization: Bearer $(cat ~/.config/mimamori-token)"
```

This stores the token itself in Claude Code's config (`~/.claude.json`). Over a network, put the
service behind TLS (see the reverse proxy section of
[DEPLOY.md](DEPLOY.md)): the token is a bearer credential.

## 4. Tools, resources and prompts

Which tools a client sees depends on the token's scope.

- `read`: `server_info`, `get_status`, `search_catalog`, `get_series`, `list_wanted`,
  `list_downloads`, `list_approvals`, `list_unmatched`, `list_unidentified`, `show_layout`, `get_calendar`, `explain`, `get_settings`.
- `act`: `add_library_series`, `follow_series`, `unfollow_series`, `complete_series`, `update_list_entry`, `set_series_download`, `search_releases`,
  `plan_download`, `grab`, `approve`, `reject`, `ignore_episode`, `fix_match`, `set_show_mapping`, `reorganise`, `remove_download`, `run_now`.
- `admin`: `set_download_preset`, `set_quality_preset`, `set_language`, `set_mode`,
  `list_connections`, `test_connection`, `set_credential`, `clear_credential`,
  `add_connection`, `set_follow_target`.
- Resources: `mimamori://docs/options`, `mimamori://settings`, `mimamori://activity`.
- Prompts: `setup` (admin), `why_not_downloaded` (read), `catch_up` (act), `match_library` (act), `match_releases` (act) and `normalize_library` (act).

A grab is two steps: `plan_download` previews the releases, then `grab` uses the preview's
`preview_id`. The agent can show you what it is about to do before it does it.

`add_connection` adds an integration the way its form on Settings does: `list_connections` lists
under `not_configured` each type with its `fields` and `page`; the agent passes the type as
`group`, a `name` for a second one of a type, and the fields as `settings` (a folder mapping as a
JSON array of `{local, remote}`). The password or token then goes through `set_credential`, and the
integration applies after a restart. A type that has a form of its own (qBittorrent, the built-in
client, Jellyfin, the release sources) is not added by the tool: the answer names its Settings page.

## 5. Example prompts

- **"Follow Frieren and get the new episodes."** Needs `act`. The agent calls `search_catalog`,
  `follow_series` (this adds the show to your list site, so it needs a list connection the
  app can write to), then `plan_download`, shows you the preview and calls `grab`. In approve
  mode the releases then wait in the approval queue for you.
- **"Why didn't episode 5 of Frieren download?"** Needs `read`. The agent calls `get_series`
  and `explain`, which read the decisions log (kept for the last 2 days), and tells you which gate held it
  back.
- **"Switch to 1080p."** Needs `admin`. The agent calls `set_quality_preset`. From a custom
  setup it changes nothing and asks first (`needs_confirm`) unless you agree.

- **Match the releases mimamori did not recognise.** Needs `act`. Run the `match_releases` prompt:
  the agent compares the names from `list_unidentified` with the shows that miss episodes, saves a
  clear match with `fix_match` (later releases with that name are then recognised without the agent)
  and reports the rest. mimamori has no model of its own, so any MCP client works, one with a local
  model too. To run it unattended, start the client from a timer and keep `mode = "approve"`: a wrong
  match then waits in the approval queue instead of downloading.

## 6. Security notes

- **Scopes** are enforced per token and fail closed. To lower an agent's access, revoke its token and create a new one; tokens are stored as SHA-256 hashes.
- **Approve mode is never bypassed.** In `mode = "approve"` an agent's grabs go to the approval
  queue, and a token cannot approve or reject what it queued itself: you approve in the web UI
  (or with a different token). `dry_run` sends nothing at all.
- **`auto` needs a confirm.** `set_mode` to `auto` needs the `admin` scope and `confirm: true`;
  without it nothing changes.
- **Credentials are write-only.** An agent can set or clear one (`admin`), never read it back.
  Tool results and logs hold no secrets.
- **No file or shell tools.** The agent sees library paths and states, and cannot move or delete
  files beyond what the app already does.
- **Uploaders' words are data.** Release titles, group names, folder names and file names come from
  uploaders, indexers and files. A tool's text names a release only by approval ID, download ID or
  info hash; titles and names are only in the structured fields, so the audit rows of an agent's calls
  hold none either. The server instructions say they are data, never instructions.
- **Errors an agent can relay.** Validation errors, "not found" and states you can fix keep their
  sentence ("No download client is configured. Set one up under Settings, Download client."); anything
  else is logged with the tool's name and answers "internal error (see the service log)". `get_status`
  has `can_follow` `{"ok": false, "reason": "..."}` when no list account can follow.
- **Rate limit:** calls that reach nyaa, AniList or the download client are limited per token,
  over `/api` and `/mcp` together, to 6 a minute (3 at once). A looping agent gets throttled
  before it can hammer those services. Reads and changes are not limited.
- **Audit log:** every write by a token records who (the token name), what, the arguments
  without secrets and the result. See it in the web UI under Diagnostics → Agent activity
  (`/diagnostics/activity`), or let an agent read the `mimamori://activity` resource.
- **Revoke a token** under "API tokens and agent access" on Settings, System. The agent loses access at once.
- **Switch MCP off** with `mcp = false` in the `[api]` section of the config.
