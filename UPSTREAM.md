# Upstream candidates

Things in garm that garm-reconcile works around, collected while building it
against garm v0.2.1 and checked against v0.2.2. Each could be proposed
upstream. Where a change lands, the workaround named with it can go.

## Identity

- **Pools have no name.** They are identified here by runner prefix and
  provider. The maintainer wrote in
  [discussion #417](https://github.com/cloudbase/garm/discussions/417) that he
  is "thinking of adding unique names to pools". A unique `name` per entity
  would replace `isPool` in `internal/reconcile/pools.go` and the rule that
  prefixes must be unique.

## Reading state

- **Listed pools are incomplete.** `GET /pools` and `GET /{entity}/{id}/pools`
  leave out `extra_specs` (`Omit("extra_specs")` in `database/sql/pools.go`).
  They do not load the template and the proxy either, so `template_name` and
  `proxy_name` are empty next to a `template_id` and a `proxy_id`. Reconciling
  needs one `GET /pools/{id}` per pool for the extra specs. A query parameter
  to list complete pools would do.
- **Pools of organizations, enterprises and forge instances get no default
  bootstrap timeout.** `CreateOrgPool`, `CreateEnterprisePool` and
  `CreateForgeInstancePool` in `runner/` set it in the request after copying
  that, so garm stores none and lists none. `GET /pools/{id}` reports the
  default in its place.
- **Secrets cannot be compared.** Tokens, app keys and webhook secrets are
  never returned, which is right, but nothing tells whether a stored secret is
  the declared one. A fingerprint in the response would allow sending secrets
  only when they change, and showing a rotation in `plan`.
- **Whether garm manages webhooks is not exposed.** The webhook endpoints
  are not routed without `enable_webhook_management`, which clients can only
  tell from the body of the 404 ("Not found" of the catch-all route, where a
  missing webhook is "Not Found"). A field in the controller info would do.

## Updating state

- **Some values cannot be reset.** An update cannot remove the CA bundle of
  an endpoint or the `webhook_url` of the controller, and cannot return
  `runner_bootstrap_timeout`, `minimum_job_age_backoff` or the
  `tools_metadata_url` of a Gitea endpoint to garm's default other than by
  sending the default, which clients then have to know. `pool_balancer_type`
  of an entity cannot be set back to empty.
- **A releases URL is fetched even if it is the one garm has.** Since
  v0.2.2, `Runner.UpdateController` fetches every `garm_agent_releases_url`
  it is sent, so an update of another setting fails while that URL is down.
  Workaround: `ensureController` only sends the URL when it changes, and
  before the rest of an update.
- **garm v0.2.1 ignores a new releases URL for up to a day.** Its
  `garmToolsSync` worker (`workers/cache/garm_agent.go`) takes the cached
  release for fresh for 24 hours without comparing where it came from.
  v0.2.2 keeps the URL with the cache.
- **New credentials take effect a moment after the update returns.** A
  request that needs the forge right after it, like reading a webhook, fails
  if the previous token was revoked: v0.2.1 answers with HTTP 500, v0.2.2
  passes on the 401 of the forge with the code "Not Authorized", like for a
  rejected login. Only the code tells either from garm rejecting the token of
  the request, "Authentication failed". Workaround: `getWebhook` retries.
- **An installed webhook is never updated.** A new webhook secret of an
  entity is stored, but the webhook in the forge keeps signing with the old
  one. After a change of the controller's `webhook_url`, garm no longer
  finds the webhooks it installed: it cannot remove them, and refuses to
  install new ones next to them. Workaround for the URL: `releaseWebhooks`
  removes them before the change.
- **Installing a webhook in Gitea reports a failure.** Since v0.2.2,
  `createGiteaEntityHook` in `util/github/gitea.go` passes no response to
  `parseError`, which then returns "unknown error" for a request that
  succeeded. The webhook is installed and the API answers with HTTP 500.
  Fixed on garm's main branch, not released yet. Workaround:
  `installWebhook` checks whether the webhook is there.
- **The username of a proxy cannot be removed on its own.** Proxies came
  with v0.2.2, where an update with an empty `username` is documented to
  clear the credentials, but `updateProxyCredentials` in
  `database/sql/proxies.go` rejects it while a password is stored.
  Workaround: `updateProxy` sends an empty password with it.
- **Updating the credentials of a proxy always notifies**, like for forge
  credentials below: `UpdateProxy` of v0.2.2 saves and notifies whenever a
  username or password is sent, even if both are the ones it has.
- **Updating credentials always notifies.** `UpdateGithubCredentials` rewrites
  the payload and notifies watchers even if the token is the same. Entities
  compare the webhook secret first, credentials could do the same.

## Deleting

- **Credentials that a forge instance uses fail to delete with HTTP 500.**
  Forge instances came with v0.2.2. `DeleteGiteaCredentials` in
  `database/sql/gitea.go` refuses for repositories and organizations with
  HTTP 400, but does not check for forge instances. Garm then answers with
  HTTP 500 and no details, logs a violated foreign key constraint, and the
  forge instance keeps its credentials. garm-reconcile deletes forge
  instances before credentials, and points out the possible cause where it
  does not manage them.
- **A pool with runners cannot be deleted**, and a disabled pool keeps its
  idle runners (`scaleDownOnePool` skips disabled pools). A way to ask garm to
  drain and delete a pool would replace `pruneRunners` and `deleteDrained`.
- **A scale set must be disabled before it can be deleted**, in addition to
  having no runners. The same request would cover it.

## Scale sets

- **Labels cannot be updated**, `UpdateScaleSetParams` has no field for
  them. Changing them here is an error.
- **Scale set names are not unique.** The model tags `Name` and
  `GitHubRunnerGroup` with `unique_index:idx_name`, which is gorm v1 syntax
  and creates no index.
- **Creating and deleting a scale set talks to GitHub**, as does moving it
  to another runner group. None of it can run against a controller without
  GitHub, so the integration test here does not cover scale sets. Deferring
  the GitHub side to the scale set worker, like the state `pending_create`
  suggests, would make the API testable.
- **The runner group is `github-runner-group` on create and `runner_group` on
  update.**

## Forges

- **Template names are not scoped by forge.** The unique index is on name
  and user, so a GitHub and a Gitea template cannot share a name, although
  a template only ever applies to one forge.
- **Without webhooks, garm does not know which runners are busy.** It does
  not ask the forge in between, so `runner_status` stays `idle` while a job
  runs. On Gitea that is fatal for the job when the runner is removed, as
  Gitea deletes a busy runner where GitHub refuses. Seen in the VM test here:
  with the `workflow_job` webhook delivered, garm marks the runner `active`
  and the job survives its pool being deleted.
- **A forge instance compares the names of endpoints with regard to case.**
  `CreateForgeInstance` in `runner/forge_instances.go` of v0.2.2 refuses an
  endpoint name that is not spelled like the endpoint of the credentials,
  where garm otherwise ignores case. Workaround: `createEntity` in
  `internal/reconcile/entities.go` sends the name the way garm spells the
  endpoint.
- **A rate limit of the forge looks like a missing permission.** Since
  v0.2.2, `parseError` in `util/github/client.go` turns every 403 of the
  forge into `ErrForbidden`, which the API answers with HTTP 403
  "Forbidden". GitHub answers its primary and secondary rate limits with a
  403, and go-github makes one up while a limit lasts, without sending the
  request. Only the text of the details tells them from a missing
  permission. v0.2.1 answers both with HTTP 500. Workaround:
  `garm.IsRateLimited` looks for the rate limit in the details.
- **Garm checks on its runners every five minutes, which is not
  configurable** (`PoolReapTimeoutInterval` in `runner/common/pool.go`). An
  option in `config.toml` would do.

## Templates

- **Admins can change and delete the templates garm ships.** Only users that
  are not admins are refused.
- **`owner_id` is ambiguous.** Shipped templates report the owner `system`,
  and so do the templates of an admin user named `system`, which garm accepts.
  Workaround: that username is rejected here.

## Validation

- **A CA bundle without certificates is accepted.** `SanitizeCABundle`
  returns nothing for text that is not PEM, which `UpdateController` takes
  for no bundle: it answers with success and keeps the one it has.
  Workaround: `Controller.validate` rejects such a bundle.
- **`CreatePoolParams.Validate` is incomplete.** The checks of the OS type,
  the architecture and the provider live in `runner.appendTagsToCreatePoolParams`.
  Moving the first two into `Validate` would let clients reuse them.
  Workaround: `validateEntity` in `internal/config/validate.go` repeats them.
- **Request and response names differ.** `pool_balancer_type` is returned as
  `pool_balancing_type`, `auth_type` as `auth-type`, and
  `github-runner-group` is the only field with dashes. Not fixable without
  breaking the API, but worth knowing for a v2.
- **The swagger spec has no schemas.** Every model is an `x-go-type` reference
  to a Go struct, so typed clients can only be written in Go against the
  `params` package.

## Operations

- **No readiness signal.** garm does not notify systemd and has no health
  endpoint. `Client.WaitReady` polls `controller-info` until it answers.
  `Type=notify` support in garm would let units order after it properly. It
  is on garm's main branch, but not released yet.
- **Authentication is password to JWT only.** There are no service tokens, no
  API to change the admin password, and a token cannot be renewed. Waiting for
  jobs is limited by `jwt_auth.time_to_live` because of it. Since v0.2.2,
  `garm admin password-reset` sets the password of the admin user in the
  database, without the API.
- **The API does not tell who is logged in.** `export` cannot fill in the
  email of the admin user, and with a token of `garm-cli` not the username
  either.

## garm-cli

- `--skip-if-initialized` for `init` exists as a local branch and was never
  submitted. garm-reconcile initializes the controller itself, so it is only
  needed for setting up a `garm-cli` profile on an initialized controller.

## This tool

The maintainer's answer to
[issue #861](https://github.com/cloudbase/garm/issues/861) was that
declarative configuration should live outside of garm. Since garm-reconcile
uses garm's own request types, it could still move to the cloudbase
organization, or become `garm-cli apply`, with little change.

## Findings not directly related to garm-reconcile

- **Runners have no login session.** The systemd unit garm installs for a
  GitHub runner (`githubSystemdUnitTemplate` in `runner/metadata.go`) starts
  it as a system service with `User=`, so jobs get no `XDG_RUNTIME_DIR` and
  no user service manager. Tools that need them when not run as root fail,
  like `systemd-vmspawn`, which keeps its state under `$XDG_RUNTIME_DIR` and
  allocates a scope on the user bus. Jobs on GitHub's hosted runners have
  both. Workaround: amutable-nixos-infra patches the template with
  `PAMName=login`, `After=systemd-user-sessions.service`, and
  `KillMode=mixed`, as systemd refuses `KillMode=process` with PAM. An
  option per pool or scale set would do, as not every runner wants a
  session.
