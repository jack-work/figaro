# Config layers

A writable config directory can sit above read-only package directories. Nix is optional. Without `FIGARO_CONFIG_BASE`, figaro reads `FIGARO_CONFIG_DIR` (default `~/.config/figaro`) as before.

## The two environment variables

- `FIGARO_CONFIG_BASE`: a platform path list of read-only base directories, lowest first. `:` separates entries on Linux and macOS.
- `FIGARO_CONFIG_DIR`: the writable overlay. A home-mode wrapper sets both variables, in the session and in the daemon's unit; a base without `FIGARO_CONFIG_DIR` means read-only house mode.

With a nonempty base and no `FIGARO_CONFIG_DIR`, the daemon reads the base alone. This is the NixOS house-mode configuration. Config-writing CLI commands and `configure` refuse writes there and name the Nix source as the place to change them. The CLI also refuses a config write when the daemon belongs to another uid or its mode cannot be determined. It does not silently write a directory that daemon never reads. On Linux a write is also refused when the shell's `FIGARO_CONFIG_BASE` or `FIGARO_CONFIG_DIR` differs from the running daemon's, read from `/proc/<pid>/environ`. That check fails open: when no daemon pid is found, or its environment cannot be read, or the platform is not Linux, the write goes ahead and lands in the shell's overlay.

A figaro's local tools inherit the daemon's `FIGARO_CONFIG_BASE` and `FIGARO_CONFIG_DIR`, so a figaro CLI run from a local tool reads the daemon's layers and its config verbs pass the layer check. A tool in a sandbox box gets neither: host paths do not resolve inside the box. A figaro CLI there reads the flat default with no base, so on a home with a base it misses the base's outfits and its config verbs meet the layer check.

## Precedence

Lowest to highest:

1. Built-in defaults.
2. Each base directory, in list order.
3. `profiles/<config_profile>/` in each base, in list order.
4. The writable overlay (home mode only).
5. Existing environment overrides such as `FIGARO_TROUPE` and `FIGARO_OTLP_ENDPOINT`.

`config_profile` is read from the overlay, then the bases. A profile cannot select another profile. The name is one directory component.

`config.toml` and `providers/<name>.toml` merge recursively by table key. Scalars and arrays replace their lower-layer value. Outfits, skills and form templates resolve by name. A whole-file asset such as `credo.md` or `keys.toml` resolves to the highest layer holding it. The bundled `figaro` skill retains its existing name precedence.

When a config layer declares `authz.policy = "policy.toml"`, the relative path is resolved beside that layer's `config.toml`, not beside the overlay.

`[outfits] roots` cannot be combined with a base list: each config layer supplies its own `outfits/` root. A base with legacy `loadouts/` is refused.

## Writes and locks

Writers write the overlay. A writer follows a link and writes its target when the target is writable and outside the Nix store and every config base, even when that target is outside the overlay (a dotfiles repository, for instance); it refuses a target in the store, inside a base, or read-only. A writer refuses to change or delete a key whose effective value comes from a base and names its source file. Hand editing an unlocked overlay can shadow a base; a base is configuration, not a home-mode security boundary.

A base's `.locked`, or `outfits/.locked`, accepts one entry per line:

```
outfit:root
file:keys.toml
file:policy.toml
table:authz
provider:gateway
key:config_profile
```

A bare name remains an outfit lock. Outfit locks retain the existing ignore-and-report behavior for higher-root overlays. A locked config table, key, file or provider rejects its overlay at config load. `file:policy.toml` also locks `authz.policy`.

Provider secrets (`api_key`, `service_token`, `access_token`, `refresh_token`, and the headers `Authorization`, `Proxy-Authorization`, `Cookie`, `X-Api-Key`, `Api-Key`, `X-Goog-Api-Key` in `headers` or any `transport_headers` table) are refused in base files, and so is a troupe key under `troupes/`. `[oauth]` settings, `api_key_file` and `cred` name a credential without holding it and are allowed. `daemon.env` does not belong in a base.

## Reload

Reload is explicit: `figaro state outfit --refresh` reloads config. A change to a start-only setting is refused by name and needs a daemon restart. The store, memory, telemetry, daemon PATH, endpoint listeners, peers, troupe identity and issuer configuration are among these settings.

An outfit write or default-outfit change applies only that change to the running config. It does not apply unrelated hand edits waiting on disk. A refresh prepares policy and delegation changes before committing them or changing box endpoints.

## Migration

The Home Manager module renders declared outfits into a base link at `$XDG_DATA_HOME/figaro/base`. With declared outfits it exports `FIGARO_CONFIG_BASE` and `FIGARO_CONFIG_DIR` together to the session and to the user unit's `Environment`: a base without `FIGARO_CONFIG_DIR` is read-only house mode, so the session needs both. With no declared outfits the session gets neither and the unit names only its overlay. The unit restarts on a switch that changes it (`X-SwitchMethod=restart`), so the switch that moves outfits into the base also restarts the daemon with both variables. The module creates the overlay directory (mode 0700) before that restart, because a daemon told to read a `FIGARO_CONFIG_DIR` that does not exist refuses to start. `programs.figaro.restartOnSwitch` and `restartWait` are removed options; setting either fails evaluation.

Outfits linked one by one into the overlay (for example `~/.config/figaro/outfits/<name>.toml` pointing into the Nix store) keep working with no base: they load as before. A writer refuses a link into the store or to a read-only file, writes through a link to a writable file, and never replaces the link.

A sealed troupe login key lives at `$FIGARO_STATE_DIR/troupe/<name>/api.key`. A legacy `troupes/<name>.key` moves there on first load; a key already in state wins. Node keys already live in state.

An old binary does not understand `FIGARO_CONFIG_BASE`. Before downgrading, restore the previous config links or wrapper. Otherwise the old binary sees only the overlay. The troupe key move is one way. After any command that loaded a troupe, the sealed key is only in the state dir, and an old binary finds no key until it is moved back to `troupes/<name>.key`.
