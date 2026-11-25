# nfx Manifest Guide

Native configuration for init stages and services. Replaces shell
`init.d` scripts and s6 `run` scripts with declarative, auditable,
fail-closed manifests.

## Two manifest types

**Init** (`init.d/*.nfx`): runs once at boot, in dependency order.
Generates config, prepares filesystem, gates services via state files.

**Service** (`run/available/*/service.nfx`): supervised daemon definition.
Command, restart policy, log routing. Discovered after init completes.

## Init structure

```ini
[init]
name = logging
manifest_version = 1
run = parallel          # or sequential (default)

[step.<id>]
[if:VAR=value]          # zero or more gates (ANDed)
op = <operation>
# ... op-specific fields
```

Steps run in file order. A failed step aborts the stage (fail-closed) unless `on-fail = warn`.

`[init]` also accepts:

- `after = <stage,...>` - wait for other init stages (stage IDs are init file names without `.nfx`, eg `10-nginx`)
- `enable_env = VAR` - skip the whole stage unless `VAR` is true; the service with the same name is marked DONOTSTART
- `publish_env = true` - propagate env values set by this stage to later stages (container supplied env is never overridden)

## Init pre/post hooks

`/container/base/init/pre/` + `/container/base/init/post/`, and `/container/init/pre/` + `/container/init/post/` hold per stage hooks.
For a stage file `10-nginx.nfx` the matching native hook is
`pre/10-nginx.nfx` (or `post/10-nginx.nfx`) in the stage's scope (a
base stage also checks the site hook directory as an override).

A native hook is an init manifest (same `[init]`/`[step.*]`/gates/ops)
that runs immediately before or after its stage. Hooks are not
standalone stages: they run only when a stage with that name exists,
do not write init state (liftoff/DONOTSTART), and an unmatched `.nfx`
hook logs a warning. A `.nfx` hook wins over a legacy executable hook
with the same stem.

Env set by a hook manifest (`op = env`) is published to the following stage and to later stages, like `publish_env = true`. Container Dupplied env vars are never overridden. This is the supported way for a multi-MODE image to gate a base-provided init stage before it runs:

```ini
[init]
name = app-nginx-gate
manifest_version = 1

[step.nginx-off]
[if:MODE!=*server*]
op = env
set = ENABLE_NGINX=false

[step.nginx-on]
[if:MODE=*server*]
op = env
set = ENABLE_NGINX=true
```

The base nginx manifest (`10-nginx.nfx`) skips its configuration and stops `10-nginx`, `11-nginx-logs` and `12-nginx-config-reload` when `ENABLE_NGINX=false`. Use a pre hook for early gating; do not gate a base stage's initialization from a later `init.d` manifest or a late
`service_stop`.

## Env hook commands

In addition to filesystem hooks, hook commands can be supplied through environment variables:

- `CONTAINER_INIT_PRE_COMMAND` - runs before init stages
- `CONTAINER_INIT_POST_COMMAND` - runs after init stages and service linking
- `CONTAINER_INIT_PRE_COMMAND_<STAGE>` / `CONTAINER_INIT_POST_COMMAND_<STAGE>` - per-stage hook for `<STAGE>` (leading numeric prefix stripped, `-`/space normalised to `_`, upper case; eg `10-nginx` -> `CONTAINER_INIT_PRE_COMMAND_NGINX`)

The value is resolved in this order:

1. An existing file path: executed as a hook file (executable, with shebang).
2. A value starting with `nfx:`: run as nfx-native operations (no shell required).
3. `echo <base64> | base64 -d > <path>`: decoded and written natively (no shell).
4. Anything else: run via shell (`-c`), choosing the first available of `/bin/sh`, `/bin/ash`, `/bin/busybox sh`, `/bin/bash`.

Hardened images remove the `/bin/sh` and `/bin/ash` symlinks, `/bin/busybox` stays by default so shell fallback still works unless `CONTAINER_HARDEN_LOCK_BUSYBOX=true` is set. Use the `nfx:` syntax when no shell may exist at all.

A non zero exit from a per stage hook marks the stage failed - global pre/post command failures are logged and boot continues.

### nfx: hook DSL

`nfx:` values run nfx-native file operations from Go with no shell, no `base64` binary and no external commands. Chain multiple operations with `;`; each segment may repeat `nfx:` or omit it.

Example - decode a certificate into place and set its mode:

