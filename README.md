# nfrastack/nfx

Nfrastack Container Engine

## Maintainer

nfrastack <code@nfrastack.com>

## Table of Contents

- [Maintainer](#maintainer)
- [Table of Contents](#table-of-contents)
- [Applets](#applets)
- [Installing](#installing)
  - [From Source](#from-source)
  - [Nix](#nix)
  - [Precompiled Binaries](#precompiled-binaries)
- [Editions](#editions)
- [Support](#support)
  - [Usage](#usage)
  - [Bugfixes](#bugfixes)
  - [Feature Requests](#feature-requests)
  - [Updates](#updates)
- [License](#license)


`nfx` dispatches on the applet name: `nfx <applet> ...`, or as a bare `<applet> ...` when a symlink of that name points at the `nfx` binary.

```bash
nfx init run --stage 10-nginx -- /container/init/init.d/10-nginx
```

## Applets

### Init and supervision

| Applet      | Description                                                                       |
| ----------- | --------------------------------------------------------------------------------- |
| `init`      | Run container init and supervise services (PID 1 - `init run` executes one stage) |
| `supervise` | Supervise service directories, restart on exit                                    |
| `service`   | `list`, `status`, `up`, `down`, `restart`, `reload`, `enable`, `disable`          |
| `schedule`  | Run cron-compatible scheduled jobs (`--status` lists outcomes)                    |
| `console`   | Interactive container console: details, services, logs, schedule, log settings, support (`ui` alias; gated by `CONTAINER_ENABLE_CONSOLE`) |
| `manifest`  | `validate` manifest syntax (init, functions, service) before a build              |

### Running commands

| Applet  | Description                                                                           |
| ------- | ------------------------------------------------------------------------------------- |
| `exec`  | `run`, `env`, `as` - timestamped console/file output, direct shipping, inline banning |
| `wait`  | Wait for tcp/http/file/dir/socket/mysql/pgsql readiness                               |
| `watch` | Watch files and run a command on change                                               |

### Logs

| Applet    | Description                                                                            |
| --------- | -------------------------------------------------------------------------------------- |
| `log`     | `levels`, `listen`, `ship`, `rotate`, `view` (interactive pager for a log file or service) (levels: error, warn, notice, info, debug, trace) |
| `pager`   | Read a file interactively: paging, `/` search, follow mode (not gated by the console) |
| `blocker` | Ban repeat offenders from logs (`--status` lists live bans)                            |
| `support` | `bundle`: redacted support packet (config, state, log tails) for issues or private send |

### Files, packages and builds

| Applet    | Description                                                                                             |
| --------- | ------------------------------------------------------------------------------------------------------- |
| `file`    | `write`, `create-folder`  `install`, `perms`                                                            |
| `hash`    | Checksum files (md5, sha1, sha256, sha512)                                                              |
| `fetch`   | Download a URL with optional SHA256 verify                                                              |
| `parse`   | Template tools: `render`, `update`, `install`, `json`                                                   |
| `package` | System packages: `install`, `remove`, `repo`, `update`, `cleanup` (plus `build` go/node/python/rust/yq) |
| `build`   | Container build: `check-modules`, `lint`, `sbom`, `repo`, `package`, `log`                              |

### Image and system

| Applet      | Description                                       |
| ----------- | ------------------------------------------------- |
| `container` | Image lifecycle: `init`, `harden`, `manifest`     |
| `info`      | Container info: distro, variant, arch             |
| `changelog` | Show latest CHANGELOG entry for the running image |
| `resolve`   | Address resolver                                  |
| `ports`     | List open ports with owning process               |
| `ps`        | List processes                                    |
| `config`    | System configuration: `timezone` (`get`/`set`)    |
| `cert`      | `ca`, `check`, `issue`, `selfsigned`              |

### Secrets and mail

| Applet    | Description                                            |
| --------- | ------------------------------------------------------ |
| `decrypt` | Decrypt files with an X25519 identity                  |
| `secrets` | Fetch secrets from backends                            |
| `smtp`    | Send mail: `smtp send`                                 |
| `user`    | Local users: `add`, `exists`, `show`, `list`, `del`    |
| `group`   | Local groups: `add`, `exists`, `list`, `del`, `member` |

### Licensing and meta

| Applet    | Description                               |
| --------- | ----------------------------------------- |
| `license` | Licenses: `show`, `check`, `features`     |
| `version` | Print version, edition and license status |


`nfx exec` can ship raw stdout/stderr as it captures them  without a file round trip:

```bash
nfx exec --ship-forward logs.example.net:5514 --ship-tag api -- \
  /usr/local/bin/my-service
```
Ban state persists in `/container/state/blocker` (override with `--blocker-state-dir`), so restarts resume live bans instead of orphaning iptables rules. `nfx blocker --status` lists them the way `nfx schedule --status` lists job outcomes.

Use `--ship-http URL` and/or `--ship-syslog tcp://host:port|udp://host:port` for other destinations. `--ship-match` filters raw lines. `--ship-state-dir` selects durable buffer state (default `/container/state/ship/exec-<tag>`). Console and `--output` logs keep their existing timestamped format. Envelopes distinguish `stdout`/`stderr` and include a final command-exit record. TCP/HTTP are at-least-once; UDP syslog is at-most-once.

## Inline banning

`nfx exec` can also ban off the wrapped command's own output, no intermediate file, no second daemon:

```bash
nfx exec --prefix [api] --blocker-filter /container/blocker/http-auth.conf \
  --blocker-findtime 10m --blocker-bantime 1h --blocker-maxretry 5 -- \
  /usr/local/bin/my-service
```

Use `--blocker-inline '<pattern>'` for a single pattern instead of a file. Bans run the same `{ip}` action template as `nfx blocker` (default: iptables DROP, `-I` mirrored to `-D` on expiry).

-  `--blocker-dry-run` logs instead of banning.
-  Service manifests declare it per service with a `[blocker]` section (`filter`/`filter-inline`, `findtime`, `bantime`, `maxretry`, `action`, `unban-action`, `ignore-ip`). The file sink stays tailable by the standalone `nfx blocker` for logs `exec` never sees (eg an app's own access log).

## Installing

### From Source

Clone this repository and compile with [GoLang 1.27 or later](https://golang.org):

```bash
make build
sudo make install
```

`make install` copies the binary to `$(PREFIX)/bin` (`/usr/local` by default). `DESTDIR` honoured.

Multicall symlinks (optional):

```bash
ln -s /usr/local/bin/nfx /usr/local/bin/run-init
```

### Nix

```bash
nix run . -- run-init --help   # try it
nix build                      # ./result/bin/nfx
```

### Precompiled Binaries

Precompiled binaries are available for download from the [GitHub Releases](https://github.com/nfrastack/nfx/releases) page. Binaries are created only for tagged releases.

Visit the [Releases](https://github.com/nfrastack/nfx/releases) page and download the binary for your architecture.

#### Supported Architectures

- `x86_64`
- `aarch64`

## Editions

nfx uses an open-core model. The Community Edition is free and open source under AGPL-3.0-only. Gated capabilities require a valid license: without one, advanced configuration companions, custom execution and uncapped loops stay off (plain defaults and normal init still run). A Supported Edition license unlocks its own product and every product it is built on, while directly funding ongoing development.

`nfx version` reports the running edition and license status. `nfx license show|check|features` inspects the installed key and lists the features granted to the running product.

## Support

### Usage

- The [Discussions board](../../discussions) is a great place for working with the community.

### Bugfixes

- Please submit a [Bug Report](issues/new) if something isn't working as expected. I'll do my best to issue a fix in short order.

### Feature Requests

- Feel free to submit a feature request; however, there is no guarantee that it will be added or at what timeline.

### Updates

- Best effort to track upstream dependency changes, with more priority if the tool is actively used on our end.

For implementation help, consulting, or Supported edition licenses, reach out at [code@nfrastack.com](mailto:code@nfrastack.com).

## License

This project is dual licensed:

- The [GNU Affero General Public License v3.0 only](LICENSE) is a free software license covering the Community Edition ensuring your freedom to use, modify, and distribute the software with the condition that modified versions are distributed under the same license.
- The proprietary [Nfrastack Supporter License v1 (NSLv1)](LICENSES/LicenseRef-NSLv1.txt) governs the Supported Edition (`src/supported/`), unlocking advanced capabilities along with license compliance and direct support.

Each file in this project carries an SPDX license identifier following the [REUSE guidelines](https://reuse.software/); the full texts of both licenses are available in the [LICENSES](LICENSES) directory.

## Copyright

Copyright (C) 2026 [Nfrastack](https://nfrastack.com)
