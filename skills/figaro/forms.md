---
name: forms
description: Getting started with figaro forms and roles: durable, versioned, forkable state with or without a figaro attached. Use when the user wants to track state in a form, make a role, bind a figaro from a form, or asks what @-prefixed ids are.
---

# Forms and roles: getting started

A **form** is durable, versioned, forkable state: a JSON tree with
history, stored in the same WAL a figaro's conversation lives in. A
figaro's form IS one. An id starting with `@` is an **unbound**
form: no figaro attached, and none ever will be: making a figaro from a
form *forks* it, and nothing in the system converts.

## The five gestures

```sh
fig form new -S name=deploys -j        # mint state → {"form_id":"@a1b2c3",…}
fig set --id @a1b2c3 status.phase canary   # write (or: fig at @a1b2c3; fig set …)
fig form @a1b2c3                       # read; `fig form listen @a1b2c3` to watch, `fig listen @a1b2c3` in the pager
fig bind @a1b2c3                       # birth a figaro from it (dormant; never rebinds your shell)
fig set --id @a1b2c3 target-aria <id>  # now it's a ROLE: fig send @a1b2c3 reaches the holder
```

## The mental model, three lines

    null form ── mint+patch ──▶ any form ── fork+patch ──▶ figaro

- **Nothing converts.** `fig new` itself is sugar: bind the
  daemon's *default form* (minted from your default outfit, reused so
  every figaro shares one rendered prefix, and one warm provider cache).
- **One id namespace.** A figaro is addressed by its bound form's id;
  the `@` sigil is how you tell the species apart. Attendance
  (`fig at`) is kind-agnostic, and unattended ≡ attending `null`.
- **Roles are duck-typed.** A form carrying `target-aria` is a role;
  verbs that need a figaro (`send`, `listen`) resolve it *at each
  invocation*: repoint the key and the next send reaches the successor.
  The `form` verbs (`fig form`, `fig form listen`) read the form itself,
  a role's included.

## What a figaro SEES of all this

Four species, one id namespace, and only one of them reaches your context
uninvited:

| species | what it is | how you see it |
|---|---|---|
| **bound form** | your own form | one `<system-reminder name="<key>">` per key, every turn |
| **unbound form** `@x` | free-standing state, no figaro | not at all, unless you study it |
| **studied form** | an unbound form, or another figaro's bound form, you observe | a `study` block when you begin, a `study:@x` (or `study:<id>`) block on each change |
| **role** | a form carrying `target-aria` | an ordinary form: visible only if you study it. `fig cast` studies it for you |

Every kind of form, these and the rest, is defined once in the
[glossary](reference/forms.md#glossary).

**On change** you get one `study:@x` block per user message, folded: several
patches inside one window arrive as a single block (`"changes":2`), and it
carries the value the key ENDS at, not the intermediate ones. A deleted source
arrives as `"exists":false`, its copy outlives it, so the history you were
shown still makes sense. Values are **not truncated**: a delta carries the
whole changed value, so keep studied values small if context matters.

**What configures it**

- `fig study @x` / `fig drop @x`, the subscription itself. It lives on your
  bound form as one entry per studied form, `runtime.studies.<id>`, which only
  the daemon writes: only the verbs change it.
- `fig study <me> <figaro> --keys comments` studies another figaro's bound
  form by its bare id, mirroring only keys at or under the listed prefixes
  (`system.study_keys.<id>.<key>.$` on your bound form, one path per key; a
  whole-form study is `**`; only the daemon writes them). Only the owner may
  study another figaro; anyone else hears "not found". A figaro cannot study
  itself, and `cast` still takes unbound forms only. Studying again with more
  keys adds them; to narrow the keys, drop and study again. A figaro that may
  read only part of a form studies only keys it may read, and is refused while
  it holds one it may not.
- `system.study_incantation` on **your own bound form**: `{onstudy, onupdate,
  ondrop}` (a bare string is `onstudy` alone), a sentence added to each event so a figaro is told what the change
  MEANS to it, not just what changed.
- Without `--keys` every key but `system.*` is mirrored.

**Recommended**: put a short primer in your **base outfit**, every key an
outfit sets becomes a reminder of that name, so every figaro you ever mint
inherits it. One key, a few lines, and no figaro has to be told twice.

## What refuses, and why

- `fig send @x` on a plain (non-role) form: *"@x is a form, not a
  figaro … bind it first."* Deliberate, a guard against accidental
  figaro creation.
- `fig bind null` mints a **naked figaro** that fails its first *turn*
  (not its mint) until you `fig set` a provider in: which works while
  it sleeps: patches to dormant figaros never wake them.
- `fig outfit reload` and `fig state outfit --refresh` flag the default form; the next `fig new` re-reads
  the outfit files and remints only if they changed (or the form was
  hand-patched). There is deliberately **no** `outfit write`: the files
  are one-way sources of truth.

## Where things show

`fig form log @a1b2c3 -k 'queue.*.state'`: how the form got here, one
line per change with when and who, read from the store; keep history out of
the form's own keys. It shows values later deleted until retention drops their
records (short history: 30 days, `system.retention.keep`), and a role under
its current name.

`fig form ls`: unbound forms (FORM, NAME, TARGET, AGE, PARENT), scoped to
what you attend. `fig ls`: figaros only; a form-born figaro shows its
`@form` in the OUTFIT column. `fig ls -g`: the whole genealogy as one
tree, form rows washed in the selection grey.

Deeper: [reference/forms.md](reference/forms.md) (all semantics, both
personas, including `fig study` and `fig cast`, which are built and
documented there), and [contributing/forms-design.md](contributing/forms-design.md)
plus [contributing/roles-design.md](contributing/roles-design.md) for the
design. The governing brief, `plans/forms-and-roles-v2.md`, lives in the
repository and does not ship with the binary.