```
CONTAINER_INIT_PRE_COMMAND=nfx:mkdir:/usr/share/app/app/enterprise;nfx:base64:<BASE64>file:/usr/share/app/app/enterprise/public.pem;nfx:chmod:644:/usr/share/app/app/enterprise/public.pem
```

Operations:

| op                  | form                                              |
| ------------------- | ------------------------------------------------- |
| `mkdir`             | `nfx:mkdir:<path>`                                |
| `write`             | `nfx:write:<path>:<content>` (`write-file` alias) |
| `append`            | `nfx:append:<path>:<content>`                     |
| `write-base64`      | `nfx:write-base64:<path>:<base64>`                |
| `base64`            | `nfx:base64:<base64>file:<path>` (`:file:` also accepted) |
| `chmod`             | `nfx:chmod:<octal>:<path>`                        |

Notes:

- `<content>` may contain `:`; `;` separates operations.
- Paths and base64 values may be quoted with single/double quotes; quotes are stripped.
- Parent directories are created automatically for file writes.

## Gates

Each `[if:...]` must match for the step to run. All gates AND.

- `[if:VAR=value]` - env equals (case-insensitive, `EqualFold`).
- `[if:VAR=]` - empty or unset.
- `[if:VAR!=]` / `[if:VAR!=value]` - set / not-equal.
- `[if:VAR=*pattern*]` - glob (`*?[]`, case-insensitive).
- `[if:VAR=true]` / `[if:VAR=false]` - boolean words
  (`true/yes` and `false/no`, case-insensitive).
- `[if:file:/path=exists]` / `[if:file:/path=missing]` - file gate.

No OR. For OR, write two steps setting the same flag.

## Ops reference

| op                                 | purpose                                                                        |
| ---------------------------------- | ------------------------------------------------------------------------------ |
| `calc`                             | arithmetic (`set = K=EXPR`)                                                    |
| `create_folder`                    | mkdir (`path = a,b,c`, `mode = 755`)                                           |
| `env`                              | set vars (`set = K=V`, repeatable)                                             |
| `exec`                             | run binary directly (no shell - `on-fail = warn` to continue)                  |
| `htpasswd`                         | password file upsert                                                           |
| `install` / `copy` / `run-scripts` | file ops                                                                       |
| `loop`                             | iterate (see below)                                                            |
| `message`                          | log notice (`level = notice/warn/error`)                                       |
| `parse`                            | config file generate/update                                                    |
| `populate`                         | template render from vars                                                      |
| `service_stop`                     | write DONOTSTART (prevents service link)                                       |
| `stop`                             | terminate background processes started by earlier steps (`target = background`) |
| `transform`                        | derive vars (`from = file/env/bool`, `vars = ...`)                             |
| `wait`                             | block for tcp/http/file/dir/socket/mysql/pgsql |
| `write`                            | write file (`file =`, `text =` repeatable lines, `append = true`, `as = user`) |

## Loops

```ini
[step.<id>]
op = loop
from = list:${VAR}        # split on space/comma
# from = scan:^PREFIX_.*$ # env-name pattern
# from = env-prefix:NAME_ # indexed groups
item = MYITEM

[step.<id>.body.<name>]
[if:MYITEM=value]         # per-item gate
op = ...
```

Body steps see `MYITEM` (= value) and `MYITEM.VALUE`. 
Body `env set` leaks to outer scope (except `ITEM` namespace).
`list:` splits on spaces, commas, tabs, newlines - skips empties.

## Variables

`${VAR}`, `${VAR:-default}`, `${VAR#/prefix}`, `${VAR%/suffix}`,
`${VAR,,}` (lowercase), `${VAR.VALUE}` (loop item value),
`${VAR:ssha}` (SSHA hash), `${VAR:base64}` (base64 of the value).
`$$name` emits a literal `$name` (escape hatch for output configs).

### Capturing command output

`exec` can capture output into an env var for later steps (`capture = VAR`). Stdout is captured by default; add `capture-stderr = true` when the command writes to stderr (for example `nginx -v`):

```ini
[step.nginx-version]
op = exec
command = nginx -v
capture = NGINX_VERSION
capture-stderr = true
on-fail = warn
```

`capture-take = first|last` picks one non-empty line instead of the whole trimmed output. Captured output is not echoed to the log.

### Output prefix

Output relayed from an init stage is timestamped and tagged by stage name: the leading numeric ordering prefix is stripped from the file name, so `20-appname.nfx` tags lines `[appnane]` and `01-secrets.nfx` tags them `[secrets]`. Global orchestrator/runtime messages keep the `[container]` tag.

