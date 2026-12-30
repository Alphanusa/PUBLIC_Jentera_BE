---
name: semantic-commits
description: >
  Standardize commit messages for clarity using the Conventional Commits
  specification. Produces structured commit messages of the form
  `type(scope): subject` with an optional body and footer. Use whenever you
  are writing, wording, or reviewing a git commit message, running
  `git commit`, preparing a changelog, or when the user says "semantic
  commit", "conventional commit", "commit message", or asks how to phrase a
  commit. Do NOT use for non-git prose.
argument-hint: "[type] [scope]"
license: MIT
---

# Semantic Commits

Write commit messages that follow the [Conventional Commits](https://www.conventionalcommits.org)
specification so history is scannable, filterable, and safe to drive
automated tooling (changelogs, SemVer bumps) from.

## Format

```
<type>(<scope>): <subject>

<body>

<footer>
```

- **type** — required. One of the types below.
- **scope** — optional. The area of the codebase affected, in parentheses
  (e.g. `api`, `auth`, `ui`, `deps`). Omit if it doesn't add clarity.
- **subject** — required. Imperative mood, lower case, no trailing period,
  ≤ 50 chars. "add", not "added"/"adds".
- **body** — optional. Explain *what* and *why*, not *how*. Wrap at ~72
  chars. Separate from subject with a blank line.
- **footer** — optional. `BREAKING CHANGE: <desc>` for incompatible changes,
  and issue references like `Closes #123`, `Refs #45`.

## Types

| Type | Use for |
|----------|---------|
| `feat` | A new feature (triggers a MINOR version bump) |
| `fix` | A bug fix (triggers a PATCH version bump) |
| `docs` | Documentation only |
| `style` | Formatting, whitespace, semicolons — no code-behavior change |
| `refactor` | Code change that neither fixes a bug nor adds a feature |
| `perf` | A change that improves performance |
| `test` | Adding or correcting tests |
| `build` | Build system or external dependencies (npm, go mod, docker) |
| `ci` | CI configuration and scripts |
| `chore` | Routine tasks, tooling, no production code change |
| `revert` | Reverts a previous commit |

## Breaking changes

Signal an incompatible change either way:

- Append `!` after the type/scope: `feat(api)!: drop v1 auth endpoints`
- And/or add a footer: `BREAKING CHANGE: v1 auth endpoints removed, use v2.`

A `BREAKING CHANGE` triggers a MAJOR version bump.

## Rules

1. Subject in the imperative, present tense, lower case, no period.
2. One logical change per commit — split unrelated changes.
3. Prefer a scope when it disambiguates; keep it short and consistent.
4. Use the body to justify non-obvious changes; reference issues in the footer.
5. Never invent new types — if nothing fits, it's usually `chore` or `refactor`.

## Examples

```
feat(auth): add refresh-token rotation

Rotate refresh tokens on every use and revoke the prior token to limit
replay windows.

Closes #218
```

```
fix(ui): prevent double submit on slow networks
```

```
refactor(db)!: rename users.email to users.email_address

BREAKING CHANGE: the `email` column is now `email_address`; update any
raw SQL and API consumers.
```

```
chore(deps): bump go.mod dependencies to latest patch
```
