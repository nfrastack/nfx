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

`[restart]` is optional. Without it the supervisor's own restart cap applies - a missing section is not a configuration error. Use it to override that cap per service (`restarts = 0` means uncapped), require the service to stay up (`forever = true`), or declare exit codes that must not be retried (`fatal-exits = 1,2`).

`oneshot = true` marks a short lived task that runs once and is expected to exit 0. A clean exit is completion, the supervisor does not restart it, does not log `on-fatal-message`, and suppresses the `[STARTING]` banner. Non zero exits still follow `restarts`, `forever`, `fatal-exits`, and `on-fatal-message`. Do not use `fatal-exits = 0` for this - exit 0 listed in `fatal-exits` is a fatal stop and logs `on-fatal-message` at error level.

`quiet_start = true` (also under `[restart]`) suppresses the supervisor's `[STARTING]` banner for optional long running sidecars. launch is still recorded at debug level, and the service output and any fatal message still log.

`after = <id,...>` and `before = <id,...>` on `[service]` order startup. IDs are the `run/available/<id>` directory names (for example `after = 10-synapse`) - a service waits for its `after` dependencies to be running, and for any other service that lists it in `before`.

## Validating manifests

```bash
nfx manifest validate [--defaults DIR[,DIR]] [--base DIR[,DIR]] [--strict] [--quiet] PATH...
```

`PATH` may be a file or a directory (scanned recursively for `.nfx` and
`.nfx.*` files). Each file is classified by content:

- `[service]` - parsed and resolved like a supervised service;
- otherwise - parsed as an init manifest, including functions-only files.

Defaults can be loaded before resolving service manifests with `--defaults` (needed when a service references env vars that come from `defaults/`). `--base` adds more directories to the known-func pool used by the call-target cross-check.

Missing call targets are reported as warnings, because at runtime an unknown func in `op = call` is a silent no-op; `--strict` turns warnings into failures. Exit codes: `0` clean, `1` failures, `2` usage error.
