# Repo Build Rules (`build-rules`)

Every image repo carries one root-level `build-rules` file. It holds optional build-time policy overrides.

## Location and build copy

```
repo/
  build-rules
  CHANGELOG.md
  LICENSE
  README.md
  Containerfile
```

Copy it together with the image metadata in a single layer:

```dockerfile
COPY CHANGELOG.md LICENSE README.md build-rules /usr/src/container/
```

`nfx build log image` copies `/usr/src/container/build-rules` into the image's build metadata directory:

```
/container/build/<flat>/build-rules
```

`<flat>` is `IMAGE_NAME` with `/` replaced by `_`. Ancestry order for hardening comes from `/container/build/build.log`'s `IMAGE:` lines (base first, then each downstream image in build order); `IMAGE_NAME` is appended if not already in the log. A `build-rules` file is optional at harden time - missing files are skipped and built- n defaults apply.

## Format

INI-style sections.. Comments `#` / `;`; keys are`key = value`; lists are comma or whitespace separated.

```ini
[harden]
manifest_version = 1

remove_paths = /bin/bash, /usr/share/doc
keep_paths = /usr/share/doc/keep.txt, /usr/lib/custom
remove_packages = nano
keep_packages = openssl
keep_shells = true
prune = false
auto_keep = true

[package]
# future sections
```

- Only the `[harden]` section is read by `nfx container harden`
- Keys outside any section are an error (expected `[harden]`).
- Unknown keys inside `[harden]`, malformed lines, and non boolean values fail the harden step with a line-numbered error.
- `manifest_version` / `version` are accepted and informational.

Minimal file (defaults only):

```ini
[harden]
manifest_version = 1
```

### `[harden]` keys

Paths are root-relative (leading `/` optional). A trailing `*` is a filepath
glob (same as `--rm`). Lines may be repeated and append to the list.

- `remove_paths` - extra paths to delete.
- `keep_paths` - paths to protect from **all** removal requests (built-in
  defaults, `--rm`, module prune, CLI and ancestor removals). A kept child
  inside a removed directory survives; its siblings are removed and the parent
  directory stays if needed.
- `remove_packages` - extra packages to strip (in addition to the built-in
  strip list).
- `keep_packages` - packages spared from the built-in strip list, CLI `--keep`
  and earlier layers' `remove_packages`.
- `keep_shells = true|false` - `true` skips the default shell removal
  (`bin/sh`, `bin/ash`), skips the shell 700 lock (`bin/bash`, and busybox when
  `CONTAINER_HARDEN_LOCK_BUSYBOX=true`), and protects shell paths from removal
  requests. `false` re-enables normal level behavior.
- `prune = true|false` - default true. `false` disables the
  `CONTAINER_ENABLE_*` / backend tree pruning for this image (latest manifest
  value wins).
- `auto_keep = true|false` - default true. `false` disables automatic
  runtime-reference keep detection (see below). Env
  `CONTAINER_HARDEN_AUTOKEEP=false` also disables it - the latest manifest
  value wins.

## Automatic runtime-reference keep

The built-in strip list (`openssl`, `nano`, ...) is generic, but an image may genuinely need one of those binaries at runtime - for example `openssl` for first boot certificate generation. Rather than requiring every image to declare `keep_packages`, harden scans the image's own runtime scripts and rescues strip packages whose binaries are actually invoked:

1. For every package still scheduled for removal by the **built in default
   layer**, harden lists its files (`apk info -L`) and collects executable
   basenames (paths under a `bin`/`sbin` directory, or files with an
   executable bit).
2. Runtime trees are scanned for those names as whole word tokens:
   `container/` (excluding the `build/` metadata and `state/` directories),
   `usr/local/bin/`, and `usr/local/sbin/`. The scan covers `.nfx`
   functions/init/service files and shell scripts alike.
3. A referenced binary's package is removed from the strip list and logged as
   `auto-keep <pkg>: runtime scripts reference "<bin>"`.

Matching is deliberately loose: a false positive only keeps an extra package, while a false negative can break container init. Explicit decisions always win - a manifest `remove_packages` entry is never auto-rescued, and `keep_packages` remains the deterministic override. Packages added to the strip list by a manifest are also not second guessed aa auto-keep only relaxes the built-in defaults.

## Conflicts and precedence

Built in defaults are always the base layer, `build-rules` is overrides only.
Layers are processed in ascending order:

1. **Built-in defaults** (layer 0): `DefaultStripPkgs`, `DefaultStripPaths`,
   default shell removal, and env-gated prune rules when pruning is enabled.
2. **CLI flags** (layer 1): `--rm`, `--keep`, `--keep-shells`,
   `--no-prune-modules`, plus env `CONTAINER_HARDEN_LOCK_BUSYBOX`.
3. **Build-rules files** (layer 2+): one layer per `[harden]` manifest in
   ancestry order (base -> ... -> current image last).

For each concrete path or package the **latest (highest layer) decision wins**; within the same layer/file a `keep` wins over a `remove`.
Consequences:

- A downstream file can restore what an earlier/base file removes:
  base `remove_paths = /bin/bash` + downstream `keep_paths = /bin/bash`
  leaves bash in place.
- A later file can also remove what an earlier layer kept:
  base `keep_paths = /bin/bash` + downstream `remove_paths = /bin/bash`
  removes it.
- GHA flags sit before build-rules, so an image can override a level flag:
  `keep_shells = true` protects shells even under GHA `ultra`'s
  `--rm bin/bash,bin/sh,bin/ash`.
- `keep_paths` prevents deletion only; normal `bin/bash` locking (chmod 700)
  still runs unless `keep_shells = true` (use that to restore usable shells).
- A rules file cannot resurrect a file that an upstream layer **physically
  removed** (if harden ran on that upstream layer). Restoration works when
  hardening only runs on the final downstream image; otherwise add/install the
  content in the downstream Containerfile before harden.

Inspect a planned run without changing the image:

```bash
nfx container harden --root / --dry-run
```
