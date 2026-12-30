# TrustGuard for Claude Code

AI firewall for [Claude Code](https://code.claude.com) via **lifecycle hooks**.

**TrustGate MCP Gateway** is **not** part of this plugin. It must stay **always
on for the whole Claude org and every product** (claude.ai, Desktop, Cowork,
Claude Code) via **Organization → Connectors**. See
**[docs/enterprise.md](./docs/enterprise.md)**.

Same model as the [Cursor](https://github.com/NeuralTrust/trustguard-cursor-plugin)
and [Codex](https://github.com/NeuralTrust/trustguard-codex-plugin) plugins for
hooks: local binary → TrustGuard `POST /v1/evaluate`.

> **Claude Enterprise Inference Hooks** (`/v1/evaluate/claude`) are a separate
> path. This plugin is for teams **without** org-level Inference Hooks (or in
> addition to them, with `source.application=claude-code-plugin` gates).

## MCP connection metadata

For remote MCP calls, the hook sends the connection name and, when available,
a sanitized URL to TrustGuard. It removes credentials, queries and fragments,
lowercases the hostname, redacts sensitive path segments and limits the
result to 500 bytes. URLs from environment variables and the claude.ai
connector cache also pass stricter path checks. If these checks withhold the URL, the hook
sends only the connection name. A literal configured route that cannot be
redacted safely sends `server_transport: "remote"` without a URL. Local
stdio connections keep their transport label. These checks leave the MCP
connection unchanged.

## TrustGuard compatibility

Matching redacted catalog paths requires the first TrustGuard release with
redacted path support or later. TrustGuard v1.13.1 and earlier predate this
support. For self-hosted deployments, upgrade TrustGuard or its Helm chart
before enabling this plugin update. Check the plugin release notes for the
minimum compatible server and chart versions.

## Org-wide install (managed) — primary path

| Piece | Surfaces | How |
| --- | --- | --- |
| **TrustGate MCP** | **All** Claude products | Owner → **Organization settings → Connectors** |
| **Plugin** | Claude Code only (hooks) | Managed settings: enable `trustguard@neuraltrust` |
| **Collector + binary** | Claude Code hooks only | Kandji [`mdm/kandji/`](./mdm/kandji/), or claude.ai alone ([below](#org-wide-from-claudeai-only-no-mdm)) |

### 1. TrustGate for the Claude org (all products) — required

Owner:

1. **Organization settings → Connectors → Add → Custom → Web**
2. URL = TrustGate Connect MCP endpoint `https://HOST/CONSUMER-SLUG/mcp`
3. Members: **Customize → Connectors → Connect** (OAuth once per user)

Same URL everywhere. No `tgk_…` on the connector. Do **not** configure MCP
inside this plugin.

### 2. Claude Code plugin (hooks only)

Server-managed or file
`/Library/Application Support/ClaudeCode/managed-settings.json`:

```json
{
  "extraKnownMarketplaces": {
    "neuraltrust": {
      "source": {
        "source": "github",
        "repo": "NeuralTrust/trustguard-claude-code-plugin"
      },
      "autoUpdate": true
    }
  },
  "enabledPlugins": {
    "trustguard@neuraltrust": true
  }
}
```

Template: [`mdm/claude/managed-settings.json`](./mdm/claude/managed-settings.json).
No `pluginConfigs`.

### 3. Collector key + binary (Kandji)

```bash
# mdm/kandji/README.md — installs:
#   /Library/Application Support/TrustGuard/claude-code.json   (tgk_… locked)
#   /Library/Application Support/TrustGuard/bin/trustguard-claude-code
```

Create a **Claude Code / IDE** collector (`tgk_…`). Not Inference Hook `whsec_…`.

### 4. Verify (pilot)

- Any Claude product: Connectors → TrustGate connected + tools (org connector)
- Claude Code: `/status` managed; `claude plugin list` → trustguard; hooks fire
- Claude Code `/mcp`: TrustGate listed as **org** connector — **not**
  “Provided by the Trustguard plugin”

```bash
echo '{"hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":"echo hi"},"session_id":"pilot"}' \
  | trustguard-claude-code hook
# TrustGuard: source.application=claude-code-plugin
```

## Org-wide from claude.ai only (no MDM)

For Claude Code, an Owner of a Team or Enterprise organization can deploy the
plugin, the binary and the key from claude.ai alone, without Kandji or a file
on each computer.

1. In TrustGuard, create a **Claude Code / IDE** collector and copy its
   `tgk_…` key and the TrustGuard data URL.
2. In claude.ai, open **Organization settings → Claude Code → Managed
   settings** and paste:

```json
{
  "extraKnownMarketplaces": {
    "neuraltrust": {
      "source": {
        "source": "github",
        "repo": "NeuralTrust/trustguard-claude-code-plugin"
      },
      "autoUpdate": true
    }
  },
  "enabledPlugins": {
    "trustguard@neuraltrust": true
  },
  "env": {
    "TRUSTGUARD_API_KEY": "tgk_…",
    "TRUSTGUARD_DATA_URL": "https://…"
  }
}
```

What happens:

- Claude Code fetches these settings when a member signs in with the
  organization's claude.ai account, and again every hour. Members cannot turn
  the plugin off or change the values. From Claude Code v2.1.315 it applies
  them without asking each member to approve the `env` values.
- At the session's start the hook downloads the pinned binary from this
  repository's releases into `~/.trustguard/bin` and checks its SHA-256 before
  the first prompt, so the first prompt is evaluated. github.com must be
  reachable.
- The key and the URL reach the hook as environment variables.
- Where the TrustSensor agent runs, the hook still asks its broker first, and
  the event keeps the device's identity. The key serves only where no broker
  answers. Claude Code applies these settings instead of the managed-settings
  file the agent writes (the first managed source wins); both install the same
  plugin.

| Surface | Covered |
| --- | --- |
| Claude Code in a terminal or IDE | Yes |
| Code tab of Claude Desktop | Yes |
| Claude Code on the web (cloud sessions) | Yes, marked `attributes.claude_code.remote` |
| Cowork, Chat, Claude in Slack | No: these do not read Claude Code's managed settings |

Limits:

- Members signed in with another account, an API key, Bedrock, Vertex or
  Foundry, or with `ANTHROPIC_BASE_URL` set, do not receive these settings,
  and so run without the plugin. Only a device policy closes this
  (`forceLoginOrgUUID` through MDM); claude.ai cannot set it.
- Members can read the key in their Claude Code environment, as they can read
  it in the Kandji file.
- A managed TrustGuard file on the computer
  (`/Library/Application Support/TrustGuard/claude-code.json`) that carries a
  key wins over the `env` values.

## Credentials map

| Secret | Where |
| --- | --- |
| TrustGate MCP URL | Org **Connectors** only (all Claude products) |
| TrustGuard collector `tgk_…` | Kandji / `~/.trustguard/claude-code.json` / `env` in claude.ai managed settings ([above](#org-wide-from-claudeai-only-no-mdm)) — **not** Connectors. Not needed where the TrustSensor agent's broker serves the hook |

## TrustSensor broker (devices with the endpoint agent)

Where the TrustSensor endpoint agent runs, the hook evaluates through its
local broker (`/var/run/trustsensor/broker.sock` on macOS,
`/run/trustsensor/broker.sock` on Linux, `\\.\pipe\TrustSensor.Broker` on
Windows) before anything else. The agent authenticates the device to
TrustGuard with a token TrustLens issues, and states who ran the hook (the
MDM email of the OS account), so the device needs no `tgk_…` key. The broker
evaluates in the team's Claude Code integration, the one a `tgk_…` key
would belong to.

| The broker | The hook |
| --- | --- |
| Serves the hook | Uses TrustGuard's answer; a TrustGuard error applies `fail_mode` |
| Is absent, or answers `not_configured` | Evaluates with `api_key` as before; without one, allows |
| Answers `unavailable` | Applies `fail_mode` (it does not fall back to the key) |

The hook uses the socket only if root owns it and its directory; on Windows,
only a pipe the system owns. `"broker": "off"` (or `TRUSTGUARD_BROKER=off`)
always uses the key. A `broker` setting in the managed file locks it, as
`api_key` does. Agent side: TrustSensor `docs/broker.md`.

## Dogfood / single machine (not org)

```bash
make install-local
claude plugin marketplace add NeuralTrust/trustguard-claude-code-plugin
claude plugin install trustguard@neuraltrust
# TrustGate: add the same remote MCP under your user/org Connectors
```

Or `claude --plugin-dir ./trustguard` from a clone.

## Event → evaluation mapping

| Claude Code event | Protocol | Direction | On block | On ask |
| --- | --- | --- | --- | --- |
| `UserPromptSubmit` | `llm` | input | `decision: "block"` | continues with a warning (no confirmation UI) |
| `PreToolUse` (any tool, `Bash` included) | `mcp` tools/call | input | `permissionDecision: "deny"` | `permissionDecision: "ask"` |
| `PostToolUse` | `mcp` result | output | `decision: "block"` + untrusted guidance | allowed — must not re-challenge an approved tool |
| `PostToolUseFailure` (the tool failed) | `mcp` result with `isError: true` | output | untrusted guidance as `additionalContext`: the model still sees the error | allowed, as in `PostToolUse` |

Turning `PostToolUse` off in `events` also turns `PostToolUseFailure` off, unless
`events` sets it. TrustGuard gets no result for a call that a hook, a permission
or the user stopped, or whose arguments Claude Code rejected.

`PostToolUseFailure` needs Claude Code 2.0.56 or later. It is declared in its own
file, `hooks/tool-failure.json`: an older version rejects any hooks file that names
an event it does not know, so in `hooks/hooks.json` it would turn off every hook.

### Mask (`transform`) verdicts

The original text of a mask is never forwarded where the hook can prevent it. `transform_action` is accepted in config files and ignored for masks.

| Event | Mask |
| --- | --- |
| `UserPromptSubmit` | denied (`decision: "block"`): Claude Code cannot rewrite a prompt |
| `PreToolUse` | MCP and file tools: masked input applied through `updatedInput`; shell commands (`Bash`, `PowerShell`): denied, because mask tokens are shell globs. Denied too if `transformed_payload` is missing or has no non-empty arguments object |
| `PostToolUse` | masked text applied through `updatedToolOutput` for string and shell results. When the output cannot be rewritten (shape not rewritable, payload missing or invalid), the model still sees the original output and it is only flagged untrusted (`decision: "block"` + untrusted guidance; the tool already ran) |
| `PostToolUseFailure` | cannot be rewritten: the model still sees the error, with untrusted guidance as `additionalContext` |

In auto mode, Claude Code can still deny a call whose input was rewritten.

Stamps: `collector.type=ide`, `source.application=claude-code-plugin`,
`attributes.user.email` is the account email from `~/.claude.json`
(`oauthAccount.emailAddress`). `attributes.claude_code` carries the event's
metadata (`permission_mode`, and `agent_id` and `agent_type` in a subagent)
plus `plugin_version` and, when `CI` is true, `ci: "true"`. `consumer_id` is
only sent when set via `TRUSTGUARD_CONSUMER_ID` or `consumer_id` in config;
otherwise it is omitted.

When TrustGuard answers `block`, the hook says
`TrustGuard blocked this action: <reason>`. When it answers `ask` for a prompt or a
tool call, the hook says `TrustGuard needs your approval: <reason>`, unless the
call needs verified tool consent, which opens the consent page instead. The reason
is `evidence.public_reason` of the first finding with that action that has one, skipping
controls that did not run (`not_executed`), kept to one printable line of at most
1 KiB. Without one, a block says `TrustGuard blocked this action` and an ask says
`A TrustGuard policy needs your approval to continue.` A TrustGuard that does not send
that field yet gets these two texts. When only a tool's result is blocked, the hook says
`TrustGuard blocked this tool result` and that the call was already made.

In Monitor (`report`) the model is told nothing: the person sees a warning on a
flagged prompt (`report_notice: false` turns it off) and nothing on a tool call.

When the block of a tool call carries `stop_agent: true` (the model ignored earlier
blocks of the same call), the hook also answers `continue: false` with the same
message as `stopReason`, and Claude Code ends the turn. In a subagent it ends only
the subagent: its parent goes on. The reason shown is then the one of the
`runaway_execution` finding, if it has one. On other events the hook ignores
`stop_agent`: on a prompt or a successful tool result `continue: false` makes Claude
Code drop the block, and on `PostToolUseFailure` Claude Code ignores it.

## Layout

| Path | Role |
| --- | --- |
| `trustguard/` | Plugin (manifest, hooks, skill) — **hooks only** |
| `.claude-plugin/marketplace.json` | Marketplace catalog (`neuraltrust`) |
| `cli/` | `trustguard-claude-code` binary |
| `mdm/claude/` | Org Claude managed-settings template (plugin enable) |
| `mdm/kandji/` | macOS MDM: binary + collector (+ optional Claude settings) |

```bash
make build && make test && make install-local
```

## Branching strategy

Create your branch from `main` and open your pull request against `main`.
Do not branch from `dev` or target it with a pull request.

The [Dev release workflow](.github/workflows/dev-release.yml) builds the
pilot plugin from `main` and replaces `dev` with the published build's commit.
Changes made only on `dev` are lost on the next update.

## Releases (automated)

Same model as the Cursor plugin. On every push to `main`, the **Release**
workflow:

| State on `main` | Action |
| --- | --- |
| Version in `plugin.json` **not** tagged yet | Rebuild, verify pinned SHA-256, tag `vX.Y.Z`, upload `dist/*` |
| Version already released | Bump patch, pin new checksums, push `release/vX.Y.Z` (open the PR from the run summary) |

Merging that release PR publishes. Manual: **Actions → Release → Run workflow**.

```bash
make release-plan   # mode=publish|prepare + version
make dist VERSION=0.1.13
python3 scripts/release.py verify 0.1.13
```

Kandji / bootstrap downloads:
`https://github.com/NeuralTrust/trustguard-claude-code-plugin/releases/download/vX.Y.Z/…`

## License

Apache-2.0 — see [`LICENSE`](./LICENSE).
