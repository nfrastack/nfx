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

Steps run in file order. A failed step aborts the stage (fail-closed)
unless `on-fail = warn`.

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
| `transform`                        | derive vars (`from = file/env/bool`, `vars = ...`)                             |
| `wait`                             | block for tcp/http/file/dir/socket                                             |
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
`list:` splits on spaces, commas, tabs, newlines; skips empties.

## Variables

`${VAR}`, `${VAR:-default}`, `${VAR#/prefix}`, `${VAR%/suffix}`,
`${VAR,,}` (lowercase), `${VAR.VALUE}` (loop item value).
`$$name` emits a literal `$name` (escape hatch for output configs).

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
```

Services link from `run/available/` unless their init wrote DONOTSTART.
`forever = true` retries crashed services.