Set `prefix` to override the tag. On an `exec` step it affects just that command; in the `[init]` section it sets the tag for the whole file. Brackets are optional (`ui` and `[ui]` are equivalent), and a per step value wins over the file level one:

```ini
[step.migrate]
op = exec
dir = /app
command = npx prisma migrate deploy
prefix = [ui]
```

### Silencing command output

`quiet = true` on an `exec` step suppresses the command's output on success - the manifest equivalent of the old shell `silent` wrapper. Use it for chatty or secret bearing commands (migrations, key generation, cache clears, module installs):

```ini
[step.migrate]
op = exec
quiet = true
command = php artisan migrate --force
on-fail = exit
```

- Foreground quiet steps buffer stdout/stderr - on failure the buffer is dumped to the log with a `[quiet step failed ...]` header before the normal `on-fail` handling, so errors are not swallowed. On success the buffer is discarded. Background (`background = true`) quiet steps log at debug level.
- Quiet steps stream live when any reveal trigger is set: `CONTAINER_SHOW_OUTPUT=TRUE` (operator alias), legacy `SHOW_OUTPUT=TRUE`, `DEBUG_MODE=true`, or `CONTAINER_LOG_LEVEL=debug|trace`. Default is off. This mirrors the old shell `silent()` wrapper (`DEBUG_MODE`/`SHOW_OUTPUT`/log-level debug revealed; otherwise output went to `/dev/null`).
- `capture = VAR` still takes precedence for stdout; captured output is not echoed.
- `message` steps and `wait` progress are not affected. `op = wait` emits its own NOTICE while blocked and a ready line after a non-instant wait.

## Service structure

```ini
[service]
manifest_version = 1
command = ${BINARY}       # direct binary, no shell
args = -c ${CONFIG} -f
user = ${USER}            # drop privileges (nfx does setuid)
name = my-service

[restart]
restarts = 0              # 0 = uncapped
forever = true            # must-stay-up (retry on exit)
on-fatal-message = ...    # logged on fatal exit

[log]
type = both               # console + file (or file/none)
path = ${LOG_PATH}/svc.log
prefix = [svc]
strip_prefix = ^\d+:[A-Z] ...   # optional regexp removed from each line first
```

Services link from `run/available/` unless their init wrote DONOTSTART. `forever = true` retries crashed services.

`strip_prefix` removes a regexp match from the start of every output line before nfx timestamps/prefixes it - for daemons that insist on printing their own `pid date time` prefix and cannot be told not to. It is passed through to `nfx exec run --strip-prefix` and validated when the manifest resolves.

`timestamp` sets the console timestamp format (strftime-style, eg `%Y-%m-%dT%H:%M.%S`) and is passed through to `nfx exec run --format`. An empty `timestamp =` disables the console timestamp. When unset it falls back to `CONTAINER_LOG_PREFIX_DATE_FMT` / `CONTAINER_LOG_PREFIX_SEPERATOR` / `CONTAINER_LOG_PREFIX_TIME_FMT`, then the standard `%Y-%m-%d.%H:%M:%S`. `timestamp_console` overrides it for console output only and `timestamp_file` for the file sink only (with `CONTAINER_LOG_FILE_PREFIX_*` env fallbacks for the file side). It combines freely with `lines_head` / `lines_tail`.

`[restart]` is optional. Without it the supervisor's own restart cap applies - a missing section is not a configuration error. Use it to override that cap per service (`restarts = 0` means uncapped), require the service to stay up (`forever = true`), or declare exit codes that must not be retried (`fatal-exits = 1,2`).

The remaining keys tune crash-loop handling. A run that stays up at least `min-uptime` (default `10s`) counts as healthy and resets the fast-failure count, so a long-running service that dies later restarts at the base `backoff` instead of inheriting an old escalation. Runs shorter than that are counted in `window` (default `60s`),; reaching `burst` (default `5`) of them inside the window stops the service as a runaway/fatal. Between attempts the delay doubles from `backoff` (default `5s`) up to `backoff_max` (default `5m`) per consecutive fast failure. All five keys accept Go durations (`10s`, `5m`) and a per service manifest value wins over the matching environment variable: `CONTAINER_PROCESS_RUNAWAY_MIN_UPTIME`, `CONTAINER_PROCESS_RUNAWAY_WINDOW`, `CONTAINER_PROCESS_RUNAWAY_BACKOFF_MAX`, `CONTAINER_PROCESS_RUNAWAY_DELAY` (base backoff, seconds or duration) and `CONTAINER_PROCESS_RUNAWAY_LIMIT` (burst). Container base images set those env defaults (`1` / `10` / `10s` / `60s` / `5m`); `CONTAINER_PROCESS_RUNAWAY_PROTECTOR=FALSE` disables the burst/window fatal stop.

