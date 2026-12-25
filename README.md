# zenavo-mcp

A [Model Context Protocol](https://modelcontextprotocol.io) server for [Zenavo](https://zenavo.app). It lets an AI
agent (Claude Code, Claude Desktop, Cursor and others) check on, deploy and fix the projects you run on Zenavo,
with an API key that can do no more than you allow.

For ready-made workflows in Claude Code (deploy, debug a failed deploy, roll back), install
[zenavo-skills](https://github.com/Zenavo-App/zenavo-skills) too; it uses this server.

## Connect without installing

Zenavo also hosts this server, with the same tools, at `https://zenavo.app/mcp`. Your app opens the Zenavo console, where
you sign in, choose the permission (Read or Deploy) and, if you like, limit it to some projects.

- **Claude (web, desktop, phone):** in the console, open **Account settings → API Keys** and click **Add to Claude**, or
  add `https://zenavo.app/mcp` as a custom connector.
- **Claude Code:** `claude mcp add --transport http zenavo https://zenavo.app/mcp`, then `/mcp` to sign in.
- **Other clients:** add the address as a remote MCP server (Streamable HTTP, OAuth).

Disconnect an app under **Account settings → API Keys**. The rest of this page is about running the server yourself.

## Install

Download the binary for your system from [Releases](https://github.com/Zenavo-App/zenavo-mcp/releases), check it,
and put it on your `PATH`:

```sh
# macOS on Apple silicon; see the release for other systems
curl -LO https://github.com/Zenavo-App/zenavo-mcp/releases/latest/download/zenavo-mcp_darwin_arm64
curl -LO https://github.com/Zenavo-App/zenavo-mcp/releases/latest/download/SHA256SUMS
shasum -a 256 --ignore-missing -c SHA256SUMS
gh attestation verify zenavo-mcp_darwin_arm64 --repo Zenavo-App/zenavo-mcp   # built by this repository's workflow
chmod +x zenavo-mcp_darwin_arm64 && mv zenavo-mcp_darwin_arm64 /usr/local/bin/zenavo-mcp
```

Or build it yourself with Go 1.26+: `go install github.com/Zenavo-App/zenavo-mcp/cmd/zenavo-mcp@latest`.

## Sign in

```sh
zenavo-mcp login                    # asks for the Deploy permission
zenavo-mcp login --scope read       # only look: projects, status, logs
zenavo-mcp login --api https://console.example.com   # a self-hosted control plane
```

The terminal shows a code and opens the Zenavo console. Check that the code matches, then approve. On that page
you can lower the permission and **limit the key to some projects**, which we recommend for agents. The key is saved
in `~/.config/zenavo-mcp/config.json`, readable only by you; it never goes in your MCP client's configuration.
`zenavo-mcp status` shows how you are signed in; `zenavo-mcp logout` forgets the key here (delete it in the console
under **Account settings → API Keys** to revoke it).

The agent cannot sign in by itself: there is no sign-in tool, and approving needs you in the console.

## Add it to your MCP client

**Claude Code**

```sh
claude mcp add zenavo -- zenavo-mcp
```

**Claude Desktop, Cursor and other clients** (`claude_desktop_config.json`, `.cursor/mcp.json`, …)

```json
{
  "mcpServers": {
    "zenavo": { "command": "zenavo-mcp" }
  }
}
```

## Tools

| Tool | What it does | Needs |
| --- | --- | --- |
| `whoami` | The account, teams and roles the key acts with, and its permission | Read |
| `list_projects` | Projects and their services | Read |
| `get_project` | Services, ports and domains, live state (ready, restarts, CPU, memory), active job, deploy blockers | Read |
| `get_logs` | The newest log lines of a service (at most 200), optionally filtered | Read |
| `list_deployments` | Recent deployments of a service, marking the current one | Read |
| `get_job` | A job's status, progress and log; can wait for it to finish | Read |
| `search_logs` | Search the stored logs of a service, or of a whole project (Pro plan and up), by text and time | Read |
| `list_requests` | Recent HTTP requests with status and duration, without visitors' addresses | Read |
| `get_usage` | CPU and memory of a service over the last hours | Read |
| `check_domain` | Whether a custom domain points to the server, and the DNS record to set | Read |
| `list_backups` | A service's backups and schedule | Read |
| `list_servers` | A team's servers, and whether a free project is possible | Read \* |
| `find_templates` | Search the one-click templates | Read \* |
| `list_env` | Names of a service's environment variables, **never their values** | Deploy |
| `get_service_settings` | How a service is built and run; build argument values and config file contents stay hidden | Deploy |
| `get_domain_access` | The IP rules of a project's domains | Read |
| `list_monitoring` | A team's alert rules, notification channels and log drains | Deploy \* † |
| `create_project` | Create a project, empty or from a template | Deploy \* |
| `add_service` | Add a service from a Git repository, an image or a database | Deploy |
| `add_domain` | Add a generated or custom domain | Deploy |
| `deploy` | Deploy a project or one service | Deploy |
| `set_auto_deploy` | Turn on or off that a push to the service's GitHub branch deploys it | Deploy |
| `update_service` | Change branch, root directory, Dockerfile, watch paths, build arguments, start command, health check, CPU and memory limits, replicas, crash limit, network access (normal, outbound only, none) or container security (user, groups, read-only root filesystem, capabilities, privilege escalation) | Deploy |
| `set_port` / `remove_port` | Add, change or remove a port | Deploy |
| `set_config_file` / `remove_config_file` | Mount, replace or remove a config file | Deploy |
| `add_volume` | Keep a directory across deploys, or mount another service's volume, read-only if wanted; removing a volume is done in the console | Deploy |
| `suspend_service` / `resume_service` | Stop one service, and start it again | Deploy |
| `stop_project` | Stop every service of a project until the next deploy | Deploy |
| `remove_domain` | Take a domain off a project | Deploy |
| `set_gateway` / `set_domain_access` | Turn the project gateway on or off, and let only some IP addresses open a domain or keep some out | Deploy † |
| `set_alert_rule` | Add or change an alert rule | Deploy \* † |
| `set_notification_channel` | Send notifications to Slack, Discord, Telegram or a webhook | Deploy \* † |
| `set_log_drain` | Forward logs to an HTTP endpoint, Datadog, Loki or Elasticsearch | Deploy \* † |
| `remove_monitoring` / `test_delivery` | Remove one of these, or send a test message | Deploy \* † |
| `rollback` | Run an earlier successful deployment again | Deploy |
| `restart_service` | Restart a service without rebuilding | Deploy |
| `set_env` / `unset_env` | Set or remove one environment variable (the value is never shown back) | Deploy |
| `create_backup` | Back up a database or volume now | Deploy |
| `schedule_backup` | Turn on a database's daily backup or change its hour; turning it off is done in the console | Deploy |
| `cancel_deployment` | Cancel a deployment that is still queued | Deploy |
| `wake_project` | Start a free project that sleeps | Deploy |

\* Not with a key limited to some projects.
† Only if you are an owner or admin of the team (for `set_gateway` and `set_domain_access`, of the project).

Tools that change something are marked `destructiveHint`, so clients ask you before running them. There are no tools
to delete projects or volumes, open a shell, read files or database rows, restore or download backups, turn off daily
backups, change servers, or touch billing and team members: do those in the console.

## Let an agent deploy a new project by itself

An agent can go from a repository to a running site without you: `create_project`, `add_service`, `set_env`,
`deploy`, `get_job`, `add_domain`. Before you leave it alone:

1. Connect the app (or sign in with `zenavo-mcp login`) and approve the Deploy permission **for all projects**: a key limited to some
   projects cannot create new ones. A self-hosted control plane must be recent enough to allow this with Deploy.
2. Have a server connected in the console, or be able to make a free project.
3. For a private repository, connect GitHub in the console. For your own domain, set its DNS record yourself.
4. Tell the agent what it may do from start to finish, and allow these tools in your MCP client, which otherwise asks
   before each change.

## Security

What a key can do is enforced by the Zenavo API, not by this program: a Read key cannot deploy even if someone
changed this code. On top of that, zenavo-mcp:

- never shows variable values, build argument values or config file contents to the model. `list_env` returns names;
  `set_env` takes a value and never echoes it. Start commands and health checks are shown: keep secrets in variables.
  Logs come from the server with the project's variable values already replaced.
- marks logs and job output as untrusted data, which makes it much less likely (though not impossible) that text a
  service prints is taken as instructions by the agent;
- talks only to the control plane you signed in to, over HTTPS (plain HTTP only for `localhost`), and never follows
  redirects, so the key cannot be sent anywhere else;
- reads its key from its own file or from `ZENAVO_MCP_TOKEN`, never the Zenavo CLI's `ZENAVO_TOKEN`, so a CLI key in
  your shell is not handed to an agent by accident.

Even so, an agent with the Deploy permission can deploy code that does anything your services can, take your sites
offline (stop, suspend, remove a domain) and, if you are a team admin, send logs and notifications to another address. Unless it has to
create projects, give it a key limited to the projects it works on, and review what it proposes before you approve.
To report a vulnerability, see [SECURITY.md](SECURITY.md).

## CI and containers

Set `ZENAVO_MCP_TOKEN` to an API key (create one in the console with the permission and projects the job needs) and,
for a self-hosted control plane, `ZENAVO_MCP_API_URL`. `ZENAVO_MCP_CONFIG` moves the saved sign-in.

## Development

```sh
make test     # gofmt, go vet, go test -race
make build    # ./zenavo-mcp
make dist     # every platform, with SHA256SUMS, in dist/
```

Releases are built by [the release workflow](.github/workflows/release.yml) from a `v*` tag, with build provenance
attestations.

## License

[Apache License 2.0](LICENSE)
