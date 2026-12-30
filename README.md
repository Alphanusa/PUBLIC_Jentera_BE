# Template Backend

A Go backend template built with [Fiber](https://gofiber.io/) v3, PostgreSQL, and Redis.

## Features

- **Authentication** — JWT access tokens + hashed, rotating refresh tokens with per-device sessions
- **Email** — Email verification, password reset, and email change links sent through any SMTP server (Stalwart, Postfix, Amazon SES, Resend, and others), with a log sender for development; or no email at all (`MAIL_PROVIDER=none`)
- **Authorization** — Permission nodes in the style of LuckPerms: groups with inheritance, nodes given to users, wildcards, and denies, compiled into a bitset in the access token, so checking a request needs no database
- **Modular Monolith** — Domain modules (auth, user, master, template) split into controller / service / repository, wired through constructors (no globals)
- **CRUD Template** — Ready-to-use module pattern; `make new-module NAME=<name>` copies it, with tests, migration, routes, and API docs
- **Database Migration** — Goose-based SQL migrations grouped per module, merged via an embedded FS; each module owns its own PostgreSQL schema (`auth`, `user`, `master`, `template`)
- **Pagination** — Generic pagination with a created_at range filter
- **Validation** — Handlers read params, query, and body with `c.Bind()`, which checks the `validate` tags; failures are answered with per-field errors
- **API docs** — OpenAPI 3.1 spec in `api/openapi.yaml`, served as Swagger UI at `/docs` in development
- **Rate Limiting** — Per-route rate limiting backed by the cache, and a [lockout](#lockout) of login and sudo after 5 wrong passwords
- **Audit log** — Logins, sudo, sessions, account changes, and changes to users, groups, and permissions, with who, on whom, the client IP, user agent, and request ID; read through `GET /v1/audit/logs` and kept for `AUDIT_RETENTION_DAYS` (see [Audit log](#audit-log-v1audit))
- **Graceful Shutdown** — Signal-based clean shutdown
- **Redis Caching** — JSON and raw value caching helpers
- **Logging** — logfmt lines on stdout (`log/slog`), ready for Loki, including a per-request access log
- **Centrifugo** — Optional real-time messaging: connection and subscription tokens, per-namespace channel rules
- **Metrics** — Prometheus metrics on a separate port: HTTP requests per route, the DB pool, and the Go runtime
- **Production defaults** — DB pool and query timeout, HTTP timeouts, a deadline per request, security headers, locked migrations, a non-root Docker image with a health check
- **Object storage** — RustFS bundled in docker compose, with the bucket and its CORS rules created on start
- **CI** — GitHub Actions: build, `go test -race`, golangci-lint, E2E, Docker build, RustFS check, and OpenAPI lint; Dependabot opens weekly update PRs

## Prerequisites

- Go 1.27+
- PostgreSQL 15+
- Redis 7+

## Getting Started

### 1. Clone & Configure

```bash
cp .env.example .env
# Edit .env with your configuration. SECRET_KEY is required (32+ characters):
openssl rand -base64 48
```

Outside `APP_ENV=development` the API also needs a working email setup
(`MAIL_PROVIDER=smtp` with the [SMTP settings](#smtp-settings), `MAIL_FROM`, and an
https `FRONTEND_URL`) and refuses to start without it, unless it runs
[without email](#running-without-email) (`MAIL_PROVIDER=none`). For local work set
`APP_ENV=development`: the default `MAIL_PROVIDER=log` then writes the emails to the
log (see [Email](#email-verification-and-password-reset)).

Read [Security defaults](#security-defaults) before deploying anywhere other than your laptop.

### 2. Run with Docker Compose

```bash
cp docker-compose.example.yml docker-compose.yml
docker compose up -d
```

The compose file also runs RustFS for uploads, so set `S3_ACCESS_KEY` and
`S3_SECRET_KEY` in `.env` first (see [Uploads](#uploads-v1uploads)), or remove the
`rustfs` and `rustfs-init` services. PostgreSQL and Redis take their credentials from
`.env` too (`DB_USER`, `DB_PASSWORD`, `DB_NAME`, and `REDIS_PASSWORD` when set);
PostgreSQL applies them only when it creates its volume.

### 3. Run Locally

```bash
# Install dependencies
go mod download

# Run database migrations (the API also applies them at startup)
make run-migration ARGS=up

# Start the server
make run-api
```

## Project Structure

```
├── .github/workflows/      # CI
├── api/
│   ├── openapi.yaml        # OpenAPI 3.1 spec, embedded and served at /docs in development
│   └── modules/            # The spec of each generated module, merged into openapi.yaml at start
├── cmd/
│   ├── api/                # Entrypoint: opens DB, cache, S3, starts HTTP and metrics servers
│   ├── migration/          # Database migration CLI
│   ├── newmodule/          # make new-module generator
│   └── openapi/            # Prints the merged OpenAPI spec
├── db/
│   ├── migration.go        # Built-in modules' go:embed + migrationSources + RunMigrations
│   ├── merged_fs.go        # Merges each module's migration folder into one virtual dir
│   └── migrations/         # one PostgreSQL schema per module (see below)
│       ├── auth/           # schema "auth": sessions, groups, permission nodes, memberships, email tokens
│       ├── user/           # schema "user": users, default user seed
│       ├── master/         # schema "master": masters
│       ├── template/       # schema "template": templates
│       ├── uploads/        # schema "uploads": files
│       └── audit/          # schema "audit": the security audit log
├── internal/
│   ├── common/             # Shared infra & cross-cutting concerns
│   │   ├── (db, model, cache, env, s3, logger, pagination, error, centrifugo, mail, request)
│   │   ├── middleware/     # Generic middleware (rate limiter, access log, request timeout, request info, metrics)
│   │   ├── permission/     # Node catalog, resolver, and bitset
│   │   ├── pgtest/         # Repository tests against PostgreSQL (see Development)
│   │   └── types/          # Shared types, constants & response structs
│   ├── modules/            # Domain modules (the modular monolith core)
│   │   ├── auth/           # controller / service / repository / middleware (JWT, permissions)
│   │   ├── user/           # controller / service / repository
│   │   ├── master/         # controller / service / repository
│   │   ├── uploads/        # controller / service / repository (S3 presigned uploads)
│   │   ├── realtime/       # controller / service (Centrifugo tokens, channel rules)
│   │   ├── audit/          # controller / service / repository (security audit log)
│   │   └── template/       # controller / service / repository (sample module)
│   └── router/             # Builds every module (repository → service → controller) and its routes
├── Dockerfile
├── docker-compose.example.yml
├── Makefile
└── go.mod
```

Each module follows the same layering:

- **controller** — routes, request/response parsing & validation, error mapping (thin)
- **service** — business logic (no `fiber.Ctx`); returns domain results/errors
- **repository** — GORM model + DB queries (owns the module's tables)

Service and repository methods take `ctx context.Context` first, and the controller
passes `c.Context()`. A handler binds its input and hands the service the request
context:

```go
type PostTemplate struct {
	Value string `json:"value" validate:"required,max=100"` // max: the column is varchar(100)
}

router.Put("/:id", auth.Authenticate(), auth.Require("template.template.update"), func(c fiber.Ctx) error {
	var params types.ParamId // Id uuid.UUID `uri:"id" validate:"required"`
	if err := c.Bind().URI(&params); err != nil {
		return err
	}
	var body PostTemplate
	if err := c.Bind().Body(&body); err != nil {
		return err
	}
	template, err := svc.Update(c.Context(), params.Id, body.Value)
	if err != nil {
		return errorTemplateHandler.Handle(c, err)
	}
	return c.JSON(types.Response{Message: "Template updated successfully", Data: template})
})
```

`c.Bind().URI`, `Query`, and `Body` parse the input and check its `validate` tags
(`common.Validator`, the app's `StructValidator`). Return their error as is: the app's
error handler (`common.AppErrorHandler`) answers 400 `Validation error` with one entry
per field (`{"field": "value", "rule": "required"}`, named by the `json`, `query`, or
`uri` tag), or 400 `Failed to parse params`, `query`, or `body` for input that does
not parse. The `error` of that answer names the field (`invalid value for email`) or
says `malformed body`; the decoder's own message, which names Go types, is only sent
with `APP_ENV=development` and always logged. Give every string that is stored a
`max` that matches its column, so a longer one is a 400 instead of a database error
answered with 500.

In the repository, run every query with the context:

```go
func (r *Repository) FindByID(ctx context.Context, id uuid.UUID) (*Template, error) {
	var template Template
	if err := r.db.WithContext(ctx).Where("id = ?", id).First(&template).Error; err != nil {
		return nil, err
	}
	return &template, nil
}
```

To change a row, write only the columns that change, as the template module's
`Update` does with `Model(template).Select("value").Updates(template)`, and return
`gorm.ErrRecordNotFound` (404) when no row was updated. Do not use `Save`: it writes
back every column, undoing what another request changed meanwhile, and when its
`UPDATE` finds no row, because another request deleted it, it inserts the row again.

Every request gets a deadline (`REQUEST_TIMEOUT_SECONDS`). When it passes, queries,
S3 calls, and publishes made with the context stop and the request is answered 503.
Fiber does not cancel the context when the client disconnects. After a write that
cannot be undone, run the steps that must follow it with the context from
`common.Detach`, as `userservice.Create` does for the groups of a new user. That
context does not end with the request; it gets a fresh deadline of
`REQUEST_TIMEOUT_SECONDS` instead, so the steps finish but cannot hang forever:

```go
ctx, cancel := common.Detach(ctx)
defer cancel()
```

### Upgrading a module from Fiber v2

Modules created before the move to Fiber v3 need these changes:

- handlers take `fiber.Ctx` (an interface) instead of `*fiber.Ctx`;
- `commonmw.Validate[...]` and `utils.GetLocalsOrError` are gone: bind in the handler
  with `c.Bind()`, as above;
- struct tags `param:"..."` become `uri:"..."`;
- the `regexp` validation rule is gone; register it again in `common.NewValidator`
  if a module needs it;
- service and repository methods take `ctx context.Context` first, repositories use
  `r.db.WithContext(ctx)`, and `common.Paginate` takes `c.Context()` first;
- `Publisher.Publish` takes `ctx` first.

Dependencies are passed through constructors; there are no package-level globals for
the database, cache, or storage. `internal/router` builds each module once at startup:

```go
// internal/router/v1.go
templatecontroller.Register(router,
	templateservice.New(templaterepo.New(deps.DB), deps.Centrifugo), // repository → service
	auth, rt)                                                          // auth middleware, realtime rules
```

A service declares the small interfaces it needs in its own package (for example
`templateservice.Repository` and `Publisher`), so its tests pass fakes instead of a
database; see `internal/modules/template/service/template_test.go`. Configuration values
(token lifetimes, bucket name, ...) are passed to `New` as well; `common.ENV` is only
read in `cmd/`, `internal/router`, and `internal/common`.

### Database schemas

All modules share **one database** but each owns a dedicated **PostgreSQL schema**
named after the module (`auth`, `user`, `master`, `template`), instead of everything
living in `public`. Only Goose's `goose_db_version` table stays in `public`. Cross-module
references (e.g. `auth.sessions.user_id → "user".users.id`) use schema-qualified names.
No env change is needed — the same single-database connection is used; the schema is
selected per table, not via `search_path`.

Two things wire a table to its schema:

- **Migration SQL** creates the schema and qualifies the table, e.g.
  `CREATE SCHEMA IF NOT EXISTS auth;` then `CREATE TABLE auth.sessions (...)`.
  (`"user"` is a reserved word, so it must be quoted: `CREATE SCHEMA IF NOT EXISTS "user";`.)
- **GORM model** declares `func (T) TableName() string { return "<module>.<table>" }`.
  GORM quotes each segment automatically (`"auth"."sessions"`), so return it unquoted.

Adding a module:

```bash
make new-module NAME=product
```

This copies the template module (controller, and service and repository with their tests) to
`internal/modules/product`, writes `db/migrations/product/<timestamp>_create_products_table.sql`
for the `"product".products` table, and documents the routes in
`api/modules/product.yaml`, which the API merges into `api/openapi.yaml` at start. The
module registers itself from two more new files: `db/migrations_product.go` embeds its
migrations, and `internal/router/module_product.go` adds its permission nodes and
routes. Each does so from an `init` function that appends to a list
(`migrationSources` in `db`, `modules` in `internal/router`), which the API reads at
start. The generator only adds files and changes none, so two branches that each add
a module do not conflict. (If both ran it in the same second, their migrations share a
version and goose refuses to start; rename one file's timestamp.) The routes check the permission nodes
`product.product.read/create/update/delete`, which are added to the catalog; the
`admin` group has them, and other groups get them through the
[permission API](#permissions). Rename the `Value` field and
the `value` column to what the module stores, then start the API (it migrates on
start). The routes are under `/v1/product`.

To do it by hand: create `internal/modules/<name>/{controller,service,repository}`,
add `db/migrations/<name>/` with at least one `.sql` file that starts with
`CREATE SCHEMA IF NOT EXISTS <name>;` and creates schema-qualified tables, give each
GORM model a `TableName()` returning `"<name>.<table>"`, add the folder to
`migrationSources` in `db/migration.go`, then build and register the module in
`internal/router/v1.go` and document its routes in `api/openapi.yaml`. Or write the
files the generator would.

## API Endpoints

The full contract, with request and response schemas, is in
[`api/openapi.yaml`](api/openapi.yaml) (OpenAPI 3.1). Each module made by
`make new-module` keeps its part in `api/modules/<name>.yaml`, which the API adds to
`openapi.yaml` at its `new-module:` markers when it starts (see
[`api/modules`](api/modules/README.md)). With `APP_ENV=development` the API serves the
merged spec as Swagger UI at [`/docs`](http://localhost:8080/docs) and as a file at
`/docs/openapi.yaml`, ready for client generators; in production both answer 404.
A test in `internal/router` fails when a route is missing from the spec or the spec
lists a route that no longer exists, so add the operation to `api/openapi.yaml`, or
to the module's file, when you add a route. Lint it with
`npx @redocly/cli lint api/openapi.yaml`; CI lints the merged spec, which
`go run ./cmd/openapi` prints.

Every JSON key, in request bodies, responses, and query parameters, is snake_case
(`access_token`, `created_at`, `filter_date_start`). `deleted_at` is never returned.
New ids are UUIDv7, so they sort in creation order.

A request that fails validation gets 400 with one entry per invalid field, named as
the client sends it:

```json
{
  "message": "Validation error",
  "errors": [
    { "field": "email", "rule": "required" },
    { "field": "password", "rule": "min", "param": "8" },
    { "field": "parts[1].etag", "rule": "required" }
  ]
}
```

### Auth (`/v1/auth`)

| Method | Path                         | Auth | Description |
|--------|------------------------------|------|-------------|
| POST   | `/register`                  | No   | Register new user. **Only registered when `AUTH_ALLOW_REGISTER=true`**, otherwise 404 |
| POST   | `/login`                     | No   | Login → `access_token` + `refresh_token`. Unknown email and wrong password both answer 401; 5 of them lock the email (see [Lockout](#lockout)) |
| POST   | `/refresh`                   | No   | Rotate: returns a new `access_token` **and a new `refresh_token`**; the old refresh token stops working |
| POST   | `/logout`                    | No   | End the session of the given `refresh_token` |
| POST   | `/logout-all`                | Yes  | End every session of the current user (needs [sudo](#sudo)) |
| POST   | `/sudo`                      | Yes  | Confirm the password for sensitive actions (see [Sudo](#sudo)) |
| GET    | `/devices`                   | Yes  | List the current user's active sessions |
| DELETE | `/devices/:id`               | Yes  | End one of the current user's sessions (404 for another user's session) |
| PUT    | `/change-password`           | Yes  | Change password. Add `?logout=true` to also end every session, including the current one |
| POST   | `/change-email`              | Yes  | Change the current user's `email` through a link to the new address (needs [sudo](#sudo), see [Changing your own email](#changing-your-own-email)) |
| POST   | `/verify-email`              | No   | Confirm the email address with the `token` of its link (see [Email](#email-verification-and-password-reset)) |
| POST   | `/verify-email/resend`       | No   | Send a new verification link to `email`. Always 202 |
| POST   | `/forgot-password`           | No   | Send a password reset link to `email`. Always 202 |
| POST   | `/reset-password`            | No   | Set a new `password` with the `token` of a reset link; ends every session of the user |
| POST   | `/confirm-email`             | No   | Make the new address of an email change the user's email, with the `token` of its link |
| GET    | `/me`                        | Yes  | Get current user info and `permissions`, the nodes their access token allows |

`/register`, `/login`, and the five public email endpoints share a limit of 10 requests
per minute per client IP. With `MAIL_PROVIDER=none` those five are not registered (404).
Access tokens are not checked against the session table, so after a logout, a
user's own password change, or a password reset an already-issued access token
stays valid until it expires (`ACCESS_TOKEN_DURATION_MINUTES`, default 15), except for
actions that need [sudo](#sudo), which check the session. Deleting
a user and an admin replacing a user's password are different: they raise the
permission version, so that user's access tokens stop working within
`PERMISSION_VERSION_TTL_SECONDS` (see [Permissions](#permissions)).

### Permissions

Access is granted with permission nodes, in the style of the Minecraft plugin
LuckPerms. A node is `<module>.<resource>.<action>` (at least three segments, lower
case), such as `user.user.create`. Each module declares the nodes it checks, with a
description, and its routes require them:

```go
// internal/modules/template/controller/template.go
var Nodes = []permission.Node{
	{Name: "template.template.read", Description: "List and read templates"},
	...
}

router.Post("/", auth.Authenticate(), auth.Require("template.template.create"), ...)
```

`internal/router/v1.go` builds the catalog from every module's `Nodes`. A node that
`Require` names but no module declares makes the API panic at startup, so a typo
cannot ship. In a handler, `authmw.Permissions(c).Has("user.user.read")` checks a
node without refusing the request.

**Who has what.** Nodes are given to **groups** and directly to **users**; a node with
`value: false` denies it. A group can inherit the nodes of **parent groups**. Wildcards
are allowed at the end: `*`, `template.*`, `template.template.*`. For each node, the
first rule that decides it wins:

1. The most specific grant: `template.template.delete`, then `template.template.*`,
   then `template.*`, then `*`.
2. Among grants of the same node or wildcard, the closest to the user: the user's own
   nodes, then the user's groups, then their parents, and so on.
3. At the same distance, a deny beats an allow.
4. Without a matching grant, the node is denied.

**Grants that expire.** A user's membership in a group and a node given to a user
directly can carry an `expires_at` (RFC 3339, in the future); without one they are
permanent. A group's own nodes and parents do not expire. From `expires_at` on, the
grant has no effect and is no longer listed; its row stays in the database until the
user's list is replaced or the hourly cleanup removes it (see
[Cleanup](#cleanup)). An access token lives no longer than the user's first grant
that expires: its lifetime is the shorter of `ACCESS_TOKEN_DURATION_MINUTES` and the
time left until that `expires_at`. The client then refreshes as for any expired
token and gets permissions without the grant. The permission version does not
change, so other users do not have to refresh.

Two groups are built in. **`admin`** holds `*`; it cannot be deleted, renamed,
changed, or given parents, and it always keeps a permanent member: the last one
cannot leave it, give their membership an expiry, or be deleted (members whose
membership expires do not count). Its members hold every node, whatever denies
them one (the rules above do not apply to them): a role that may manage users
cannot strip an admin with a deny, and an admin who denies themselves a node by
mistake keeps it. **`default`** holds
`user.user.list`, `master.master.read`, and `template.template.read`; new users join it
unless `POST /v1/user` gives `group_ids`. The seeded admin is in `admin`.

**How a request is checked.** At login and refresh, the API resolves the user's
permissions from the database into a bitset (one bit per catalog node) and puts it in
the access token, with the permission version (`pv`) and a hash of the catalog
(`pc`). A request then costs a signature check, two comparisons with values in
memory, and a bit lookup: no database. Every permission change raises the version in
the database; each instance reads it at most every `PERMISSION_VERSION_TTL_SECONDS`
(default 5) and at once after its own changes. A token built from an older version
gets:

```json
{ "message": "Unauthorized", "error": "permissions_changed" }
```

with status 401. The client handles it like an expired access token: call
`POST /v1/auth/refresh` and retry. Every change makes every user refresh once.

A token built with another catalog comes from an instance that runs another version
of the API, during a rolling deploy that adds or removes nodes. Its bits mean nothing
to this instance, so the instance reads the user's permissions from the database for
that request instead of refusing the token; the version is checked as for any token.
The result is not cached: until it is refreshed, such a token costs three extra
queries per request (the version, the nearest grant expiry, and the grants), for at
most `ACCESS_TOKEN_DURATION_MINUTES`. Tokens of the instance's own catalog cost none.

When an instance cannot read the version (the database is down), it keeps using the
last version it read rather than refusing every request, so a permission change made
meanwhile takes effect only once the database answers again.

**Managing permissions** (`/v1/auth`). Every change needs [sudo](#sudo):

| Method | Path                       | Needs              | Description |
|--------|----------------------------|--------------------|-------------|
| GET    | `/permissions`             | `auth.group.read`  | The catalog: every node with its description |
| GET    | `/groups`                  | `auth.group.read`  | Every group with its nodes and `parent_ids` |
| POST   | `/groups`                  | `auth.group.create`| Create a group (`name`, `description`) |
| GET    | `/groups/:id`              | `auth.group.read`  | One group |
| PUT    | `/groups/:id`              | `auth.group.update`| Rename or describe a group (built-in groups keep their names) |
| DELETE | `/groups/:id`              | `auth.group.delete`| Delete a group; its members lose its nodes |
| PUT    | `/groups/:id/permissions`  | `auth.group.update`| Replace the group's nodes: `{"permissions": [{"node": "template.*", "value": true}]}` |
| PUT    | `/groups/:id/parents`      | `auth.group.update`| Replace the groups it inherits from: `{"parent_ids": [...]}` |
| GET    | `/users/:id/permissions`   | `auth.user.read`   | A user's `groups` and own `permissions`, each with `expires_at` (`null`: permanent), and `effective` nodes |
| PUT    | `/users/:id/permissions`   | `auth.user.update` | Replace the user's own nodes: `{"permissions": [{"node": "template.*", "value": true, "expires_at": "2026-12-31T17:00:00Z"}]}`; `expires_at` is optional |
| PUT    | `/users/:id/groups`        | `auth.user.update` | Replace the user's groups: `{"groups": [{"id": "...", "expires_at": null}]}`; `expires_at` is optional |
| DELETE | `/users/:id/lockout`       | `auth.user.update` | Lift the user's login and sudo locks (see [Lockout](#lockout)) |

`PUT /users/:id/groups` used to take `{"group_ids": [...]}`. A body without `groups`
is now a 400 (rule `required`), so an old client cannot take a user out of every
group by mistake. `POST /v1/user` still takes `group_ids`, for permanent memberships.
In the same way, `PUT /users/:id/permissions` and `PUT /groups/:id/permissions`
without `permissions`, and `PUT /groups/:id/parents` without `parent_ids` (`{}` or a
misspelled key), are a 400 with rule `required` rather than clearing the list; send
an empty list (`{"permissions": []}`, `{"parent_ids": []}`) to clear it.

**Nobody grants beyond their own permissions** (as in Kubernetes RBAC), so these
nodes can be delegated, for example to an HR group that manages users but cannot
make admins. A change is refused with 403 `exceeds_own_permissions` (the message
names the node) when the caller does not hold:

- every node added, removed, or flipped in a group's or user's nodes, or given
  another expiry in a user's nodes (a wildcard counts every node it matches, and
  removing a deny counts like adding an allow);
- every node of a group (and its parents) that a user joins, leaves, or gets another
  membership expiry for, a group gains
  or loses as a parent, a deleted group, or a new user is created in (`group_ids`, or
  `default` without them: the creator sets the new user's password);
- every permission of a user whose password or email they replace, whom they
  delete, or whose login and sudo they unlock.

**Nor for longer than they hold them**, so a grant never outlasts the access of
whoever gave it. A change has an effect until the later of the grant's
`expires_at` before and after it, and the caller must hold each node it touches
until then; a permanent grant, or one that was permanent, needs the caller to hold
the node for good. A group's nodes and parents never expire, so only those who hold
the nodes for good can change them, delete the group, or create a user in it
(`group_ids` are permanent memberships). Replacing a user's password or email,
deleting them, or unlocking them needs the caller to hold what the user holds for
as long as the user holds it. So someone in the `admin` group until tomorrow can
make others admins until tomorrow, but cannot make anyone, themselves included, an
admin for good. The refusal is the same 403 `exceeds_own_permissions`; its message
says `for longer than you have it` (or `for longer than you do`).

Permanent members of the `admin` group hold every node for good, so they pass every
check. A `*` given through another group, or to the user directly, is an ordinary
grant: denies still apply to it, so its holder passes only for the nodes it still
allows. The `PUT` endpoints replace a whole list; if that list changed since the
caller read it, they answer 409 (reload and try again), so a change is never checked
against an outdated list. Deleting a group does the same with the nodes its members
lose (the group's and its parents').

A node outside the catalog, or a wildcard that matches none, is a 400 with rule
`permission_node`. An `expires_at` that is not in the future is a 400 with rule
`gt`, and a group named twice in a user's groups one with rule `unique`. Parents that would make a group inherit from itself are a 400 with
rule `acyclic`, and a chain of more than 16 groups one with rule `max_depth`.

### Sudo

Sensitive actions ask for the password again, like GitHub's sudo mode, so a
misclick or someone at an unattended screen cannot do them. Sudo grants nothing: the
action still needs its permission node, and a user without it is refused (403
`Forbidden`) before being asked for a password. The actions are:

- every change through the [permission API](#permissions) (groups, their nodes and
  parents, users' groups and nodes);
- `DELETE /v1/user/:id`, and `PUT /v1/user/:id` when it replaces the password or
  changes the email;
- `DELETE /v1/auth/users/:id/lockout`;
- `POST /v1/auth/logout-all` and `POST /v1/auth/change-email`.

Without a recent confirmation they answer:

```json
{ "message": "Confirm your password to continue", "error": "sudo_required" }
```

with status 403. The client asks for the password, calls
`POST /v1/auth/sudo` with `{"password": "..."}`, and retries with the `access_token`
it returns. The confirmation lasts `SUDO_DURATION_MINUTES` (default 15, until
`sudo_expires_at`). It is stored on the session, so access tokens refreshed from the
same session keep it, including after a 401 `permissions_changed`; each token carries
it as the `sudo_exp` claim. A sudo action also checks the session in the database (one
query, only for tokens that carry sudo), so sudo ends with the session: after a
logout, `POST /v1/auth/logout-all`, revoking the device, or a password reset, an access
token issued before keeps working until it expires, but its sudo actions answer 403
`sudo_required`. A wrong password is a 401, and 5 of them lock sudo for 15 minutes
(see [Lockout](#lockout)).

### Lockout

Wrong passwords are counted in the cache (`CACHE_PROVIDER`), so a password cannot be
guessed by spreading attempts over many IPs:

| Counted                                                                                                | Per                         | Lock answer          |
|--------------------------------------------------------------------------------------------------------|-----------------------------|----------------------|
| `POST /v1/auth/login` with a wrong password or an unknown email                                        | email (trimmed, lower case) | 429 `account_locked` |
| `POST /v1/auth/sudo` with a wrong password, `PUT /v1/auth/change-password` with a wrong `old_password` | user                        | 429 `sudo_locked`    |

The 5th failure within 15 minutes locks for 15 minutes. While locked, the endpoint
answers 429 even for the right password, which is not checked, and `Retry-After` gives
the seconds left:

```http
HTTP/1.1 429 Too Many Requests
Retry-After: 900

{ "message": "Too many failed logins, try again later", "error": "account_locked" }
```

An attempt is counted before its password is checked, so requests sent in parallel get
no more than 5 checks either; the others answer 429 at once, with `Retry-After: 1` and
without locking. If the 5 being checked had wrong passwords, the 5th of them locks;
if one was right, the count starts over, and a 5th failure answered after it no longer
locks. So parallel logins with the right password never lock an account, and the
owner who just logged in is not locked out by a wrong attempt sent at the same time.

A right password resets the count. Unknown emails are counted and locked like existing
ones, so a lock does not tell whether an account exists. An attempt that fails on the
database before its password is checked (a 500) is not counted. A sudo lock ends no session
and does not block login; sudo and change-password share one count. The limit of 10
requests per minute per IP on `/register` and `/login` stays. The numbers are constants
in `internal/modules/auth/service/lockout.go`.

Anyone who knows an email can keep its login locked by sending wrong passwords (at
least 5 per 15 minutes). Sessions that are already open keep working, so this only
keeps out a user who is logged out.

In the same way, whoever holds a stolen session can keep that user's sudo and
change-password locked by sending 5 wrong passwords every 15 minutes. As
`POST /v1/auth/logout-all` needs sudo, the user recovers through the device list:
`GET /v1/auth/devices`, then `DELETE /v1/auth/devices/:id` for the session they do not
recognize, which needs no sudo. That session can no longer be refreshed, and its last
access token works only until it expires (`ACCESS_TOKEN_DURATION_MINUTES`, default 15).
After that, no new attempts arrive and the lock runs out within 15 minutes.

**Unlocking.** An admin can end both locks of a user at once with
`DELETE /v1/auth/users/:id/lockout`. It needs `auth.user.update` and [sudo](#sudo), and,
as for replacing the user's password, the caller must hold every permission of the user
(403 `exceeds_own_permissions` otherwise). It lifts the login lock of the user's current
email and the user's sudo lock, and forgets the failures counted for both; an unknown
user is a 404. It does not stop someone who keeps sending wrong passwords from locking
the user again.

**Several instances.** With `CACHE_PROVIDER=memory` each instance counts on its own: N
instances allow N × 5 attempts per window, and a lock only holds on the instance that
set it. An unlock likewise only clears the counts and locks of the instance that serves
it. Use `CACHE_PROVIDER=redis` in production whenever more than one instance runs.
A cache error does not refuse a login or sudo: it is logged and the attempt goes ahead
unlocked, as with the rate limit.

**In the frontend.** Tell the 429s apart by `error`:

- `account_locked` (login): show that login is locked for this email and when it can be
  tried again (now + `Retry-After` seconds). Do not retry automatically.
- `sudo_locked` (sudo, change-password): close the password prompt and show the same
  wait. The user stays logged in; only actions that need [sudo](#sudo) and changing the
  password wait.
- Any other 429 on `/login` (`error: Please try again later`, no `Retry-After`) is the
  per-IP rate limit: wait a minute.

`Retry-After` is listed in `Access-Control-Expose-Headers`, so a browser frontend on
another origin can read it.

### Email verification and password reset

A user must confirm their email address before they can log in. Registering, being
created by an admin (`POST /v1/user`), and an admin changing the user's email
(`PUT /v1/user/:id`) each send a link to `FRONTEND_URL/verify-email?token=...`; for
users created by an admin it is also the invitation. Until the user opens it, a login
with the right password answers 403:

```json
{ "message": "Verify your email address to log in", "error": "email_not_verified" }
```

A wrong password still answers 401, so the 403 tells nothing to someone without the
password. When an admin changes the email, the user's sessions stop refreshing (401,
as for an invalid refresh token), so the client goes back to login and gets the 403
until the user opens the link sent to the new address. The frontend page at `/verify-email` posts the token to
`POST /v1/auth/verify-email`, and offers `POST /v1/auth/verify-email/resend` for a
new link. `POST /v1/auth/forgot-password` sends a link to
`FRONTEND_URL/reset-password?token=...`; that page posts the token with the new
password to `POST /v1/auth/reset-password`, which sets the password, marks the email
verified (the link proved the address), and ends every session of the user, so none
of them can be refreshed. Like a user's own password change, it leaves the permission
version alone, so access tokens issued before the reset work until they expire
(`ACCESS_TOKEN_DURATION_MINUTES`). Raising it would make every client of every user
refresh, as often as anyone can ask for a reset link.

- **Links** work once and expire after `EMAIL_VERIFY_TOKEN_HOURS` (default 72) or
  `PASSWORD_RESET_TOKEN_MINUTES` (default 60). A new link replaces the user's older
  links of the same kind, and changing the email deletes all of the user's links, so
  none comes back if the user gets an old address back. A user gets at most one link
  of each kind per minute: a resend or forgot-password within that minute still
  answers 202 but sends nothing, so nobody can flood an inbox or keep replacing the
  newest link. An unusable link answers 400 `invalid_token`. Like refresh tokens, the
  tokens are random and stored only as a SHA-256 hash (`auth.email_tokens`); used and
  expired ones are removed by the hourly [cleanup](#cleanup).
- **No account enumeration.** `/verify-email/resend` and `/forgot-password` always
  answer 202 with the same body and do their work after answering, so neither the
  body nor the timing tells whether an email has an account or is verified. One
  exception is deliberate: `POST /v1/auth/change-email` answers 409 for an address
  another account uses, so a signed-in user who passed [sudo](#sudo) can learn that the
  address has an account, as an admin can through `PUT /v1/user/:id`.
- **Sending.** `MAIL_PROVIDER=smtp` sends through an SMTP server, from `MAIL_FROM`
  (see [SMTP settings](#smtp-settings)).
  `MAIL_PROVIDER=log`, the default, sends nothing: it writes each email, link
  included, to the log as one line, and only works with `APP_ENV=development`.
  Outside development the API refuses to start unless SMTP is configured or the API
  runs [without email](#running-without-email).
  `FRONTEND_URL` must be an absolute URL without query or fragment (https outside
  development), and both lifetimes more than 0, or the API refuses to start. Every email is sent in the background, after the answer, so a slow
  provider delays no request. A failed send does not fail the registration or the
  user creation; it is logged, and the user asks for a new link.
- **Texts** are English and live in code, in
  `internal/modules/auth/service/email.go` (`verifyEmailMessage`,
  `resetPasswordMessage`, `confirmEmailMessage`, `emailChangeNotice`); change them there. The sender is the `common.Mailer`
  interface (`internal/common/mail.go`), so another provider is one more
  implementation.
- **Existing users** are marked verified by the migration that adds
  `users.email_verified_at`, the seeded admin included. Users a derived project inserts
  with SQL need `email_verified_at` set to log in.

#### Changing your own email

A logged-in user changes their email with `POST /v1/auth/change-email`
`{"email": "new@example.com"}`, which needs [sudo](#sudo). The current email (in any
letter case) is a 400 with rule `not_current`, and an email another user has a 409.
Otherwise the answer is 202, and in the background:

- the new address gets a link to `FRONTEND_URL/confirm-email?token=...`, which works
  once, for `EMAIL_VERIFY_TOKEN_HOURS`, and replaces the user's earlier change links;
- the current address gets a notice that names the new one masked (`b***@example.com`)
  and tells the user to change their password and remove the devices they do not
  recognize if the change was not theirs.

The email stays as it is until the frontend page at `/confirm-email` posts the token to
`POST /v1/auth/confirm-email`. That makes the new address the user's email, verified,
and drops the user's other links; sessions keep working. If another user took the
address in between, it answers 409. As with the other links, a user gets at most one
change link per minute: a request within that minute answers 202 and sends neither
email.

The link belongs to the session that asked for it, and stops working (400
`invalid_token`) once that session ends: a logout, `POST /v1/auth/logout-all`, revoking
the device, a password reset, `PUT /v1/auth/change-password?logout=true`, or the
hourly [cleanup](#cleanup) of the expired session. So a user who recovers their
account also ends an email change asked for from a stolen session. Change links sent
before links were tied to their session (before migration `20261117150000`) no longer
work either; the user asks for a new one.

#### Running without email

Set `MAIL_PROVIDER=none` for a deployment that sends no email, in any `APP_ENV`. It is
never the default. `FRONTEND_URL` and the link lifetimes are then not needed, and:

- users created by register or by an admin are verified at once, and an admin changing
  a user's email keeps the verification as it is;
- login and refresh do not check verification at all, so users left unverified before
  the switch can log in;
- `/verify-email`, `/verify-email/resend`, `/forgot-password`, `/reset-password`, and
  `/confirm-email` are not registered and answer 404, like `/register` when it is off;
- `POST /v1/auth/change-email` changes the email at once and answers 200, with no link
  and no notice.

Without the reset link, a user who forgets their password needs an admin to set a new
one (`PUT /v1/user/:id`). Everything else works as with email.

Switching from `none` back to `smtp` keeps every user verified, including the
addresses set while email was off, which nobody confirmed. If that matters, clear
`email_verified_at` for those users when switching (for example, those created or given
a new email since the switch to `none`); they then get the 403 `email_not_verified` at
login and can ask for a link with `POST /v1/auth/verify-email/resend`.

#### SMTP settings

`MAIL_PROVIDER=smtp` works with any SMTP server: a server of your own such as
[Stalwart](https://stalw.art) or Postfix, or a sending service such as Resend, Amazon
SES, or Mailgun. It opens one connection per email and gives up after 10 seconds.

| Variable | Default | Description |
|----------|---------|-------------|
| `SMTP_HOST` | | The server's host name. Required. |
| `SMTP_PORT` | `587` | The submission port. |
| `SMTP_USERNAME`, `SMTP_PASSWORD` | | The login. Set both, or leave both empty for a relay that needs no login. |
| `SMTP_TLS` | (empty) | Empty: TLS from the first byte on port 465, STARTTLS on any other port. `tls` or `starttls` forces a mode for an unusual port; `none` turns encryption off. |
| `MAIL_FROM` | | The sender, such as `App <noreply@example.com>`. Required. |

- **Encryption is required by default.** On a port other than 465 the API refuses to
  log in or send when the server does not offer STARTTLS; the failed send is logged.
  The server's certificate is always verified against `SMTP_HOST`; for a certificate
  from your own CA, add it with `SSL_CERT_FILE`. `SMTP_TLS=none` is for a server on a
  private network, such as a mail server in the same Docker network, or Mailpit in
  development. With a login to another machine, the API logs a warning at start,
  because the password then crosses the network unencrypted.
- **Login** uses PLAIN, or LOGIN when the server offers only LOGIN (Microsoft 365, for
  one). A server that offers neither is refused without sending the password.
- **The emails** have a text and an HTML version (`multipart/alternative`).

Examples:

```bash
# Stalwart: its submission listener is port 465 (TLS). Create an account for the
# sender; Stalwart only lets an account send from its own addresses.
MAIL_PROVIDER=smtp SMTP_HOST=mail.example.com SMTP_PORT=465
SMTP_USERNAME=noreply@example.com SMTP_PASSWORD=... MAIL_FROM="App <noreply@example.com>"

# Resend: the API key is the password; the sender's domain must be verified in Resend.
MAIL_PROVIDER=smtp SMTP_HOST=smtp.resend.com SMTP_PORT=465
SMTP_USERNAME=resend SMTP_PASSWORD=re_... MAIL_FROM="App <noreply@example.com>"

# Mailpit in development (https://mailpit.axllent.org): catches every email in a web UI.
MAIL_PROVIDER=smtp SMTP_HOST=localhost SMTP_PORT=1025 SMTP_TLS=none MAIL_FROM=app@localhost
```

**Moving from `MAIL_PROVIDER=resend`.** The Resend API sender was removed; a
deployment that still sets `MAIL_PROVIDER=resend` refuses to start and names the
settings to use instead. Use the Resend example above, with the old `RESEND_API_KEY` as
`SMTP_PASSWORD`, and delete `RESEND_API_KEY`. If your host blocks the usual SMTP ports,
Resend also listens on 2465 (`SMTP_TLS=tls`) and 2587.

**Running your own mail server.** Mail from a server of your own lands in spam, or is
refused, unless the sending domain has SPF, DKIM, and DMARC records, the server's IP
address has a reverse DNS (PTR) name that matches, and the network lets the server
connect out on port 25. Office and home connections often lack the PTR record or block
port 25; there, let the server relay through a sending service (a smarthost), or run it
on a host that allows both.

### User (`/v1/user`)

| Method | Path    | Needs              | Description    |
|--------|---------|--------------------|----------------|
| GET    | `/`     | `user.user.list`   | List users. With `user.user.read`, full records; otherwise only `id` and `name` |
| POST   | `/`     | `user.user.create` | Create user. `group_ids` (optional) are the groups to join; empty means `default`. The user gets a [verification link](#email-verification-and-password-reset) as invitation |
| GET    | `/:id`  | `user.user.list`   | Get user by ID (same visibility rule as the list) |
| PUT    | `/:id`  | `user.user.update` | Update name and email. Setting `password` ends all of that user's sessions. A new email must be [verified](#email-verification-and-password-reset) again. Replacing the password or changing the email needs [sudo](#sudo) |
| DELETE | `/:id`  | `user.user.delete` | Delete user (soft delete), their groups and nodes, and end all their sessions. Their [uploads](#uploads-v1uploads) are removed by the hourly uploads job. Needs [sudo](#sudo) |

Groups and nodes of an existing user are set through the
[permission API](#permissions).

Emails are stored lower-case and compared case-insensitively. They are unique among
active users only, so the email of a deleted user can be used again.

### Master (`/v1/master`)

| Method | Path               | Needs                  | Description           |
|--------|--------------------|------------------------|-----------------------|
| POST   | `/:category`       | `master.master.create` | Create master data    |
| GET    | `/:category`       | `master.master.read`   | List by category, sorted by value |
| GET    | `/:category/:id`   | `master.master.read`   | Get by category & ID  |
| PUT    | `/:category/:id`   | `master.master.update` | Update master data    |
| DELETE | `/:category/:id`   | `master.master.delete` | Delete master data    |

`category` is `agency`, `room`, or `building`; a master looked up under another
category answers 404.

### Uploads (`/v1/uploads`)

Direct-to-S3 uploads using presigned URLs, for any S3-compatible store (AWS S3,
RustFS, ...). Uploads stay disabled until `S3_ENDPOINT` is set;
`docker-compose.example.yml` bundles [RustFS](https://rustfs.com/) and points the app
at it (see Bucket setup below). Uploads have no permission nodes: each user only sees
and changes their own files. The backend never receives the file bytes — it
only signs URLs and tracks metadata. Small files (≤ 8 MB) use a single presigned `PUT`;
larger files use **S3 multipart upload** (8 MB parts), so a failed chunk retries on
its own without restarting the whole file.

| Method | Path             | Auth | Description                                         |
|--------|------------------|------|-----------------------------------------------------|
| POST   | `/`              | Yes  | Initiate upload (`filename`, `content_type`, `purpose`, `size`) → strategy + presigned URL(s) |
| POST   | `/:id/sign`      | Yes  | Presign specific multipart parts, numbered 1..N, at most N per request (also used on retry) |
| POST   | `/:id/complete`  | Yes  | Complete the upload. Multipart: `parts` = every `{part_number, etag}` from 1..N |
| GET    | `/`              | Yes  | List current user's uploads (paginated)             |
| GET    | `/:id`           | Yes  | Metadata + presigned GET download URL               |
| DELETE | `/:id`           | Yes  | Abort/delete object + soft-delete record            |

**Purposes.** Every upload declares a `purpose` whose rule limits the size and content
type. The rules live in one map in
[`internal/modules/uploads/service/purpose.go`](internal/modules/uploads/service/purpose.go);
edit it to add or change purposes.

| Purpose    | Max size | Content types |
|------------|----------|---------------|
| `document` | 100 MB   | PDF, Microsoft Office, OpenDocument, `text/plain`, `text/csv` |
| `image`    | 10 MB    | JPEG, PNG, GIF, WebP, HEIC/HEIF |
| `video`    | 5 GB     | `video/*` |

Types that can run scripts when opened in a browser (`text/html`, `image/svg+xml`)
are deliberately not allowed, because downloads serve files as stored.

The presigned URLs sign `Content-Length` (and the single `PUT` also `Content-Type`),
so the store rejects a body of another size; the frontend must send exactly the
declared size and content type. `complete` checks the stored object again: if it is
missing, the response is 400 and the upload stays `pending`, so the client can still
upload it; if it has another size or a content type its purpose does not allow, it is
deleted, the upload is marked `failed` and the response is 400; if the store cannot
delete it, the response is 500 and the upload stays `pending` for a retry or the
cleanup job. Completing an upload twice answers 409; retrying a `complete` that
failed after the store had already assembled the parts finishes the upload. Uploads
still `pending` after 24 hours are aborted and removed by an hourly job inside the
API, deleted ones included: a presigned `PUT` URL stays valid until it expires, so
an object stored through it after the `DELETE` is removed then. If the store cannot
delete the object, `DELETE` answers 500 and keeps the upload, so the client can try
again. The same hourly job removes the uploads of deleted users, up to 1000 per hour,
as their own `DELETE` would: their objects are deleted (unfinished multipart uploads
aborted) and their records soft-deleted. When the store cannot delete an object, both
jobs try again the next hour.

> Check on a new store: AWS S3 enforces the signed `Content-Length` and
> `Content-Type`, but not every S3-compatible server does. If yours does not, the
> size and content type checks in `complete` are the only guard.

**Bucket setup.** The bucket is **private**; downloads go through presigned GET URLs.
The bucket **must** have a CORS policy that allows `PUT`/`GET` from the frontend origin
and **exposes the `ETag` header** (the browser needs each part's ETag to complete a
multipart upload). It should also have a lifecycle rule that aborts multipart uploads
still incomplete a day after they started (`AbortIncompleteMultipartUpload`): the API
aborts the uploads it has a record of, but one whose record was never saved (the
database failed right after the store created it) would keep its parts, and their
cost, forever.

With docker compose this is done for you. The `rustfs` service uses `S3_ACCESS_KEY`
and `S3_SECRET_KEY` from `.env` as its root credentials (set both before the first
start; RustFS refuses empty ones), and the one-shot `rustfs-init` service creates
`S3_BUCKET`, sets its CORS rules from `CORS_ALLOW_ORIGINS`, exposing `ETag`, and adds
the lifecycle rule (replacing the bucket's CORS and lifecycle rules). Run it again
after changing the origins: `docker compose run --rm rustfs-init`. The app talks
to RustFS at `http://rustfs:9000` inside the compose network, while presigned URLs
use `S3_PUBLIC_ENDPOINT` (default `http://localhost:9000`), the address the browser
reaches. The RustFS console is on port 9001. CI runs the same services and checks the
bucket's CORS and lifecycle rules.

For another store, set `S3_ENDPOINT` (and `S3_PUBLIC_ENDPOINT` if browsers reach it at
another address) and create the bucket and its rules yourself, for example with the
AWS CLI (add `--endpoint-url` for a self-hosted store). The API configures its S3
client only from the `S3_*` variables: `AWS_*` variables and `~/.aws` are not read.
For a store whose certificate comes from a private CA, add the CA with
`SSL_CERT_FILE` (or to the container's trust store) instead of `AWS_CA_BUNDLE`.

```bash
aws s3api create-bucket --bucket uploads
aws s3api put-bucket-cors --bucket uploads --cors-configuration '{
  "CORSRules": [{
    "AllowedOrigins": ["http://localhost:5173"],
    "AllowedMethods": ["GET", "PUT"],
    "AllowedHeaders": ["*"],
    "ExposeHeaders": ["ETag"],
    "MaxAgeSeconds": 3000
  }]
}'
# Replaces the bucket's lifecycle rules: add this rule to them if it has others.
aws s3api put-bucket-lifecycle-configuration --bucket uploads --lifecycle-configuration '{
  "Rules": [{
    "ID": "abort-incomplete-uploads",
    "Status": "Enabled",
    "Filter": {},
    "AbortIncompleteMultipartUpload": {"DaysAfterInitiation": 1}
  }]
}'
```

### Realtime (`/v1/realtime`)

Optional real-time messages through [Centrifugo](https://centrifugal.dev/) v6. It is
on only when both `CENTRIFUGO_API_KEY` and `CENTRIFUGO_TOKEN_HMAC_SECRET_KEY` are set;
otherwise publishing does nothing and these endpoints answer 503.
`docker-compose.example.yml` runs Centrifugo with
[`config.centrifugo.example.json`](config.centrifugo.example.json); delete that service
if the project does not need realtime. Clients connect on port 8000; the server API that
the backend publishes to is on internal port 9000, which is not published to the host.
Both keys must be at least 32 characters (the API refuses to start otherwise), and
`CENTRIFUGO_ALLOWED_ORIGINS` lists the browser origins allowed to connect.

| Method | Path                  | Auth | Description |
|--------|-----------------------|------|-------------|
| GET    | `/connection-token`   | Yes  | JWT for connecting to Centrifugo as the current user |
| POST   | `/subscription-token` | Yes  | JWT for one channel (`{"channel": "template:changes"}`), if the namespace rule allows it; otherwise 403 |

Both tokens live as long as an access token. Give the client SDK a `getToken`
callback that calls these endpoints, so it fetches a new token when one expires:

```js
const client = new Centrifuge('ws://localhost:8000/connection/websocket', {
  getToken: () => api.get('/v1/realtime/connection-token').then((r) => r.data.data.token),
});
const sub = client.newSubscription('template:changes', {
  getToken: () => api.post('/v1/realtime/subscription-token', { channel: 'template:changes' })
    .then((r) => r.data.data.token),
});
sub.on('publication', (ctx) => console.log(ctx.data)); // {"action": "created", "id": "..."}
sub.subscribe();
client.connect();
```

**Channels.**

- `personal:#<user_id>`: notifications for one user. Centrifugo itself only lets that
  user subscribe (`allow_user_limited_channels`), so no subscription token is needed.
- Any other channel needs a subscription token. The backend signs one only when the
  module that owns the namespace (the part before `:`) has registered a rule that
  allows it; unregistered namespaces are refused:

  ```go
  realtime.RegisterNamespace("room", func(s realtime.Subscriber, channel string) bool {
      return roomrepo.IsMember(s.UserID, strings.TrimPrefix(channel, "room:"))
  })
  ```

  Add each namespace to `channel.namespaces` in the Centrifugo config as well.
- Publish from a service with `Publish(ctx, channel, data)` on the
  `*common.Centrifugo` that the router passes in (`deps.Centrifugo`). The
  `template` module is the example: it publishes `{"action", "id"}` to
  `template:changes` after each write and lets every logged-in user subscribe. A failed
  publish is logged and does not fail the request. Publishing is synchronous (events
  keep the order of the writes) and gives up after 2 seconds.

### Audit log (`/v1/audit`)

| Method | Path    | Needs            | Description |
|--------|---------|------------------|-------------|
| GET    | `/logs` | `audit.log.read` | List audit log entries, newest first. `actor_id`, `target_id`, and `action` filter by exact match; `page`, `size`, `filter_date_start`, and `filter_date_end` work as in every list ([Date filters](#date-filters)) |

The API records security events in the `audit.logs` table (the `audit` module). Each
entry has the `action`, the user who acted (`actor_id`), the user it affected
(`target_id`), the client `ip` (as the API trusts it, see
[behind a reverse proxy](#deploying-behind-a-reverse-proxy)), the `user_agent`, the
`request_id` (the response's `X-Request-ID`, also on the request's access log line;
see [behind a reverse proxy](#deploying-behind-a-reverse-proxy) for who may choose
it), and `details`:

| Action | When | `details` |
|---|---|---|
| `auth.login` | A login stores its session | `session_id` |
| `auth.login_failed` | A login fails | `email` tried, `reason`: `unknown_email`, `wrong_password`, or `email_not_verified` (right password) |
| `auth.login_locked` | A login gets 429 `account_locked` | `email` tried |
| `auth.sudo`, `auth.sudo_failed`, `auth.sudo_locked` | A password confirmation succeeds, has a wrong password, or gets 429 `sudo_locked` | `session_id`; `via: change_password` for a wrong or locked `old_password` of change-password, which counts against the same lock |
| `auth.logout`, `auth.device_revoked` | One session ends | `session_id` |
| `auth.logout_all` | Every session of the user ends | |
| `auth.register`, `auth.email_verified`, `auth.password_reset` | A user registers, opens a verification link, or resets the password | `email` (register) |
| `auth.password_changed` | A user changes their password | `logout_all` |
| `auth.email_change_requested`, `auth.email_changed` | A user asks for a new email, and the link confirms it (without email, the change is immediate) | `old_email`, `new_email` |
| `auth.unlocked` | An admin lifts a user's [lockout](#lockout) | |
| `auth.group_created`, `auth.group_updated`, `auth.group_deleted` | An admin changes a group | `group_id`, `name`; `changed` fields and `old_name` on update |
| `auth.group_nodes_set`, `auth.group_parents_set` | An admin sets a group's nodes or parents | the new `permissions` or `parent_ids` |
| `auth.user_nodes_set`, `auth.user_groups_set` | An admin sets a user's nodes or groups | the new `permissions` or `groups`, with `expires_at` |
| `user.created`, `user.updated`, `user.password_set`, `user.deleted` | An admin manages a user | `email` and `group_ids`, the groups joined (the default group when none was given) (created); `changed` fields with `old_email` and `new_email` (updated); `email` (deleted) |

For an admin action the actor is the admin and the target the user (null for group
changes). For logins the actor and target are the account of the email, also when the
password was wrong; both are null when no account has the email, and for a locked
login, which does not look the account up. An entry follows the stored change, not the
response: a login is recorded once its session is stored and a sudo once its window
is, even if making the access token then fails. A new user is stored together with
its groups, in one transaction, or not at all, so a failed register or
`POST /v1/user` can be sent again without a 409. Changes that are refused or not
stored are not recorded; of two requests that delete the same user at once, only the
one that deletes it is recorded, and the other answers 404. A group update or a user update that changes nothing is
not recorded; setting a group's nodes or parents, or a user's nodes or groups, is
recorded on every successful call, also when the new list equals the old one.
Refreshes and link resend requests are not recorded. `details` never holds a
password, token, link, or token hash.

```json
{
  "id": "01a1e887-8e6c-7d5a-9a51-3f0c2b7e4d10",
  "created_at": "2026-11-17T08:02:40.31Z",
  "action": "auth.login_failed",
  "actor_id": "01a1e887-8de0-7bac-87d1-78cacca57bee",
  "target_id": "01a1e887-8de0-7bac-87d1-78cacca57bee",
  "ip": "198.51.100.24",
  "user_agent": "Mozilla/5.0 ...",
  "request_id": "V7JuFrZMNm_heDKfq53FwsuBTmHFvLDAd58Gu8XxWyI",
  "details": { "email": "budi@example.com", "reason": "wrong_password" }
}
```

An entry is written before the response, with its own timeout of 3 seconds, so a
request that times out still leaves it and a slow database delays a request by at most
that much. This is a deliberate trade-off: when the database is slower than that, or
down, the action still succeeds and the entry is not in the table. It is not lost:
the application log then has `Writing the audit log failed; the entry is in this line`
at level ERROR, with every column of the entry (`created_at`, `action`, `actor_id`,
`target_id`, `ip`, `user_agent`, `request_id`, and `details` as JSON), so keep the
application log at least as long as the gap could matter, and insert such entries
later from it if needed. (When the database is down, the action itself usually fails
too, since it writes to the same database.)

Rolling back the audit migration (`make run-migration ARGS=down` while it is the
newest) drops the `audit` schema, and with it every entry.

**Retention.** Entries older than `AUDIT_RETENTION_DAYS` (default `365`) are deleted
when the API starts and every hour after (see [Cleanup](#cleanup)), up to 5,000 per
statement, so a lowered retention on a large table stays within
`DB_STATEMENT_TIMEOUT_SECONDS`. `0` keeps them all; a value outside 0 to 36500 (100
years) stops the API at start. Every failed login adds an entry, so the table grows
fastest during password guessing; the [lockout](#lockout) and the per-IP limit bound
how fast.

**Privacy.** The log holds personal data for the whole retention period: the emails
tried in failed logins (also addresses without an account, such as typos of real
ones), client IPs, user agents, and users' old and new email addresses. Deleting a user
does not delete their entries. Grant `audit.log.read` only to those who need it, set the
retention your privacy policy allows, and mention the log in your privacy notice.

### Health

| Method | Path      | Auth | Description  |
|--------|-----------|------|--------------|
| GET    | `/health` | No   | Health check |
| GET    | `/livez`  | No   | Liveness probe (see [Probes](#probes)) |
| GET    | `/readyz` | No   | Readiness probe: database and cache (see [Probes](#probes)) |

## Available Make Commands

```bash
make build          # Build both api and migration binaries
make api            # Build api binary only
make migration      # Build migration binary only
make new-module NAME=product  # Create a module from the template module
make run-api        # Run api server
make run-migration  # Run migration CLI, e.g. make run-migration ARGS=status
make tidy           # Go mod tidy
make test           # Run all tests (repository tests are skipped without TEST_DATABASE_URL)
make test-postgres  # Run all tests against a throwaway PostgreSQL, e.g. ARGS="-race ./..."
make clean          # Remove build artifacts
```

## Development

```bash
make test                  # unit tests (repository tests are skipped without a database)
make test-postgres         # unit and repository tests, with a throwaway Postgres (see below)
bash test/e2e/run-local.sh # E2E: throwaway Postgres + API + node test (needs PostgreSQL server binaries and Node 18+)
MAIL_PROVIDER=none bash test/e2e/run-local.sh nomail-e2e.mjs # E2E of the API without email
# E2E through SMTP: run Mailpit first, then point the API at it (see test/e2e/smtp-e2e.mjs):
MAIL_PROVIDER=smtp SMTP_HOST=localhost SMTP_PORT=1025 SMTP_TLS=none MAIL_FROM=app@localhost \
  bash test/e2e/run-local.sh smtp-e2e.mjs
# Uploads E2E against a real store, e.g. the compose RustFS (docker compose run --rm rustfs-init first):
S3_ENDPOINT=http://localhost:9000 S3_ACCESS_KEY=... S3_SECRET_KEY=... S3_BUCKET=uploads \
  bash test/e2e/run-local.sh uploads-e2e.mjs
golangci-lint run          # lint (config in .golangci.yml)
golangci-lint fmt          # gofmt + goimports
```

CI (`.github/workflows/ci.yml`) runs all of these on every push to `main` and every pull
request, plus `go mod tidy -diff`, `docker build`, RustFS from the compose file, and a
lint of the merged OpenAPI spec. The SMTP E2E runs against Mailpit with STARTTLS and a login
required, so it also checks that the API encrypts the connection and logs in. The RustFS job starts the compose RustFS and runs the
uploads E2E against it, from a browser origin, so the bucket's CORS rules are tested
too. The compose job starts the whole `docker-compose.example.yml` stack, with the app
image built from the checkout in production mode, Redis as the cache, Centrifugo, and
RustFS. It then checks that the image's health check passes, that a user can register
and log in, that an upload goes through RustFS, that creating a template publishes to
Centrifugo, and that the app exits cleanly on stop. Dependabot (`.github/dependabot.yml`) opens update PRs every
Monday for Go modules (minor and patch updates grouped), GitHub Actions, the
Dockerfile's base images, and the images in `docker-compose.example.yml`.

### Repository tests

The repositories' tests run their queries against a real PostgreSQL, because what
they check is decided in SQL: filters, ordering, constraints, expiry, and
transactions. They use the database at `TEST_DATABASE_URL` (a `postgres://` URL) and
are skipped when it is empty, so `make test` works without a database.

```bash
make test-postgres                                    # all tests, with a throwaway Postgres
make test-postgres ARGS="-race -count=1 ./internal/modules/auth/..."
TEST_DATABASE_URL='postgres://postgres@localhost:5432/template_test?sslmode=disable' go test ./...
```

`make test-postgres` (`test/run-go-tests.sh`) starts a throwaway cluster the same way
the E2E runner does, so it needs the PostgreSQL server binaries; set `PGPORT` if its
default port, 55433, is taken. With your own database, give the tests one of their
own, whose name contains `test` (the helper refuses any other): they apply the
migrations to it and hold row locks while they run. A database that does not answer
fails the tests after 10 seconds (`connect_timeout` in the URL changes that).

Each test binary migrates the database once, with the API's embedded migrations, and
each test runs in a transaction that is rolled back when it ends
(`internal/common/pgtest`), so tests leave nothing behind and never see each other's
rows. A repository's own transactions become savepoints inside it. A statement that a
test expects to fail must run inside `db.Transaction` too, or the failure aborts the
test's transaction. The packages' tests run at the same time against one database, so
each test makes its own rows, with random emails and names.

CI gives the "Build and test" job a `postgres:17` service and sets
`REQUIRE_TEST_DATABASE=1`, which makes the repository tests fail instead of being
skipped when `TEST_DATABASE_URL` is missing. A module made with `make new-module`
starts with a copy of the template module's repository test. The same job then runs
`make new-module NAME=ci_probe`, checks that it only added files, vets the code, and
tests the new module and the router (whose route coverage test reads the merged
spec), so a change that breaks the generator fails CI.

## Environment Variables

See [`.env.example`](.env.example) for all available configuration options.

## Migrations

The API applies pending migrations at startup. Several replicas can start at once:
goose holds a PostgreSQL advisory lock while it migrates, so one instance applies the
migrations and the others wait for it, then find nothing left to do.

A migration whose version sorts below the newest applied one is applied as well,
instead of stopping the start: `make new-module` dates its migration at the current
time, which can sort below a migration dated later, and two branches merged in the
other order do the same. `down` and `down-to` roll back in the order the migrations
were applied, latest first; `down-to` stops at the first one at or below `<version>`.

Run the CLI with `make run-migration ARGS="<command>"` locally, or `./migration <command>`
inside the Docker image (the SQL files are embedded in the binary):

```
up                      apply all pending migrations
down                    roll back the latest migration
redo                    roll back the latest migration and apply it again
up-to <version>         apply migrations up to and including <version>
down-to <version>       roll back every migration newer than <version> (0 rolls back all)
status                  list migrations and when they were applied
version                 print the current database version
create <module> <name>  create db/migrations/<module>/<timestamp>_<name>.sql (run from the repo root)
```

```bash
make run-migration ARGS="create user add_phone"   # db/migrations/user/20261116120000_add_phone.sql
```

Migrations run on their own connection without `statement_timeout`, so a long step (an
index on a big table, say) is not cut off by `DB_STATEMENT_TIMEOUT_SECONDS`.

All time columns are `TIMESTAMPTZ`, so stored instants do not depend on the server or
session time zone. This, and later the permission tables that replaced `users.role`,
changed by editing the `create` migrations in place: **a database created before
those changes must be recreated**, because goose will not re-run migrations it has
already applied. With the example compose file, `docker compose down -v` does that,
and it deletes all data in the volumes.

## Production settings

| Variable | Default | What it does |
|---|---|---|
| `DB_MAX_OPEN_CONNS` | `25` | Most connections one instance opens. Keep replicas × this value below Postgres `max_connections` (100 by default), with room for migrations and admin tools. |
| `DB_MAX_IDLE_CONNS` | `25` | Idle connections kept open for reuse. |
| `DB_CONN_MAX_LIFETIME_MINUTES` | `30` | Connections are closed and reopened after this long, so a database failover or a PgBouncer restart is picked up. |
| `DB_STATEMENT_TIMEOUT_SECONDS` | `30` | Postgres cancels any query that runs longer. `0` turns it off. |
| `HTTP_READ_TIMEOUT_SECONDS` | `15` | Time a client has to send the whole request. A request that arrives too slowly gets 408. |
| `HTTP_WRITE_TIMEOUT_SECONDS` | `30` | Time to write the response. |
| `REQUEST_TIMEOUT_SECONDS` | `HTTP_WRITE_TIMEOUT_SECONDS` | Deadline for the work behind one request. Queries, S3 calls, and Centrifugo publishes still running when it passes are stopped, and the request gets 503 `Request timed out`. `0` turns it off. |
| `HTTP_IDLE_TIMEOUT_SECONDS` | `120` | How long an idle keep-alive connection stays open. Keep it longer than the reverse proxy keeps idle connections to the app (Traefik's `forwardingTimeouts.idleConnTimeout`, 90 seconds by default); otherwise the proxy may send a request on a connection the app is closing at that moment, and the client gets a 502. |
| `METRICS_PORT` | `2112` | Port for `/metrics`. Empty turns metrics off. |

On shutdown (`SIGINT`/`SIGTERM`) the API stops accepting requests and waits for the
ones in flight as long as a request may run: `REQUEST_TIMEOUT_SECONDS` (10 seconds when
it is `0`). It then stops the cleanup jobs and waits up to 10 more seconds for emails
still being sent and for a cleanup round still running; work that a late request starts
from then on is dropped and logged. Last it closes the metrics server (up to 5
seconds), the database pool and the cache. With the defaults that can take about 45
seconds, and Docker kills a container 10 seconds after asking it to stop, so
`docker-compose.example.yml` gives the app 50 seconds (`stop_grace_period`). Wherever
you deploy, allow the request wait (`REQUEST_TIMEOUT_SECONDS`, or 10 seconds when it is
`0`) plus 20 seconds, and raise the grace period when you raise
`REQUEST_TIMEOUT_SECONDS`.

### Cleanup

Three jobs run inside the API, on every instance:

- **Uploads** still `pending` after 24 hours are aborted and removed, every hour (only
  when uploads are enabled). Presigned URLs (`S3_PRESIGN_EXPIRY_MINUTES`, default 15)
  may live at most those 24 hours, so none can store an object after its upload was
  removed; the API refuses to start with a longer one. The same job deletes the
  objects and records of uploads owned by deleted users (see [Uploads](#uploads-v1uploads)).
  Each run handles at most 1000 uploads of each kind.
- **Auth** rows that no longer have any effect are deleted when the API starts and every
  hour after: memberships and user nodes whose `expires_at` has passed
  (`auth.user_groups`, `auth.user_permissions`), email tokens that are expired, or
  used and more than a minute old (`auth.email_tokens`; the one-link-per-minute rule
  still counts younger ones), and sessions past either of their expiries
  (`auth.sessions`, with their device, IP, and user agent, and the email change links
  they asked for). The log line `Auth cleanup removed rows` says how many.
  Removing expired grants does not raise the permission version, since they no longer
  count anyway.
- **Audit log** entries older than `AUDIT_RETENTION_DAYS` (default 365; `0` keeps them
  all) are deleted when the API starts and every hour after. The log line
  `Audit cleanup removed entries` says how many.

All are safe to run on several instances at once.

## Metrics

`/metrics` is served on `METRICS_PORT`, a separate port, and never on `BIND_PORT`.
Do not publish that port or route it through the reverse proxy; let Prometheus scrape
it over the internal network:

```yaml
scrape_configs:
  - job_name: api
    static_configs:
      - targets: ["app:2112"]
```

| Metric | Labels | Meaning |
|---|---|---|
| `http_requests_total` | `method`, `route`, `status` | Requests handled |
| `http_request_duration_seconds` | `method`, `route` | Latency histogram |
| `go_sql_*` | `db_name` | Connection pool: open, in use, idle, wait count and time |
| `go_*`, `process_*` | | Go runtime and process (memory, goroutines, GC, CPU, open files) |

`route` is the route pattern (`/v1/user/:id`), not the raw path, and requests that
match no route are counted as `unmatched`, so IDs in URLs do not create new series.
CORS preflights are answered by the CORS middleware before routing, so they also show
up as `unmatched`, with method `OPTIONS` and status `204`.

```promql
sum by (route) (rate(http_requests_total{status=~"5.."}[5m]))                            # 5xx per route
histogram_quantile(0.95, sum by (le, route) (rate(http_request_duration_seconds_bucket[5m])))  # p95 latency
```

## Health check

`GET /health` answers 200 as long as the process serves HTTP; it is the same check as
`/livez` (see [Probes](#probes)). It does not touch the database, so a short database
outage does not get every replica restarted at once.

The Docker image carries a `HEALTHCHECK` that calls `/health` on `BIND_PORT` every 30
seconds (after a 30-second start period; unhealthy after 3 failures). Docker Compose
and Docker Swarm read it from the image, so a plain `docker compose up` needs nothing
else. For Dokploy's zero-downtime deploys, also enter it under Advanced → Cluster
Settings → Swarm Settings → Health Check, as Dokploy's guide asks. The image has
`wget`, not `curl`, and durations are in nanoseconds:

```json
{
  "Test": ["CMD", "wget", "-qO", "/dev/null", "http://127.0.0.1:8080/health"],
  "Interval": 30000000000,
  "Timeout": 5000000000,
  "StartPeriod": 30000000000,
  "Retries": 3
}
```

The image runs as the unprivileged user `app` and exposes `8080` (API) and `2112`
(metrics).

## Probes

For Kubernetes, or any orchestrator that tells liveness from readiness:

| Path | Answers | Use |
|---|---|---|
| `/livez` | 200 while the process serves HTTP | Liveness: restart the container when it fails |
| `/readyz` | 200 when the database and the cache answer, 503 otherwise | Readiness: send traffic only while it passes |

`/readyz` pings the database and, with `CACHE_PROVIDER=redis`, Redis (the memory
cache always answers), each for at most 2 seconds. The body only says which
dependency failed; the reason is in the server log under
`msg="Readiness check failed"`:

```json
{ "message": "Not ready", "data": { "database": "unavailable", "cache": "ok" } }
```

When every connection of the pool (`DB_MAX_OPEN_CONNS`) is in use, the database
counts as `ok` without a ping, so a busy pool does not take every replica out of
service at once.

S3 and Centrifugo are not part of readiness: when one of them is down, only uploads
or realtime fail, while taking every replica out of the load balancer would make the
whole API unreachable.

```yaml
spec:
  terminationGracePeriodSeconds: 60
  containers:
    - name: api
      ports:
        - containerPort: 8080
      livenessProbe:
        httpGet: { path: /livez, port: 8080 }
        periodSeconds: 10
      readinessProbe:
        httpGet: { path: /readyz, port: 8080 }
        periodSeconds: 5
        timeoutSeconds: 5   # two checks of up to 2 seconds each
      lifecycle:
        preStop:
          exec:
            command: ["sleep", "5"]
```

Kubernetes removes a terminating pod from the Service endpoints at the same time as
it starts stopping the pod, so for a few seconds the pod still gets new requests. The
`preStop` sleep keeps the API serving them; only then does it get `SIGTERM`, stop
accepting connections, and shut down as described in
[Production settings](#production-settings). Keep `terminationGracePeriodSeconds` above
the sleep plus that shutdown: the request wait (`REQUEST_TIMEOUT_SECONDS`, or 10 seconds
when it is `0`) plus 20 seconds.

## Logging

Every line on stdout is logfmt, so Loki (through Grafana Alloy or Promtail) can parse
it with `| logfmt`. That covers the app's own logs, Fiber's `log.*` calls, goose
migrations and GORM. Set the level with `LOG_LEVEL` (`debug`, `info`, `warn`,
`error`; default `info`).

```
time=2026-11-12T14:42:30.588+07:00 level=INFO msg="Server listening" source=main.go:119 addr=0.0.0.0:8080
time=2026-11-12T14:42:30.981+07:00 level=INFO msg=request status=200 latency_ms=0.073 ip=203.0.113.7 method=GET path=/v1/user request_id=6807d5ce-...
time=2026-11-12T14:42:30.995+07:00 level=ERROR msg=panic request_id=6a07d5ce-... panic="assignment to entry in nil map" stack="goroutine 29 [running]:\n..."
```

- Each request writes one `msg=request` line; 4xx is `WARN` and 5xx is `ERROR`. The
  query string is not logged because it can carry tokens.
- Successful requests to `/health`, `/livez`, and `/readyz` are not logged, so
  probes every few seconds do not bury the real requests. Failed probes are logged,
  and every request is still counted in the metrics.
- A 500 response carries a `request_id`; search for it with
  `{app="api"} | logfmt | request_id="<id>"`. All failing requests:
  `{app="api"} | logfmt | msg="request" | status >= 500`.
- Labels such as `app` and `env` come from the log collector, not from the app.
- To send logs somewhere else (a file, a log service), install your own handler with
  `slog.SetDefault`; Fiber's `log.*` calls follow it.

## Pagination

List endpoints take `page` (from 1, default 1) and `size` (default 10; more than 1000
counts as 1000), and return the totals in `meta`. A page whose offset,
`(page - 1) * size`, does not fit in a 64-bit integer is answered with 400 and
`{"field": "page", "rule": "max", "param": "<largest page>"}` in `errors`. A `page`
that does not fit in a 64-bit integer itself cannot be parsed and gets 400
`Failed to parse query` instead.

## Date filters

List endpoints accept `filter_date_start` and `filter_date_end`. Send a full timestamp with
an offset or `Z`, for example `2026-10-31T00:00:00+07:00` or the output of
`toISOString()`; the API uses it as is. A value without any zone marker
(`2026-10-31`, `2026-10-31T08:00:00`) is read as UTC, so for users in Jakarta it is
seven hours off.

Encode the value in the URL (`URLSearchParams` or `encodeURIComponent`). A raw `+`
in a query string means a space, so `?filter_date_start=2026-10-31T00:00:00+07:00`
reaches the API broken. A value that does not parse is answered with 400 and
`{"field": "filter_date_start", "rule": "datetime"}` in `errors`, instead of being
ignored.

Start of the user's local day, in the browser:

```js
new Date(2026, 9, 31).toISOString();                 // plain JS → "2026-10-30T17:00:00.000Z"
formatISO(startOfDay(d));                            // date-fns
dayjs(d).startOf('day').format();                    // dayjs
DateTime.fromJSDate(d).startOf('day').toISO();       // Luxon
```

## Security defaults

- **`SECRET_KEY` is required.** The API refuses to start when it is missing, shorter
  than 32 characters, or a known placeholder. Generate one with
  `openssl rand -base64 48`. Changing it invalidates every issued access token.
- **Change the default admin password.** The migration
  `db/migrations/user/20250604152325_init_default_user.sql` seeds
  `admin@example.com` with the same bcrypt hash in every project built from this
  template, and the auth migrations put it in the `admin` group (which holds `*`). Before production, log in as that admin and call
  `PUT /v1/auth/change-password`, or replace the hash directly if the password is
  unknown:
  ```sql
  -- hash generated with bcrypt (cost 10+) for your new password
  UPDATE "user".users SET password = '<bcrypt hash>' WHERE email = 'admin@example.com';
  ```
- **Public registration is off** (`AUTH_ALLOW_REGISTER=false`). Admins create accounts
  via `POST /v1/user`. If you turn it on, note that `POST /v1/auth/register` answers 409
  for an email that already has an account, which tells anyone which emails are
  registered. It also lets someone register another person's address with a password
  of their own: the account cannot log in until the link is opened, but if the owner
  of the address opens it, that stranger's password works. The verification email
  tells recipients who did not sign up to ignore it; someone who opened such a link
  should set their own password with `POST /v1/auth/forgot-password`, which also ends
  every session of the account.
- **`APP_ENV`** defaults to `production`: 500 responses carry only a generic message and
  a `request_id`; the real error is in the server log under the same ID. Set
  `APP_ENV=development` locally to see error details in responses.
- **Security headers** come from Fiber's `helmet` middleware with its defaults
  (`X-Content-Type-Options: nosniff`, `X-Frame-Options: SAMEORIGIN`,
  `Referrer-Policy: no-referrer`, the `Cross-Origin-*` policies, and more). HSTS is not
  set by the app; set it on the TLS proxy (see below).
- **Email must be configured.** Outside `APP_ENV=development` the API refuses to start
  with the log sender (`MAIL_PROVIDER=log`, the default) or without an https
  `FRONTEND_URL`; set `MAIL_PROVIDER=smtp` with the [SMTP settings](#smtp-settings) and
  `MAIL_FROM`. Users log in only after
  confirming their email (see [Email](#email-verification-and-password-reset)). A
  deployment without email sets `MAIL_PROVIDER=none` instead; then no address is
  confirmed (see [Running without email](#running-without-email)).
- **Refresh tokens** are random and stored only as a SHA-256 hash. They rotate on every
  refresh, extend by `REFRESH_TOKEN_DURATION_DAYS` and end at most
  `REFRESH_TOKEN_MAX_LIFETIME_DAYS` (default 30) after login.

## Deploying behind a reverse proxy

The client IP is used for rate limiting and stored on each session. Behind a proxy,
tell the app which header carries it and which proxies may set it:

```nginx
location / {
    proxy_pass http://app:8080;
    # Overwrite, never append: the app trusts this header as the client IP.
    proxy_set_header X-Real-IP $remote_addr;
}
```

```bash
TRUSTED_PROXY_HEADER=X-Real-IP
TRUSTED_PROXIES=10.0.0.5        # the proxy's IP or CIDR, comma-separated
```

- Without `TRUSTED_PROXIES` the header is trusted from **any** client, so anyone who
  can reach the app port directly can pick their own IP and bypass the rate limit. The
  app logs a warning at startup in that case.
- Without `TRUSTED_PROXY_HEADER` every client behind a proxy gets the proxy's IP and
  shares its rate limit. The first request that carries `X-Forwarded-For` then logs one
  warning, with the proxy's IP in `proxy_ip`.
- `TRUSTED_PROXIES` takes IP addresses and CIDR ranges only. The app refuses to start
  with a host name such as a Docker service name (`traefik`), which would trust no
  proxy and put every client behind the proxy's IP and its rate limit; use the
  proxy network's range instead (`docker network inspect <network>`).
- With `X-Forwarded-For` and `TRUSTED_PROXIES` set, the app reads the chain from the
  right and skips the trusted proxies, so nginx's appending
  `$proxy_add_x_forwarded_for` is safe. Without `TRUSTED_PROXIES` every address is
  trusted and the app takes the left-most (client-controlled) value.
- An incoming `X-Request-ID` is kept only on requests from a proxy that
  `TRUSTED_PROXIES` names (with `TRUSTED_PROXY_HEADER` set), so the proxy can pass on
  the ID of its own log. On every other request the API makes its own, also when
  `TRUSTED_PROXIES` is empty and the client IP header is trusted from any address, so
  a client cannot choose the ID that the access log and the audit log record.
- Do not publish the app port to the internet when it sits behind a proxy;
  `docker-compose.example.yml` maps `8080:8080` for local use only.

Set HSTS where TLS ends. With nginx:

```nginx
add_header Strict-Transport-Security "max-age=31536000; includeSubDomains" always;
```

With Traefik (Dokploy's proxy), as a headers middleware in the dynamic configuration,
then attach `hsts` to the app's router:

```yaml
http:
  middlewares:
    hsts:
      headers:
        stsSeconds: 31536000
        stsIncludeSubdomains: true
```

## AI Assistant (Claude Code)

This repo ships the [Vibe Code Starter Pack](https://github.com/Alphanusa/INTERNAL_Vibe_Code_Starter_Pack) for Claude Code: skills, subagents, and hooks live in `.claude/`, and the session rules sit at the top of [`CLAUDE.md`](CLAUDE.md).
Install the per-laptop tools first (Git Bash on Windows, Node.js, jq, and `pipx install graphifyy==0.9.90`; details in the starter pack README), then open Claude Code here, trust the folder, and run `/hooks` to confirm the hooks are registered.
Pinned upstream versions are listed in [`SOURCES.md`](SOURCES.md). To update them, edit `scripts/sources.txt` and run `bash scripts/sync-skills`; never hand-edit the paths listed in `.claude/.vendored`.
The project's own `semantic-commits` skill is not vendored, so the sync leaves it untouched.

## License

MIT
