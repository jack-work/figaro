# Config layers

A writable config directory can sit above read-only package directories. Nix is optional. Without `FIGARO_CONFIG_BASE`, figaro reads `FIGARO_CONFIG_DIR` (default `~/.config/figaro`) as before.

## The two environment variables

- `FIGARO_CONFIG_BASE`: a platform path list of read-only base directories, lowest first. `:` separates entries on Linux and macOS.
- `FIGARO_CONFIG_DIR`: the writable overlay. Set both variables in a home-mode wrapper and its daemon unit.

With a nonempty base and no `FIGARO_CONFIG_DIR`, the daemon reads the base alone. This is the NixOS house-mode configuration. Config-writing CLI commands and `configure` refuse writes there and name the Nix source as the place to change them. The CLI also refuses a config write when the daemon belongs to another uid or its mode cannot be determined. It does not silently write a directory that daemon never reads.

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

Writers only write the overlay. A writer refuses to change or delete a key whose effective value comes from a base and names its source file. Hand editing an unlocked overlay can shadow a base; a base is configuration, not a home-mode security boundary.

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

Provider secrets (`api_key`, `service_token`, `access_token`, `refresh_token`, `oauth`) are refused in base files. `api_key_file` and `cred` are credential references, not secret values, and are allowed. `daemon.env` does not belong in a base.

## Reload

Reload is explicit: `figaro state outfit --refresh` reloads config. A change to a start-only setting is refused by name and needs a daemon restart. The store, memory, telemetry, daemon PATH, door listeners, peers, troupe identity and issuer configuration are among these settings.

An outfit write or default-outfit change applies only that change to the running config. It does not apply unrelated hand edits waiting on disk. A refresh prepares policy and delegation changes before committing them or changing box doors.

## Migration

The Home Manager module renders declared outfits into a base link at `$XDG_DATA_HOME/figaro/base` and sets both variables for the session and the user unit. A daemon with declared outfits must have `restartOnSwitch = true` for the transition. The restart must happen in the same switch that removes the old per-file links. A failed or delayed restart is not a completed config migration.

A sealed troupe login key lives at `$FIGARO_STATE_DIR/troupe/<name>/api.key`. A legacy `troupes/<name>.key` moves there on first load; a key already in state wins. Node keys already live in state.

The Home Manager module creates the overlay directory (mode 0700) at activation, because a daemon told to read a `FIGARO_CONFIG_DIR` that does not exist refuses to start.

An old binary does not understand `FIGARO_CONFIG_BASE`. Before downgrading, restore the previous config links or wrapper. Otherwise the old binary sees only the overlay. The troupe key move is one way. After any command that loaded a troupe, the sealed key is only in the state dir, and an old binary finds no key until it is moved back to `troupes/<name>.key`.
