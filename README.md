# garm-reconcile

Declarative configuration for [garm](https://github.com/cloudbase/garm).

garm keeps credentials, repositories, organizations, forge instances and
runner pools in its database and is configured through its API.
garm-reconcile reads the desired state from a file and makes the necessary API
calls until the controller matches it.

## Usage

```
garm-reconcile validate <file>
garm-reconcile plan  [-url URL] [-wait DURATION] [-prune] <file>
garm-reconcile apply [-url URL] [-wait DURATION] [-prune] [-drain-timeout DURATION] <file>
garm-reconcile export [-wait DURATION] [-profile NAME]
garm-reconcile export [-wait DURATION] [-url URL] -username NAME -password-file FILE
```

- `validate` checks the file without contacting garm. It does not read
  secrets, so it can run at build time.
- `plan` prints what `apply` would change.
- `apply` creates and updates what is declared. With `-prune` it also deletes
  what is not declared.
- `export` prints what garm has as a desired state file, see
  [Adopting a controller](#adopting-a-controller).

`-url` defaults to `http://127.0.0.1:9997`. All commands but `validate` wait
for the API to come up, for one minute unless `-wait` says otherwise.

## Desired state

The file is YAML or JSON. Field names follow the garm API, except that
resources are keyed by their name and that keys and certificates are given as
PEM text: the private key of an app in `private_key`, CA certificates in
`ca_cert_bundle`.

```yaml
admin:
  username: admin
  email: admin@example.com
  password: { _secret: /run/secrets/garm-admin-password }

controller:
  metadata_url: http://10.0.10.1:9997/api/v1/metadata
  callback_url: http://10.0.10.1:9997/api/v1/callbacks
  agent_url: http://10.0.10.1:9997/agent
  webhook_url: https://garm.example.com/webhooks
  minimum_job_age_backoff: 30 # optional, 0 for no backoff
  garm_agent_version: v0.1.1 # optional, requires garm v0.2.2

proxies: # optional, requires garm v0.2.2
  egress:
    http_proxy: http://proxy.example.com:3128
    https_proxy: http://proxy.example.com:3128
    no_proxy: localhost,10.0.0.0/8
    username: garm
    password: { _secret: /run/secrets/proxy-password }

github:
  credentials:
    cred1:
      endpoint: github.com
      pat:
        oauth2_token: { _secret: /run/secrets/github-token }
      # Alternatively, authenticate as an app:
      # app:
      #   app_id: 1
      #   installation_id: 2
      #   private_key: { _secret: /run/secrets/github-app.pem }
      reserve_usage_enabled: true # optional, requires garm v0.2.2
      reserve_usage_percentage: 10

  repositories:
    owner/name:
      credentials_name: cred1
      pools:
        linux:
          provider_name: incus
          image: ubuntu:24.04
          flavor: default
          os_type: linux
          os_arch: amd64
          tags: [self-hosted, linux]
          max_runners: 4
          min_idle_runners: 1
          enabled: true

  organizations:
    my-org:
      credentials_name: cred1
      install_webhook: true
      pools:
        large:
          provider_name: incus
          image: ubuntu:24.04
          flavor: large
          os_type: linux
          os_arch: amd64
          tags: [self-hosted, large]
          max_runners: 2
          enabled: true
          template: custom
          proxy: egress
      scale_sets:
        linux-set:
          provider_name: incus
          image: ubuntu:24.04
          flavor: default
          os_type: linux
          os_arch: amd64
          max_runners: 4
          enabled: true

  templates:
    custom:
      os_type: linux
      data: { _secret: /etc/garm/runner-install.tmpl }

gitea:
  endpoints:
    local:
      api_base_url: https://gitea.example.com/api/v1
      base_url: https://gitea.example.com
  credentials:
    cred1:
      endpoint: local
      pat:
        oauth2_token: { _secret: /run/secrets/gitea-token }
  repositories:
    owner/name:
      credentials_name: cred1
  forge_instances: # optional, requires garm v0.2.2
    local:
      credentials_name: cred1
      install_webhook: true
      pools:
        global:
          provider_name: incus
          image: ubuntu:24.04
          flavor: default
          os_type: linux
          os_arch: amd64
          tags: [self-hosted, global]
          max_runners: 4
          enabled: true
```

Repositories, organizations, enterprises and forge instances are the levels at
which runners can be registered. They can be mixed freely: the runners of a
repository only take jobs of that repository, those of an organization take
jobs of all its repositories, and those of a forge instance the jobs of all
repositories of a Gitea instance.

`github` and `gitea` take the same sections, except for `forge_instances`,
which only Gitea has. Gitea has no apps, enterprises and scale sets. Endpoints
and templates cannot have the same name on both forges, as garm keeps each of
them in one namespace.

Entities take `credentials_name`, `webhook_secret`, `pool_balancer_type`,
`agent_mode`, `install_webhook`, `pools` and `scale_sets`. A webhook secret is
generated when an entity is created without one.

Pools take the fields of garm's request to create a pool, except for
`runner_prefix`, `template_id` and `proxy_id`. They name their template in
`template` and their proxy in `proxy`.

The `os_arch` of a pool or scale set is `amd64`, `arm64` or `arm`. `ppc64le`,
`s390x` and `riscv64` require garm v0.2.2.

### Controller

`garm_agent_version` is the release of garm-agent that runners in agent mode
get. Without it, or with `latest`, garm follows the newest release, which it
also falls back to when it does not find the declared one.
`allow_insecure_garm_agent` makes the agents connect to garm without TLS,
which sends their token in plain text. Both require garm v0.2.2.

`garm_agent_releases_url` is where garm finds these releases, in the format of
the GitHub releases API. Without it, garm uses the releases of
cloudbase/garm-agent on GitHub. garm v0.2.2 fetches a new URL and refuses one
that lists no releases, which `validate` and `plan` cannot tell. A new URL is
therefore set first and reported as a change of its own. With
`enable_agent_tools_sync`, garm downloads the release it uses.

`ca_cert_bundle` holds the certificates that runners verify the certificate of
garm with. Without it, a bundle that garm has is removed.

### Webhooks

With `install_webhook`, garm installs its webhook in the repository or
organization, or as a system webhook of a forge instance, and without it,
garm's webhook is removed from there. Both require `enable_webhook_management`
in the configuration of garm. Without that setting, `install_webhook` is an
error and existing webhooks are left alone.
garm has no webhooks for enterprises.

A webhook that was added by hand for the `webhook_url` of the controller
counts as installed and is never removed. Where the token of the credentials
may not read webhooks, `install_webhook` is an error, and nothing is removed.
With garm v0.2.1, `plan`, `apply` and `export` fail instead, also without
`install_webhook`, where the forge answers with HTTP 403, as GitHub does for
an app or a fine-grained token without the permission for webhooks: that
release reports it as an error of its own. While the forge rate-limits the
credentials, the three fail with either release, as nothing tells then
whether a webhook is installed.

When `webhook_url` changes, garm's webhooks are removed before and installed
again after the change. A changed `webhook_secret` does not reach a webhook
that is installed, as garm never updates one: apply once without
`install_webhook` to have it installed anew.

### Endpoints

An endpoint is an instance of a forge. Credentials name the endpoint they are
for, which has to be declared, except for the `github.com` endpoint that garm
ships. Endpoints take `description`, `api_base_url`, `base_url`,
`ca_cert_bundle` and `tools_metadata_url`, GitHub endpoints also
`upload_base_url`. `tools_metadata_url` of a GitHub endpoint requires garm
v0.2.2. With `use_internal_tools_metadata`, garm installs the release of the
Gitea runner it knows of, without asking the `tools_metadata_url` of a Gitea
endpoint.

garm does not change the URLs of an endpoint that has credentials and cannot
remove a CA bundle, so both are errors. Declare a new endpoint instead.

The `github.com` endpoint can be declared like any other, to give it a
`tools_metadata_url` for example. Its URLs can be left out, but its
description is the declared one, as for any endpoint: garm ships it as
`The github.com endpoint`. It is updated in place and never deleted. Not
declared, it is set back to what garm ships, which is an error where garm
cannot do that: declare it the way it is then, like `export` does.

### Credentials

Credentials take `description`, `endpoint` and either `pat` or `app`. Their
endpoint and the way they authenticate cannot be changed.

With `reserve_usage_enabled`, garm keeps `reserve_usage_percentage` percent of
the rate limit of GitHub credentials, at most 50, for removing runners: below
that, it stops creating them until the limit resets. Nothing is reserved
unless both are set, which garm does not point out. Both require garm v0.2.2
and are not available for Gitea, which reports no rate limit.

### Forge instances

A forge instance is declared under the name of its endpoint, as garm allows
one per endpoint. Its credentials have to be for that endpoint, with the token
of an administrator of Gitea that has the scope `write:admin`. Forge instances
require garm v0.2.2.

### Pools

garm does not name pools. garm-reconcile identifies a pool by its runner
prefix, which is the name it is declared under: runners of the pool above are
called `linux-<id>`. To manage an existing pool, set its runner prefix to a name
that is unique within its entity and declare it under that name.

The provider of a pool cannot be changed. Declaring another provider creates a
new pool, and the existing one is deleted by `-prune`.

### Scale sets

Scale sets take the fields of garm's request to create a scale set, except for
`name`, which is the name they are declared under, `scale_set_id` and
`proxy_id`. Like pools, they name their template in `template` and their proxy
in `proxy`.

garm cannot change `provider_name` and `labels` of a scale set, and
`disable_update` only since v0.2.2. Changing them is an error. Declare the
scale set under another name instead, and let `-prune` delete the existing
one.

### Templates

A template is the script that installs the runner on a new instance. Pools and
scale sets name their template in `template`. That is either a declared
template or one that garm ships, like `github_linux`. A declared template takes
precedence over a shipped one of the same name. Without `template`, the
template garm ships for the OS is used.

The data of a template is a Go
[text/template](https://pkg.go.dev/text/template), which garm renders without
functions of its own. A literal `{{` has to be written as `{{ "{{" }}`.
`validate` checks that the data parses. Data that is read from a file with
`_secret` is only checked by `plan` and `apply`.

Templates that garm ships are never changed or deleted. Templates that exist
in garm without being declared cannot be used, as `-prune` deletes them. The OS
type of a template cannot be changed.

### Proxies

A proxy is how runners reach the forge and garm from a network without direct
access. Pools and scale sets of both forges name theirs in `proxy`, which has
to be declared. Without `proxy`, they have none: a proxy that was set by hand
is removed. Proxies require garm v0.2.2.

Proxies take `description`, `http_proxy`, `https_proxy`, `no_proxy`,
`username` and `password`. At least one of the URLs is required. They have the
scheme `http`, `https` or `socks5` and carry no credentials, which garm adds
from `username` and `password`. The templates garm ships pass the proxy on to
the runner, a declared template has to do so itself.

garm does not tell whether a proxy has a password. A proxy that declares a
`username` and no `password` therefore has its password removed on every
`apply`, which `plan` does not show.

Runners keep the proxy they were created with. Giving a pool or scale set
another proxy or none marks its runners as outdated, which
`garm-cli pool runner rotate --outdated` and
`garm-cli scaleset runner rotate --outdated` replace. A change to the settings
of a proxy does not, and neither does another template.

### Secrets

Any string can be replaced with `{ _secret: <path> }`, and is then read from
that file. This also works for values that are not secret but kept in a file,
like the data of a template. Trailing newlines are removed. Relative paths
are resolved against `$CREDENTIALS_DIRECTORY`, which systemd sets for services
that use `LoadCredential=`.

garm never returns secrets, so garm-reconcile cannot tell whether one changed.
It sends the secrets of credentials, declared webhook secrets and the
passwords of proxies that have a `username` on every `apply`. The admin
password is only used to create the admin user of a new controller and to log
in. Changing it afterwards is not supported, but garm v0.2.2 can reset it with
`garm admin password-reset`.

### What is not declared

Everything garm-reconcile knows about is managed. A setting that is not
declared is set to garm's default, for example `runner_bootstrap_timeout` of a
pool or `minimum_job_age_backoff` of the controller. Where garm cannot go back
to having no value, like for the CA bundle of an endpoint, removing it from the
desired state is an error.

## Reconciliation

`apply` works in two phases:

1. It creates and updates everything that is declared. On a new controller it
   creates the admin user first.
2. With `-prune`, it deletes pools, scale sets, entities, templates,
   credentials, endpoints and proxies that are not declared.

A pool or scale set that has runners cannot be deleted. garm-reconcile disables
it, removes its idle runners and waits for the remaining ones to finish their
jobs. It does not remove a runner that executes a job. On Gitea this depends on
garm knowing that the runner is busy, which it learns from the webhook of the
repository, organization or forge instance (see [Webhooks](#webhooks)):
without it, garm takes a busy runner for idle, and Gitea does not refuse to
delete it. GitHub does.

`-drain-timeout` limits how long the second phase may take. When it expires,
`apply` fails and the pools and scale sets stay disabled until the next run
deletes them. Waiting cannot outlast the lifetime of garm's API tokens
(`jwt_auth.time_to_live`) either. An interrupted `apply` continues where it
left off when run again.

## Adopting a controller

`export` prints the state of a controller that was set up by hand, so that
`plan -prune` with the result reports no changes:

```
garm-reconcile export > state.yaml
```

It changes nothing. Where `garm-cli` is logged in to the controller, `export`
uses the URL and token of its active profile, or of the one named with
`-profile`. Otherwise it logs in with `-username` and `-password-file`.

garm keeps some things to itself, which have to be filled in:

- Secrets. The state file references them by name: `garm-admin-password`,
  for credentials `<forge>-<name>-token` or `<forge>-<name>-private-key`, and
  for proxies `proxy-<name>-password`. Provide these files in
  `$CREDENTIALS_DIRECTORY`, or replace the references. A proxy with a
  username gets a reference whether it has a password or not, as garm does not
  tell. Only remove the reference of a proxy that has none: without it, the
  next `apply` removes the password garm has, and `plan` does not show that.
- The email of the admin user, which is exported as the placeholder
  `<fill in: the email of the admin user>`. So is the name of the admin user
  when a profile of `garm-cli` is used, which only holds a token. `validate`,
  `plan` and `apply` reject a state file that still has a placeholder of
  this form.
- The full name of the admin user, which is left out.
- `app_id` and `installation_id` of app credentials, which are exported as 0
  and rejected likewise.
- Webhook secrets. They are not part of the export, and garm keeps the ones
  it has.

garm also accepts settings that a state file cannot declare, for example a
runner prefix in upper case or a pool with `max_runners` of 0. They are
exported as they are. `export` lists on stderr what `validate` would reject,
placeholders included, so that it can be changed in garm or in the file.

Pools are identified by their runner prefix, so `export` fails when a
repository, organization, enterprise or forge instance has two pools with the
same one, which is the case for pools that were created without a prefix. Give
them distinct prefixes first, with `garm-cli pool update --runner-prefix`.

## Compatibility

garm-reconcile supports the latest release of garm and the one before it,
currently v0.2.2 and v0.2.1. `plan`, `apply` and `export` read the version of
the controller:

- An older release is refused before anything is changed.
- A newer release is treated like the latest supported one.
- A setting that the release of the controller does not have is an error,
  raised before anything is changed. `validate` does not contact garm and
  accepts the settings of the latest release.
- A build of garm that does not report a release is treated like the oldest
  supported one. What only the latest release has cannot be declared for it
  and is left as it is. If such a build has forge instances, declare the Gitea
  credentials and templates they use, which `export` writes: garm refuses to
  delete them.

Unlike the other settings of the latest release, `os_arch` cannot be left out.
A pool or scale set with one of the architectures of v0.2.2 can therefore not
be adopted on a controller that is not known to be of that release: `export`
points out that its state is refused.

garm only tells its version to its admin user. On a new controller, `apply`
therefore creates the admin user before it can refuse the release or a
setting, and `plan` checks neither.

Update garm first, then garm-reconcile. When garm-reconcile begins to manage a
setting, it is reset to garm's default wherever it is not declared, so run
`plan` after updating it. The release notes list these settings. The latest of
them are settings of the [controller](#controller), like
`garm_agent_releases_url` and `enable_agent_tools_sync`, of
[endpoints](#endpoints), like `use_internal_tools_metadata`, including the
`github.com` endpoint that garm ships, of GitHub [credentials](#credentials),
[proxies](#proxies) and [forge instances](#forge-instances). Of these:

- Removing the CA bundle of the controller keeps new runners from trusting
  garm, as every runner is handed the bundle when it is set up.
- Where the `github.com` endpoint is not declared, its description, URLs and
  `tools_metadata_url` are reset. If it has a CA bundle, or other URLs while
  credentials use it, `plan` and `apply` fail until it is declared.
- On garm v0.2.2, GitHub credentials lose the rate limit they reserve unless
  they declare `reserve_usage_enabled` and `reserve_usage_percentage`.
- On garm v0.2.2, a pool or scale set loses the proxy it was given by hand
  unless it declares one, and `-prune` deletes the proxies that are not
  declared. Run `export` before the first `apply` to see what a controller has
  of them, and declare what is to stay.
- On garm v0.2.2, `-prune` deletes the forge instances that are not declared,
  along with their pools and runners.

A [template](#templates) whose data does not parse is an error of `validate`,
`plan` and `apply`, also where garm v0.2.1 would take it.

## systemd

garm-reconcile notifies systemd when the first phase is done. A unit of
`Type=notify` is therefore started as soon as garm serves the desired state,
while deleting the rest continues in the background:

```ini
[Unit]
After=garm.service
Requires=garm.service

[Service]
Type=notify
RemainAfterExit=yes
ExecStart=garm-reconcile apply -prune /etc/garm/state.yaml
LoadCredential=garm-admin-password:/var/lib/secrets/garm-admin-password
LoadCredential=github-token:/var/lib/secrets/github-token
DynamicUser=yes
```

With this unit, the state file references the secrets as
`{ _secret: garm-admin-password }` and `{ _secret: github-token }`.

garm-reconcile exits with status 3 when running it again does not help: garm
has an admin user already and rejects the declared one, the release of garm is
not supported, or a declared setting requires a newer release of garm. A unit
that restarts on failure should have `RestartPreventExitStatus=3`.

## Development

```
go test ./...
```

`TestAgainstGarm` reconciles a real controller and is skipped unless `garm` is
in `$PATH`. `nix flake check` runs all tests against each supported release of
garm, and `nix develop` provides the one from nixpkgs for `go test`, along with
`golangci-lint` and `govulncheck`. `nix fmt` formats everything, which
`nix flake check` requires as it does `golangci-lint run` to pass.

`vm-test-upgrade` upgrades a controller that the NixOS module provisions from
the oldest supported release of garm to the newest by switching the system, and
checks that the same desired state still holds and runners carry over.

garm-reconcile is built against the request types of a garm release. After
updating that dependency, `TestEnsureCoversAllPoolFields` and
`TestEnsureCoversAllScaleSetFields` fail if garm added a setting that is not
reconciled yet.

garm talks to GitHub when a scale set is created or deleted, so scale sets are
only tested against the fake of the unit tests.
