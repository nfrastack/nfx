# Container Console (`nfx console`)

An interactive, in container control panel for operators who `docker exec` into a running container. It shows container details, service status, logs and scheduled jobs, and lets you restart services, temporarily override log types and log levels, and build a redacted support bundle.

```bash
docker exec -it <container> bash   # console opens automatically (see below)
nfx console                        # open it manually
nfx ui                             # alias
```

## Availability

Enabled by default. Gate it at container start:

```bash
# CONTAINER_ENABLE_CONSOLE=false
docker run -e CONTAINER_ENABLE_CONSOLE=false <image>
```

PID 1 records the boot decision in `/container/state/nfx/console/enabled`.

The marker wins over the live environment, so exporting the variable inside the container cannot flip the gate. When disabled, `nfx console` refuses with a one-line message and interactive shells show nothing. `nfx support bundle` stays available regardless, for scripts and hardened shells.

## Auto-launch from interactive shells

Base images whose login profile evaluates `nfx shell-init` emit one guarded line:

```sh
[ -t 0 ] && [ -t 1 ] && [ -z "${NFX_CONSOLE_ACTIVE:-}" ] && command -v nfx >/dev/null 2>&1 && nfx console --login
```

Non-interactive shells, pipes and already-open consoles skip it. Any image can call `nfx console --login` directly from a profile snippet; `--login` exits 0 silently unless stdin/stdout are TTYs, the gate is on, and the console is not already active.

## Views

| View | Contents |
| ---- | -------- |
| Details | Image/version/git, hostname and `CONTAINER_NAME`, timezone and local time, uptime, distro/variant/arch, nfx version, mode (rootful/rootless, hardened, supporter), license status, console gate, every `CONTAINER_ENABLE_*` flag that is set, init stage outcomes, service/schedule counts, active overrides |
| Services | Discovered services with state, pid, last exit/runs & actions: restart (`r`/Enter), up (`u`), down (`d`), reload (`e`) |
| Logs | Container log plus each service's resolved file log. follow mode (`f`), source switching (`←`/`→`), paging (`g`/`G`, PgUp/PgDn) |
| Schedule | Scheduled jobs with spec, command and last outcome |
| Log settings | Container console/file levels, per-service log levels and log types, reset overrides |
| Support | Builds a redacted support bundle (below) |

Keys: `↑`/`k`, `↓`/`j` move, `Tab` or `1`–`6` switch views, `←`/`→` change values or log source, `q`, `Esc` or Ctrl-C quit. The terminal is restored on exit, signals and panics. Colour follows `CONTAINER_COLORIZE_OUTPUT=FALSE`, `NO_COLOR`, or `--no-color`.

## Log settings and runtime overrides

Overrides are plain files under `$NFX_OVERRIDE_DIR` or `/container/state/nfx/override`:

```
override/
  env/<VAR>                    global override (eg CONTAINER_LOG_LEVEL)
  service/<id>/env/<VAR>       per-service override
  service/<id>/log-type        console|file|both|none
```

File content is the value (newline trimmed); an empty file means unset. Protected names (`PATH`, `HOME`, ...) are refused. Global overrides are synced into PID 1's environment every second, so container log levels take effect immediately and services pick them up on their next launch.
Per service overrides are merged by the supervisor into manifest resolution and the child environment, so a changed log level takes effect after the console restarts that service (a running process cannot re-read its environment). A console/`nfx service restart` is marked as an operator restart (a `restart-request` file carrying the child pid in the service directory, consumed by the supervisor when that child exits): it restarts immediately with no backoff delay and does not increment the runaway/restart counters or the consecutive fast failure count, and the container log says so (`restarting due to console operation`) instead of reporting a crash exit. Log *type* is different: routing lives in the per service `nfx exec` wrapper, which polls the override file and flips its console/file sinks live. Removing a log-type override (or resetting overrides) reverts the wrapper to the manifest type just as immediately. `file`/`both` are refused (with a warning) when the manifest declares no log path.

Overrides are ephemeral, restarting the container wipes the state directory and clears every override. Use "Reset all overrides" in the console, or delete the override directory, to return to manifest defaults immediately.

## Reading logs without the console

The pager is not gated by `CONTAINER_ENABLE_CONSOLE` - it works in containers where the console is disabled:

```bash
nfx log view                       # container log
nfx log view <service>             # that service's resolved file log
nfx log view /path/to/file.log     # any file
nfx pager /path/to/file.log        # same pager, directly
```

Flags: `--follow`/`-F` (start at the end, append as the file grows), `--numbers`/`-N`, `--ignore-case`/`-i`, `--lines N`/`-n` (start at the last N lines), `--no-color`. Non TTY output falls back to plain printing.

Keys (less like): `PgUp`/`PgDn`/`Space`/`b` page, `j`/`k`/arrows scroll, `g`/`G` top/bottom, `Ctrl-U`/`Ctrl-D` half page, `/` search forward, `?` search backward, `n`/`N` next/previous match (matches highlighted), `F` toggle follow, `w` toggle wrap, `r` refresh, `q` quit. The file is indexed by line offsets rather than loaded whole, and rotation/truncation is picked up while following.

## Support bundles

```bash
nfx support bundle                      # /tmp/nfx-support-<host>-<ts>.tar.zst
nfx support bundle --out /tmp/x.tar.zst
nfx support bundle --no-logs
```

Layout: `README.txt`, `bundle.json` (metadata, redaction counts, file list with sha256), `details/` (info including timezone/hostname/`CONTAINER_NAME`/`CONTAINER_ENABLE_*`, license status, env, build log/rules, changelog head), `config/` (service manifests, init stage list, schedule jobs, active overrides), `state/` (init outcomes, supervise/schedule outcomes), `logs/` (container and per-service log tails; omitted with `--no-logs`).

Redaction replaces secret looking env values, URL userinfo, auth headers, PEM private keys, common token shapes, email addresses, IP addresses and home-directory usernames with `REDACTED` / `<email>` / `<ip>` markers. Key names and configuration structure stay readable. 

Review `bundle.json` before sharing.