`oneshot = true` marks a short lived task that runs once and is expected to exit 0. A clean exit is completion, the supervisor does not restart it, does not log `on-fatal-message`, and suppresses the `[STARTING]` banner. Non zero exits still follow `restarts`, `forever`, `fatal-exits`, and `on-fatal-message`. Do not use `fatal-exits = 0` for this - exit 0 listed in `fatal-exits` is a fatal stop and logs `on-fatal-message` at error level.

`quiet_start = true` (also under `[restart]`) suppresses the supervisor's `[STARTING]` banner for optional long running sidecars. launch is still recorded at debug level, and the service output and any fatal message still log.

`after = <id,...>` and `before = <id,...>` on `[service]` order startup. IDs are the `run/available/<id>` directory names (for example `after = 10-synapse`) - a service waits for its `after` dependencies to be running, and for any other service that lists it in `before`.

`ansi_file` / `ansi_console` control ANSI escape stripping. File output strips ANSI by default (`ansi_file = false` default) so log files stay clean. set `ansi_file = true` to keep colour codes in the file. Console output keeps ANSI by default - set `ansi_console = false` to strip.

### Startup/shutdown console echo (`lines_head` / `lines_tail`)

```ini
[log]
type = file
path = ${LOG_PATH}/svc.log
prefix = [svc]
lines_head = 1   # head selector (see below); echo line(s) at startup
lines_tail = 1   # echo the last N lines when the process exits
```

With `type = file` (or `none`) the service's output is normally captured only to its log file, so `docker logs` shows the `[STARTING]` banner but nothing the daemon prints. `lines_head` selects startup line(s) and `lines_tail` keeps a ring of the last N lines and replays them when the process exits (clean stop, crash or supervisor restart) — so a crash-looping daemon's final error reaches `docker logs` even when its sink is a file. Echoed lines get their own canonical timestamp + prefix (independent of the file/console timestamp toggles); the file still receives every line. Lines already shown by the head selector are not repeated by the tail replay. Both default to off and are ignored for `console`/`both` sinks, where every line is already live.

**Head selector syntax** (1-indexed): an integer `N` = the first N lines (`1` = just the first line); `A-B` = lines A through B (`5-7` = lines 5,6,7, `7-7` = only line 7). Comma lists mix both (`1,5-7`). `lines_tail` is a plain integer count.

**Echo-only prefix strip.** `strip_prefix_echo` removes a regex from the head/tail echo message only (file and normal console output are untouched). Use it to drop a daemon's own redundant timestamp/thread-id from the console while keeping the raw file intact. (`strip_prefix` applies to both sinks.)

**Environment override.** The manifest value is the declarative default. Set: `<SERVICE>_LOG_LINES_HEAD` / `<SERVICE>_LOG_LINES_TAIL` (the service `name`, upper-cased with non-alphanumerics folded to `_`; eg `NGINX_LOG_LINES_TAIL`), then the global `LOG_LINES_HEAD` / `LOG_LINES_TAIL`. Set to `0` to disable at runtime.

The supervisor's `-> log: <path> (<type>)` startup line is tagged with the service's own log prefix (for example `[svc] -> log: console + /logs/svc.log (both)`), not the `[STARTING] [n]` banner tag. When a service is stopped after a fatal exit or restart runaway, the supervisor also prints its resolved `command:` line followed by the last 50 captured output lines (`supervise: <id>: | …`), unless `CONTAINER_PROCESS_RUNAWAY_SHOW_OUTPUT_FINAL=false`.

## Validating manifests

```bash
nfx manifest validate [--defaults DIR[,DIR]] [--base DIR[,DIR]] [--strict] [--quiet] PATH...
```

`PATH` may be a file or a directory (scanned recursively for `.nfx` and `.nfx.*` files). Each file is classified by content:

- `[service]` - parsed and resolved like a supervised service;
- otherwise - parsed as an init manifest, including functions-only files.

Defaults can be loaded before resolving service manifests with `--defaults` (needed when a service references env vars that come from `defaults/`). `--base` adds more directories to the known-func pool used by the call-target cross-check.

Missing call targets are reported as warnings, because at runtime an unknown func in `op = call` is a silent no-op; `--strict` turns warnings into failures. Exit codes: `0` clean, `1` failures, `2` usage error.
