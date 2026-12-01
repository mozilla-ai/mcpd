# Project configuration

## Global Configuration

{% hint style="info" %}
**Precedence**

The order of precedence for these options is:  
`CLI flag > environment variable > default value`
{% endhint %}

## Config File Path

All commands support an optional parameter to specify the location of the `mcpd` config file.

You can provide this path in multiple ways:

- CLI flag: `--config-file <path>`
- Environment variable: `MCPD_CONFIG_FILE=<path>`
- Default: `.mcpd.toml` in the current working directory

---

## Sample Configuration File

```toml
[[servers]]
  name = "fetch"
  package = "uvx::mcp-server-fetch@2025.4.7"
  tools = ["fetch"]

[[servers]]
  name = "time"
  package = "uvx::mcp-server-time@2025.8.4"
  tools = ["get_current_time", "convert_time"]
```

---

## Server and Tool Names

A server's `name` is reported exactly as written here, and a tool's name exactly as the MCP server reports it. `mcpd` does not change the case of either, so `GET /api/v1/servers`, `GET /api/v1/servers/{name}/tools`, `GET /api/v1/health/servers` and `mcpd config tools list` all give you a name you can use as it stands.

A server name is matched without regard to case wherever you supply one. `/api/v1/servers/GitHub/tools` and `/api/v1/servers/github/tools` reach the same server, and so does `mcpd config tools set github`. Because of that, two servers whose names differ only by case would be one server, so `mcpd add` refuses a name another server already holds, and the daemon refuses to start with such a pair and names both declarations.

A configuration written by an earlier release may already hold such a pair. Every command still reads it. `mcpd remove` and the `mcpd config tools` commands refuse a name that matches both and name the two they matched, so name one of them exactly, and `mcpd remove myserver` then repairs the pair. The `mcpd config env`, `mcpd config args` and `mcpd config volumes` commands read the execution context rather than this file, and a name matching two of its keys selects one of them rather than being refused, so name a key exactly, as the runtime context file spells it, to choose between them.

A tool name is matched exactly, apart from surrounding whitespace, because the Model Context Protocol defines tool names as case-sensitive. A server may offer both `getCurrentTime` and `GETCURRENTTIME`, and they are two different tools. So `getCurrentTime` reaches the tool the server calls `getCurrentTime`, and `getcurrenttime` reaches nothing. The name you supply is the name sent upstream.

The `tools` allow list is matched the same way, so an entry written as `getcurrenttime` does not permit a tool the server reports as `getCurrentTime`. `mcpd config tools set` refuses a tool name that differs from the registry's own spelling, and records the name as the registry spells it.

An allow list written by `mcpd` 0.7.0 or earlier holds lowercased tool names. Where a server spells a tool with any uppercase letter, the entry permits nothing and needs the server's spelling. `mcpd config tools list myserver --all` reports the names the server offers, unchanged. Without `--all` the command reports the allow list you already hold, which is the lowercased spelling you are replacing.

Two commands make that change, because `mcpd config tools set` adds an entry and removes none:

```bash
mcpd config tools set myserver --tool getCurrentTime
mcpd config tools remove myserver getcurrenttime
```

---

## Log Level

Sets the logging level for `mcpd`.

You can configure it using:

- CLI flag: `--log-level=<level>`
- Environment variable: `MCPD_LOG_LEVEL=<level>`

Default:

```
INFO
```

---

## Log Path

Sets the log file path for `mcpd`.

Options:

- CLI flag: `--log-path=<path>`
- Environment variable: `MCPD_LOG_PATH=<path>`

{% hint style="warning" %}
**Setting Log Path**

Log entries will be discarded by default, unless a log path is configured. 
Output intended for the terminal is still emitted.
{% endhint %}

---

## Hot Reload

The `mcpd` daemon supports hot-reloading of MCP server configurations without requiring a full restart. This allows you to add, remove, or modify server configurations while keeping the daemon running.

Hot reload processes both:

- **Server configuration** (`--config-file`) e.g. `.mcpd.toml`
- **Execution context** (`--runtime-file`) e.g. `secrets.dev.toml`

### SIGHUP Signal

Send a `SIGHUP` signal to the running daemon process to trigger a configuration reload:

```bash
# Find the daemon process ID
ps aux | grep mcpd

# Send reload signal (replace PID with actual process ID)
kill -HUP <PID>
```

### Reload Behavior

During a hot reload, the daemon intelligently categorizes changes and responds accordingly:

| Change Type           | Action   | Description                                                                                                                                                       |
|-----------------------|----------|-------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| Unchanged servers     | Preserve | Servers with identical configurations keep their existing connections, tools, and health status                                                                   |
| Removed servers       | Stop     | Servers no longer in the config file are gracefully shut down                                                                                                     |
| New servers           | Start    | Newly added servers are initialized and connected                                                                                                                 |
| 'Tools-Only' changes  | Update   | When only the `tools` change, the daemon updates the allowed tools without restarting the server process                                                          |
| Configuration changes | Restart  | Servers with other configuration changes (package version, environment variables, arguments, execution context, etc.) are stopped and restarted with new settings |

