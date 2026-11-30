# Writing a Plugin

[Plugin Configuration](plugin-configuration.md) covers how to declare a plugin in `.mcpd.toml`.
This page covers how to build one.

A plugin is a standalone executable that `mcpd` launches as a child process and communicates with
over gRPC on a Unix socket. It is not a shared library and it is not loaded into the daemon, so it
can be written in any language with gRPC support.

---

## Protocol and SDKs

The canonical protocol definition is [`mcpd-proto`](https://github.com/mozilla-ai/mcpd-proto)
(`plugins/v1/plugin.proto`, package `mozilla.mcpd.plugins.v1`). Everything below is generated from
or implements that service.

An SDK for Go, Python, Rust, or .NET wraps the generated stubs and the startup handshake described
below, so a plugin only implements the behavior you are adding. [SDKs](sdks.md) lists them with
install commands, along with community SDKs.

For background, see
[mcpd plugins: extend your agent infrastructure without touching your code](https://blog.mozilla.ai/mcpd-plugins-extend-your-agent-infrastructure-without-touching-your-code/).

---

## Startup Handshake

`mcpd` owns the process lifecycle. It executes the plugin binary with two flags:

```bash
/path/to/plugins/jwt-auth --address /tmp/mcpd-plugins-1234567890/jwt-auth-1.sock --network unix
```

The plugin is responsible for creating and listening on that socket. `mcpd` polls the address
until it accepts a connection, then dials it and, in order, calls:

| Step | RPC           | Purpose                                                  |
|------|---------------|----------------------------------------------------------|
| 1    | `Configure`   | Deliver plugin configuration                             |
| 2    | `CheckReady`  | Confirm the plugin can serve requests                    |
| 3    | `GetMetadata` | Read the plugin's reported name, version and commit hash |

`GetCapabilities` is not part of startup: `mcpd` calls it lazily the first time a configured flow
needs checking, then caches the result. A plugin must still implement it.

If the socket does not accept a connection within the start timeout (10 seconds by default), the
process is killed and the plugin fails to load. Listen on the socket before doing any slow
initialisation work.

### Socket Directory and Peer Check

`mcpd` makes one socket directory for its plugins under the system temporary directory (`$TMPDIR`,
or `/tmp` when it is not set), and every plugin in a run gets a socket inside it. Only the user
that runs `mcpd` can open the directory. `mcpd` removes it when the plugins stop, where it can. A
directory can survive if `mcpd` is killed.

On a platform without POSIX file permissions, `mcpd` can neither establish that the directory is
private nor identify the listening process. It logs a warning and starts the plugins anyway. On
such a machine, treat a plugin socket as reachable by anything else running there.

On each connection to the socket, `mcpd` checks the user of the process that listens, where the
operating system can report it. That user must be the user that runs `mcpd`. If the check fails,
`mcpd` closes the connection.

The directory and the check keep other users on the machine away from plugin sockets. They do not
separate one plugin from another, because every plugin runs as the same user as `mcpd` and can
therefore reach any socket in the directory. Install only plugins you trust to run as yourself.

- A plugin can serve from a child process, as long as the child runs as the same user.
- The socket path can be at most 103 bytes. To make the path fit, `mcpd` shortens the plugin name
  in the socket file name, or leaves it out. If the path is still too long, the plugin does not
  start. Set `TMPDIR` to a shorter directory.

{% hint style="info" %}
**This is not hashicorp/go-plugin**

Although the transport is the same idea, `mcpd` implements its own startup sequence. There is
no magic cookie, no handshake line written to stdout, and no protocol version negotiation via
environment variables. The plugin's only contract is: bind the socket it was given, then serve
the `Plugin` service.
{% endhint %}

Plugin `stdout` and `stderr` are captured and forwarded into the daemon's logs, with levels
inferred from the output, so a plugin should log to stderr rather than trying to manage its own
log files.

---

## Version Pinning with `commit_hash`

`GetMetadata` returns a `commit_hash` that the plugin reports about itself. If the corresponding
entry in `.mcpd.toml` sets `commit_hash`, the two must match:

```toml
[[plugins.authentication]]
  name = "jwt-auth"
  commit_hash = "a1b2c3d4"
  flows = ["request"]
```

A mismatch fails the plugin with:

```console
commit hash mismatch: expected "a1b2c3d4", got "e5f6g7h8"
```

If `commit_hash` is omitted from the configuration, whatever the plugin reports is accepted. The
check exists so a deployment can pin the exact plugin build it expects, so it is only as strong as
the plugin's honesty about its own build — treat it as a deployment guard, not a security control.

---

## Handling Requests

Two RPCs do the actual work. A plugin reports the flows it supports through `GetCapabilities`; the
`flows` setting in `.mcpd.toml` selects which of those it is actually run for:

- `HandleRequest` runs during the request phase, before the call reaches the MCP server.
- `HandleResponse` runs during the response phase, on every upstream response regardless of status.

Both return a response carrying a `Continue` flag. From `HandleRequest`, `Continue=false` rejects
the request before it reaches the MCP server and returns the plugin's response to the client. From
`HandleResponse` the upstream call has already happened, so `Continue=false` stops the remaining
response plugins and returns that response rather than rejecting the original request. See
[Required Plugins](plugin-configuration.md#required-plugins) for how rejections and failures differ
depending on whether the plugin is marked `required`.

### Category Constraints

The category a plugin is configured under is not just ordering metadata; it changes what the
plugin is permitted to do.

| Category                        | Constraint                                                                  |
|---------------------------------|------------------------------------------------------------------------------|
| `content`                       | The only category that may **mutate** a request or response                  |
| `observability`                 | Runs in **parallel** with other observability plugins; may not mutate        |
| all others                      | May observe or reject, but not mutate                                        |

A plugin in a non-`content` category that returns modified content will not have those
modifications applied. If your plugin needs to rewrite payloads, it belongs in `content`.

### Modifying a Request or Response

A `content` plugin rewrites a request by setting `modified_request` on the response it returns from
`HandleRequest`. It rewrites a response by returning the headers or body it wants from `HandleResponse`,
with `Continue=true`.

Modifications chain in configured order, so each `content` plugin is given what the plugin before it
produced, and the last one decides what `mcpd` uses.

A plugin changes only the fields it sets, and a field left at its zero value is left alone:

| Flow       | A plugin may change | `mcpd` ignores            |
|------------|---------------------|---------------------------|
| `request`  | headers, body       | method, path              |
| `response` | headers, body       | status code               |

So a plugin that adds one header keeps every other header the client sent, and a plugin that redacts
a body keeps the upstream status code. A plugin that echoes only `Continue=true` changes nothing.

Five limits follow from this, and all are deliberate:

- A plugin cannot clear a body or a header, only replace one. An empty `body` means no change, because
  proto3 omits an empty `bytes` field from the wire, so `mcpd` cannot tell an empty body from an absent
  one. Replace a body with a redacted one rather than removing it.

- A plugin cannot delete a header, only set one. Headers are merged over the message.
- A plugin cannot change the request method or path. `mcpd` runs the pipeline before it matches the
  request to a route, so honoring a rewritten method or path would let a `content` plugin choose which
  handler runs, after `authentication`, `authorization`, `rate_limiting` and `validation` have already
  passed on the request the client actually sent. Rewrite the body instead.
- A plugin cannot change the response status code while continuing the pipeline. A plugin that
  continues is adjusting a response, not authoring one, and a redaction that forgot to echo the status
  would report an upstream failure as success. Return `Continue=false` to choose the status code, which
  hands your whole response to the client.
- A plugin sees one value per header name. The `headers` map holds a single string for each name, so a
  name the client or the handler sent more than once reaches your plugin as its first value only.
  `mcpd` keeps the values your plugin never saw. A name you return with the value you were given counts
  as no change, so echoing the headers you were handed cannot discard them. Setting a name to a
  different value replaces every value it held.

Some headers belong to `mcpd` or to the operator. A plugin that sets one is ignored, on every flow and
whether it continues the pipeline or stops it:

| Header | Owned by | Why |
|---|---|---|
| `Connection`, `Content-Length`, `Keep-Alive`, `Proxy-Authenticate`, `Proxy-Authorization`, `TE`, `Trailer`, `Transfer-Encoding`, `Upgrade` | `mcpd` | The transport, and the framing of the response `mcpd` writes |
| `Access-Control-Allow-Credentials`, `Access-Control-Allow-Headers`, `Access-Control-Allow-Methods`, `Access-Control-Allow-Origin`, `Access-Control-Expose-Headers`, `Access-Control-Max-Age`, `Vary` | operator | Set from `api.cors.allow_origins`. Replacing `Vary` would let a shared cache serve one origin's response to another. |
| `Mcpd-Error-Type` | `mcpd` | SDKs classify pipeline failures from it |

A plugin that stops the pipeline must report a status code between 200 and 599. `mcpd` writes a 500
for anything else, including a missing one, because a rejection must not reach the client as a success.

`mcpd` logs a warning naming your plugin whenever it drops a change your plugin asked for, so a plugin in
the wrong category or setting a header it does not own is visible in the daemon's logs rather than silent. A
reserved header is logged by name only and never by value, because the value may be a credential. A field
your plugin echoes unchanged is not logged, so returning the request or response you were given stays quiet.

A `content` plugin runs after `authorization`, so a change it makes is not authorized again. Keep
changes to data the authorization decision does not depend on, or enforce the constraint in the
`content` plugin itself.

Because observability plugins run concurrently, an optional observability plugin's rejection is
ignored rather than stopping the pipeline. See
[Observability Plugin Execution](plugin-configuration.md#observability-plugin-execution).

---

## Health and Shutdown

`CheckHealth` and `CheckReady` are separate calls, in the Kubernetes sense: readiness gates
whether the plugin is brought into service at startup, health reports ongoing liveness.

On shutdown `mcpd` calls `Stop`, closes the gRPC connection, and waits for the process to exit.
A plugin that does not exit within the force-kill timeout (2 seconds) is killed, and the daemon
allows 5 seconds for the graceful `Stop` call itself. Long-running flush or export work in a
plugin's shutdown path should be bounded accordingly, or it will be cut short.

Request and response RPCs are each subject to a per-call timeout (5 seconds by default), so a
plugin that blocks on a slow external dependency will fail the call rather than stall the pipeline.

---

## Deployment

The plugin binary must be placed in the directory named by `[plugins].dir` and be executable. If
`mcpd` runs in a container, the plugin must be built for the container's platform, not the host's.
See [Plugin Directory](plugin-configuration.md#plugin-directory) and
[Architecture and libc compatibility](plugin-configuration.md#architecture-and-libc-compatibility).