### Example: 'Tools-Only' Update

Consider this server configuration:

```toml
[[servers]]
  name = "github"
  package = "uvx::modelcontextprotocol/github-server@1.2.3"
  tools = ["create_repository", "get_repository"]
```

If you modify only the tools list:

```toml
[[servers]]
  name = "github" 
  package = "uvx::modelcontextprotocol/github-server@1.2.3"
  tools = ["create_repository", "get_repository", "list_repositories"] # Additional tools
```

The daemon will:

1. Detect that only the `tools` array changed
2. Update the allowed tools list in-place
3. Keep the existing server process and connections intact
4. Log a message that tools for a server were updated (including the server name and list of tools)

### Example: Package Version Update

If you change the package version:

```toml
[[servers]]
  name = "github"
  package = "uvx::modelcontextprotocol/github-server@1.3.0"  # Version changed
  tools = ["create_repository", "get_repository", "list_repositories"]
```

The daemon will:

1. Detect configuration changes beyond just tools
2. Gracefully stop the existing server
3. Start a new server with the updated configuration
4. Log a message that the server is being restarted (including the server name)

### Execution Context and Environment Variables

{% hint style="warning" %}
**Environment Variable Visibility**

The `mcpd` process can only see environment variables that existed when it started.

If you export new environment variables in your shell after starting `mcpd`, you must restart the daemon for those variables to become available for shell expansion.
{% endhint %}

When the execution context file is reloaded, shell expansion of environment variables (`${VAR}` syntax) 
occurs using the environment available to the running `mcpd` process when it was started.

#### What Works During Hot Reload

Direct values are applied immediately:

```toml
[servers.jira]
  args = ["--confluence-token=test123", "--confluence-url=http://jira-test.mozilla.ai"]
[servers.mcp-discord.env]
  DISCORD_TOKEN = "qwerty123!1one"
```

Shell expansion of existing environment variables works:

```toml
[servers.myserver]
  args = ["--home=${HOME}", "--user=${USER}"]  # These expand to current values
[servers.myserver.env]
  CONFIG_PATH = "${HOME}/.config/myapp"  # Expands using mcpd's environment
```

#### What Requires an `mcpd` Restart

New environment variables added to the system after `mcpd` started won't be visible:

```toml
[servers.myserver]
  args = ["--token=${NEW_TOKEN}"]  # NEW_TOKEN added after mcpd started
[servers.myserver.env]
  API_KEY = "${NEWLY_EXPORTED_VAR}"  # Won't expand until mcpd restarts
```

### Limitations


Hot reload does **NOT** apply to:

- Daemon-level config settings (timeouts, CORS, etc.)
- New environment variables added to the system

Both require `mcpd` to be restarted for changes to take effect

### Error Handling

The reload process maintains strict consistency - any error causes the daemon to exit:

- **Configuration errors**: Invalid configuration files or loading failures cause the daemon to exit
- **Validation errors**: Invalid server configurations cause the daemon to exit  
- **No tools configured**: If a server configuration has no tools (empty tools list or manually removed from config), the daemon will exit with an error
- **Server operation failures**: Any failure to start, stop, or restart a server causes the daemon to exit

This ensures the daemon never runs in an inconsistent or partially-failed state, matching the behavior during initial startup where any server failure prevents the daemon from running.

{% hint style="warning" %}
**Reload Failures**

Unlike some systems that allow partial reloads, `mcpd` exits on any reload error to prevent inconsistent state. You'll need to fix the configuration and restart the daemon.
{% endhint %}

{% hint style="success" %}
**Diagnosing reload issues**

If a change did not take effect, or the daemon exited during reload, see [Troubleshooting](troubleshooting.md).
{% endhint %}

---

## Configuration Export

The `mcpd config export` command generates portable configuration files for deployment across different environments. It creates template variables using the naming pattern `MCPD__{SERVER_NAME}__{VARIABLE_NAME}`.

### Template Variable Generation

Environment variables and command-line arguments are both converted to template variables using the same naming scheme:

- Environment variable`DATABASE_URL` becomes `MCPD__{SERVER_NAME}__DATABASE_URL`  
- Command-line argument `--database-url` becomes `MCPD__{SERVER_NAME}__DATABASE_URL`

### Variable Name Collisions

{% hint style="danger" %}
**Naming Collisions**

If a server has both an environment variable and a command-line argument that normalize to the same name (e.g., `DATABASE_URL` and `--database-url`), they will generate the same template variable name.
{% endhint %}
    
In most cases, this is intentional, the same configuration value is being used in different ways. The collision results in a single template variable that can be used for both the environment variable and command-line argument.
    
#### Example Collision

```toml
[[servers]]
name = "example"
required_env = ["DATABASE_URL"]
required_args = ["--database-url"]
```
    
Both will use the template variable `MCPD__EXAMPLE__DATABASE_URL` in the generated files.
