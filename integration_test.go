// Copyright 2026 Paul Meyer
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package main

import (
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudbase/garm/params"
	"github.com/cloudbase/garm/util/appdefaults"

	garmclient "github.com/katexochen/garm-reconcile/internal/garm"
	"github.com/katexochen/garm-reconcile/internal/garm/garmtest"
)

// providerScript is an external provider without a backend. Garm requires
// pools to reference a configured provider, but never asks this one for
// instances as the pools of the test keep no idle runners.
const providerScript = `#!/bin/sh
case "$GARM_COMMAND" in
  ListInstances) echo '[]' ;;
  *) echo '{}' ;;
esac
`

const garmConfig = `
[default]
enable_webhook_management = %[3]t

[jwt_auth]
secret = "uhAVE3d5hiA4f93yPJcVo5xRbvUSbvVUSLGC8tG8WTzxtqtS"
time_to_live = "24h"

[apiserver]
bind = "127.0.0.1"
port = %[1]d
use_tls = false

[database]
backend = "sqlite3"
passphrase = "6ahIZPHobW5SvKR92a8nrahCLsZvWBnD"

[database.sqlite3]
db_file = "%[2]s/garm.db"

[[provider]]
name = "incus"
provider_type = "external"
description = "provider without a backend"

[provider.external]
provider_executable = "%[2]s/provider.sh"
config_file = "%[2]s/provider.toml"
`

// startGarm runs a garm controller for the duration of the test and returns
// its URL and version. The test is skipped if garm is not installed.
func startGarm(t *testing.T, manageWebhooks bool) (url, version string) {
	t.Helper()
	garm, err := exec.LookPath("garm")
	if err != nil {
		t.Skip("garm is not installed")
	}
	out, err := exec.Command(garm, "--version").Output()
	if err != nil {
		t.Fatalf("garm --version: %v", err)
	}
	version = strings.TrimSpace(string(out))
	t.Logf("testing against garm %s", version)

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	writeFile(t, dir, "provider.toml", "")
	if err := os.WriteFile(filepath.Join(dir, "provider.sh"), []byte(providerScript), 0o700); err != nil {
		t.Fatal(err)
	}
	config := writeFile(t, dir, "config.toml", fmt.Sprintf(garmConfig, port, dir, manageWebhooks))

	var log strings.Builder
	cmd := exec.Command(garm, "--config", config)
	cmd.Stdout, cmd.Stderr = &log, &log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if t.Failed() {
			t.Logf("garm log:\n%s", log.String())
		}
	})
	return fmt.Sprintf("http://127.0.0.1:%d", port), version
}

// adminPassword passes the strength check of garm.
const adminPassword = "CbIhvLQTXCCfVROvLcJ2B7A85BGWbasV"

const integrationState = `
admin:
  username: admin
  email: admin@example.com
  password: {_secret: admin-password}
controller:
  metadata_url: %[1]s/api/v1/metadata
  callback_url: %[1]s/api/v1/callbacks
  agent_url: %[1]s/agent
  webhook_url: %[1]s/webhooks
github:
  credentials:
    main:
      description: created by the integration test
      endpoint: github.com
      pat:
        oauth2_token: {_secret: github-token}
  templates:
    custom:
      description: runner install script
      os_type: linux
      data: |
        #!/bin/bash
        echo install
  repositories:
    owner/repo:
      credentials_name: main
      webhook_secret: {_secret: github-token}
  organizations:
    my-org:
      credentials_name: main
      pool_balancer_type: pack
      pools:
        coco:
          provider_name: incus
          image: ubuntu
          flavor: default
          os_type: linux
          os_arch: amd64
          tags: [coco, linux]
          max_runners: 2
          extra_specs:
            disable_updates: true
            extra_packages: [jq]
        plain:
          provider_name: incus
          image: ubuntu
          flavor: default
          os_type: linux
          os_arch: amd64
          tags: [plain]
          max_runners: 1
          template: custom
          enabled: true
          priority: 5
  enterprises:
    corp:
      credentials_name: main
gitea:
  endpoints:
    local:
      api_base_url: http://127.0.0.1:1/api/v1
      base_url: http://127.0.0.1:1
      tools_metadata_url: http://127.0.0.1:1/releases.json
  credentials:
    main:
      endpoint: local
      pat:
        oauth2_token: {_secret: github-token}
  repositories:
    owner/repo:
      credentials_name: main
      pools:
        coco:
          provider_name: incus
          image: ubuntu
          flavor: default
          os_type: linux
          os_arch: amd64
          tags: [coco]
          max_runners: 1
`

// TestAgainstGarm reconciles a real garm controller. It verifies what the
// fake of the unit tests can only assume: the API paths and payloads, and
// that garm reports a reconciled state the way it was declared.
func TestAgainstGarm(t *testing.T) {
	url, version := startGarm(t, false)

	// reconcile applies a desired state and checks that garm matches it
	// afterwards.
	reconcile := func(state, wantChanges string) {
		t.Helper()
		credentials := t.TempDir()
		writeFile(t, credentials, "admin-password", adminPassword+"\n")
		writeFile(t, credentials, "github-token", "ghp_0000000000000000000000000000000000\n")
		t.Setenv("CREDENTIALS_DIRECTORY", credentials)
		t.Setenv("NOTIFY_SOCKET", "")
		path := writeFile(t, t.TempDir(), "garm.yaml", state)

		if got := mustExecute(t, "apply", "-url", url, "-prune", path); got != wantChanges {
			t.Errorf("apply printed:\n%s\nwant:\n%s", got, wantChanges)
		}
		if got := mustExecute(t, "plan", "-url", url, "-prune", path); got != "garm matches the desired state\n" {
			t.Errorf("plan after apply printed:\n%s", got)
		}
		if got := mustExecute(t, "apply", "-url", url, "-prune", path); got != "" {
			t.Errorf("second apply printed:\n%s", got)
		}

		// What garm has can be exported and is the desired state again.
		for _, secret := range []string{"garm-admin-password", "github-main-token", "github-renamed-token", "github-reserved-token", "gitea-main-token", "gitea-second-token", "proxy-egress-password"} {
			writeFile(t, credentials, secret, "ghp_0000000000000000000000000000000000\n")
		}
		writeFile(t, credentials, "garm-admin-password", adminPassword+"\n")
		exported := mustExecute(t, "export", "-url", url, "-username", "admin",
			"-password-file", filepath.Join(credentials, "admin-password"))
		exported = strings.Replace(exported, "<fill in: the email of the admin user>", "admin@example.com", 1)
		path = writeFile(t, t.TempDir(), "exported.yaml", exported)
		if got := mustExecute(t, "plan", "-url", url, "-prune", path); got != "garm matches the desired state\n" {
			t.Errorf("plan with the exported state printed:\n%s\nfor:\n%s", got, exported)
		}
	}
	state := fmt.Sprintf(integrationState, url)
	change := func(old, new string) {
		t.Helper()
		if !strings.Contains(state, old) {
			t.Fatalf("the desired state does not contain %q", old)
		}
		state = strings.Replace(state, old, new, 1)
	}

	reconcile(state, `create admin user admin
update controller (agent_url, callback_url, metadata_url, webhook_url)
create github credentials main
create github template custom
create github repository owner/repo
create github organization my-org
create github pool my-org/coco
create github pool my-org/plain
create github enterprise corp
create gitea endpoint local
create gitea credentials main
create gitea repository owner/repo
create gitea pool owner/repo/coco
`)

	change("description: created by the integration test", "description: updated")
	change("      pool_balancer_type: pack\n", "      agent_mode: true\n")
	change("          tags: [coco, linux]\n          max_runners: 2\n", `          tags: [coco]
          max_runners: 4
          enabled: true
          enable_shell: true
          runner_bootstrap_timeout: 30
          github-runner-group: group
`)
	change("            disable_updates: true\n", "")
	change("          enabled: true\n          priority: 5\n", "")
	change("        echo install\n", "        echo changed\n")
	change("      tools_metadata_url: http://127.0.0.1:1/releases.json\n", "      description: local Gitea\n")
	reconcile(state, `update github credentials main (description)
update github template custom (data)
update github organization my-org (pool_balancer_type, agent_mode)
update github pool my-org/coco (enable_shell, enabled, extra_specs, github-runner-group, max_runners, runner_bootstrap_timeout, tags)
update github pool my-org/plain (enabled, priority)
update gitea endpoint local (description, tools_metadata_url)
`)

	change("      description: local Gitea\n", "      description: local Gitea\n      use_internal_tools_metadata: true\n")
	reconcile(state, "update gitea endpoint local (use_internal_tools_metadata)\n")
	change("      use_internal_tools_metadata: true\n", "")
	reconcile(state, "update gitea endpoint local (use_internal_tools_metadata)\n")

	// Renaming the credentials replaces them. The rest gets deleted,
	// including everything on Gitea.
	state = strings.ReplaceAll(state, "credentials_name: main", "credentials_name: renamed")
	change("    main:\n", "    renamed:\n")
	state, _, _ = strings.Cut(state, "        plain:")
	beforeTemplates, _, _ := strings.Cut(state, "  templates:")
	_, organizations, _ := strings.Cut(state, "  organizations:")
	state = beforeTemplates + "  organizations:" + organizations
	reconcile(state, `create github credentials renamed
update github organization my-org (credentials_name)
delete github pool my-org/plain
delete gitea pool owner/repo/coco
delete github repository owner/repo
delete github enterprise corp
delete github template custom
delete github credentials main
delete gitea repository owner/repo
delete gitea credentials main
delete gitea endpoint local
`)

	// What only garm v0.2.2 has is refused for the release before it.
	parsed, err := garmclient.ParseVersion(version)
	hasV022 := err == nil && parsed.Provides(garmclient.Release{Major: 0, Minor: 2, Patch: 2})
	refused := func(settings ...string) {
		t.Helper()
		path := writeFile(t, t.TempDir(), "garm.yaml", state)
		mustExecute(t, "validate", path)
		for _, command := range []string{"plan", "apply"} {
			_, _, err := execute(t, command, "-url", url, path)
			for _, setting := range settings {
				if want := setting + " requires garm v0.2.2, but "; err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("%s with garm %s = %v, want an error with %q", command, version, err, want)
				}
			}
		}
	}

	change("github:\n", `github:
  endpoints:
    ghes:
      api_base_url: http://127.0.0.1:1/api/v3
      base_url: http://127.0.0.1:1
      upload_base_url: http://127.0.0.1:1/api/uploads
      tools_metadata_url: http://127.0.0.1:1/releases
`)
	if hasV022 {
		reconcile(state, "create github endpoint ghes\n")
		change("      tools_metadata_url: http://127.0.0.1:1/releases\n", "")
		reconcile(state, "update github endpoint ghes (tools_metadata_url)\n")
	} else {
		refused("github.endpoints.ghes.tools_metadata_url")
		change("      tools_metadata_url: http://127.0.0.1:1/releases\n", "")
		reconcile(state, "create github endpoint ghes\n")
	}

	// The endpoint garm ships is updated in place, and is the one garm
	// ships again once it is no longer declared.
	change("  endpoints:\n", "  endpoints:\n    github.com:\n      description: declared\n")
	reconcile(state, "update github endpoint github.com (description)\n")
	const tools = "      tools_metadata_url: http://127.0.0.1:1/tools\n"
	change("      description: declared\n", "      description: declared\n"+tools)
	if hasV022 {
		reconcile(state, "update github endpoint github.com (tools_metadata_url)\n")
		change("    github.com:\n      description: declared\n"+tools, "")
		reconcile(state, "update github endpoint github.com (description, tools_metadata_url)\n")
	} else {
		refused("github.endpoints.github.com.tools_metadata_url")
		change("    github.com:\n      description: declared\n"+tools, "")
		reconcile(state, "update github endpoint github.com (description)\n")
	}

	const reserve = "      reserve_usage_enabled: true\n      reserve_usage_percentage: 20\n"
	change("    renamed:\n", "    renamed:\n"+reserve)
	if hasV022 {
		reconcile(state, "update github credentials renamed (reserve_usage_enabled, reserve_usage_percentage)\n")
		change("      reserve_usage_percentage: 20\n", "      reserve_usage_percentage: 5\n")
		reconcile(state, "update github credentials renamed (reserve_usage_percentage)\n")
		change("      reserve_usage_enabled: true\n      reserve_usage_percentage: 5\n", "")
		reconcile(state, "update github credentials renamed (reserve_usage_enabled, reserve_usage_percentage)\n")

		const reserved = "    reserved:\n      endpoint: github.com\n      pat:\n        oauth2_token: {_secret: github-token}\n"
		change("  credentials:\n", "  credentials:\n"+reserved+reserve)
		reconcile(state, "create github credentials reserved\n")
		change(reserved+reserve, "")
		reconcile(state, "delete github credentials reserved\n")
	} else {
		refused("github.credentials.renamed.reserve_usage_enabled", "github.credentials.renamed.reserve_usage_percentage")
		change(reserve, "")
		reconcile(state, "")
	}

	const agent = "  garm_agent_version: v0.1.1\n  allow_insecure_garm_agent: true\n"
	change("controller:\n", "controller:\n"+agent)
	if hasV022 {
		reconcile(state, "update controller (allow_insecure_garm_agent, garm_agent_version)\n")
		change("  garm_agent_version: v0.1.1\n", "  garm_agent_version: latest\n")
		reconcile(state, "update controller (garm_agent_version)\n")
		change("  garm_agent_version: latest\n  allow_insecure_garm_agent: true\n", "")
		reconcile(state, "update controller (allow_insecure_garm_agent)\n")
	} else {
		refused("controller.allow_insecure_garm_agent", "controller.garm_agent_version")
		change(agent, "")
		reconcile(state, "")
	}

	const proxy = `proxies:
  egress:
    description: the way out
    http_proxy: http://127.0.0.1:3128
    no_proxy: localhost,127.0.0.1
    username: garm
    password: {_secret: github-token}
`
	const poolProxy = "          proxy: egress\n"
	change("github:\n", proxy+"github:\n")
	change("          provider_name: incus\n", "          provider_name: incus\n"+poolProxy)
	if hasV022 {
		reconcile(state, "create proxy egress\nupdate github pool my-org/coco (proxy_id)\n")
		change("    http_proxy: http://127.0.0.1:3128\n", "    https_proxy: socks5://127.0.0.1:1080\n")
		change("    username: garm\n    password: {_secret: github-token}\n", "")
		reconcile(state, "update proxy egress (http_proxy, https_proxy, username)\n")
		change("proxies:\n  egress:\n    description: the way out\n    https_proxy: socks5://127.0.0.1:1080\n    no_proxy: localhost,127.0.0.1\n", "")
		change(poolProxy, "")
		reconcile(state, "update github pool my-org/coco (proxy_id)\ndelete proxy egress\n")
	} else {
		refused("proxies.egress", "github.organizations.my-org.pools.coco.proxy")
		change(proxy, "")
		change(poolProxy, "")
		reconcile(state, "")
	}

	client, err := garmclient.NewClient(url)
	if err != nil {
		t.Fatal(err)
	}
	// Garm tells a rejected token from the other answers with HTTP 401
	// like the fake does.
	if err := client.Login(t.Context(), "admin", "wrong"); !garmclient.IsUnauthorized(err) || garmclient.IsTokenRejected(err) {
		t.Errorf("Login() with a wrong password: error = %v, want a rejected login", err)
	}
	client.SetToken("malformed")
	if _, err := client.ControllerInfo(t.Context()); !garmclient.IsTokenRejected(err) {
		t.Errorf("ControllerInfo() with a token garm did not issue: error = %v, want the token rejected", err)
	}
	if err := client.Login(t.Context(), "admin", adminPassword); err != nil {
		t.Fatal(err)
	}
	// checkListed checks that listed pools lack their extra specs and the
	// name of their template, like in the fake of the unit tests. They have
	// the bootstrap timeout garm stored, which is none for a pool of an
	// organization or forge instance that was created without one: garm
	// reports its default only for a single pool.
	checkListed := func(pools []params.Pool) {
		t.Helper()
		for _, listed := range pools {
			pool, err := client.GetPool(t.Context(), listed.ID)
			if err != nil {
				t.Fatal(err)
			}
			timeout := listed.RunnerBootstrapTimeout
			if timeout == 0 {
				timeout = appdefaults.DefaultRunnerBootstrapTimeout
			}
			if listed.ExtraSpecs != nil || listed.TemplateName != "" || pool.TemplateName == "" || timeout != pool.RunnerBootstrapTimeout {
				t.Errorf("listed pool %+v, want the pool %+v without extra specs and template name", listed, pool)
			}
		}
	}

	// A forge instance is created without contacting Gitea. Garm refuses
	// to delete the template and the credentials that only it uses while
	// it exists.
	const forgeInstance = `gitea:
  endpoints:
    local:
      api_base_url: http://127.0.0.1:1/api/v1
      base_url: http://127.0.0.1:1
  credentials:
    main:
      endpoint: local
      pat:
        oauth2_token: {_secret: github-token}
    second:
      endpoint: local
      pat:
        oauth2_token: {_secret: github-token}
  templates:
    instance:
      os_type: linux
      data: |
        #!/bin/bash
        echo install
  forge_instances:
    local:
      credentials_name: main
      pools:
        global:
          provider_name: incus
          image: ubuntu
          flavor: default
          os_type: linux
          os_arch: amd64
          tags: [global]
          max_runners: 1
          template: instance
          extra_specs:
            disable_updates: true
`
	change("github:\n", forgeInstance+"github:\n")
	if hasV022 {
		// Garm spells the endpoint otherwise, which it does not ignore when
		// it creates a forge instance.
		create := garmclient.CreateEndpointParams{Name: "Local", APIBaseURL: "http://127.0.0.1:1/api/v1", BaseURL: "http://127.0.0.1:1"}
		if err := client.CreateEndpoint(t.Context(), params.GiteaEndpointType, create); err != nil {
			t.Fatal(err)
		}
		reconcile(state, `create gitea credentials main
create gitea credentials second
create gitea template instance
create gitea forge instance local
create gitea forge instance pool local/global
`)
		instances, err := client.ListEntities(t.Context(), garmclient.ForgeInstance)
		if err != nil || len(instances) != 1 || instances[0].FullName() != "Local" {
			t.Fatalf("ListEntities() = %v, %v, want the forge instance of Local", instances, err)
		}
		pools, err := client.ListEntityPools(t.Context(), garmclient.ForgeInstance, instances[0].ID)
		if err != nil || len(pools) != 1 {
			t.Fatalf("ListEntityPools() = %v, %v, want the pool of the forge instance", pools, err)
		}
		checkListed(pools)

		const instanceSettings = "      credentials_name: second\n      pool_balancer_type: pack\n      agent_mode: true\n"
		change("      credentials_name: main\n      pools:\n", instanceSettings+"      pools:\n")
		change("          max_runners: 1\n          template: instance\n", "          max_runners: 2\n          template: instance\n")
		reconcile(state, "update gitea forge instance local (credentials_name, pool_balancer_type, agent_mode)\nupdate gitea forge instance pool local/global (max_runners)\n")
		state = strings.Replace(state, instanceSettings, "      credentials_name: main\n", 1)
		state = strings.Replace(state, "          max_runners: 2\n          template: instance\n", "          max_runners: 1\n          template: instance\n", 1)
		change(forgeInstance, "")
		reconcile(state, `delete gitea forge instance pool Local/global
delete gitea forge instance Local
delete gitea template instance
delete gitea credentials main
delete gitea credentials second
delete gitea endpoint Local
`)
	} else {
		refused("gitea.forge_instances.local")
		change(forgeInstance, "")
		reconcile(state, "")
	}

	// Garm v0.2.2 fetches a new URL for the releases of garm-agent and
	// refuses one that has none.
	releases := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"tag_name": "v0.1.1", "assets": []}]`))
	}))
	t.Cleanup(releases.Close)
	change("controller:\n", "controller:\n  garm_agent_releases_url: http://127.0.0.1:1/releases\n")
	if hasV022 {
		path := writeFile(t, t.TempDir(), "garm.yaml", state)
		_, _, err := execute(t, "apply", "-url", url, path)
		if want := "update controller (garm_agent_releases_url): "; err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("apply with a releases URL garm cannot fetch = %v, want an error with %q", err, want)
		}
	} else {
		// Garm v0.2.1 takes any URL.
		reconcile(state, "update controller (garm_agent_releases_url)\n")
	}
	change("  garm_agent_releases_url: http://127.0.0.1:1/releases\n",
		"  garm_agent_releases_url: "+releases.URL+"\n  enable_agent_tools_sync: true\n")
	reconcile(state, "update controller (garm_agent_releases_url)\nupdate controller (enable_agent_tools_sync)\n")
	change("  enable_agent_tools_sync: true\n", "")
	reconcile(state, "update controller (enable_agent_tools_sync)\n")
	change("  garm_agent_releases_url: "+releases.URL+"\n", "")
	reconcile(state, "update controller (garm_agent_releases_url)\n")

	bundle := "  ca_cert_bundle: |\n    " + strings.ReplaceAll(garmtest.Certificate(t), "\n", "\n    ") + "\n"
	change("controller:\n", "controller:\n"+bundle)
	reconcile(state, "update controller (ca_cert_bundle)\n")
	change(bundle, "")
	reconcile(state, "update controller (ca_cert_bundle)\n")

	const riscv = `        riscv:
          provider_name: incus
          image: ubuntu
          flavor: default
          os_type: linux
          os_arch: riscv64
          tags: [riscv]
          max_runners: 1
`
	state += riscv
	if hasV022 {
		reconcile(state, "create github pool my-org/riscv\n")
	} else {
		refused("github.organizations.my-org.pools.riscv.os_arch riscv64")
		change(riscv, "")
		reconcile(state, "")
	}

	orgs, err := client.ListEntities(t.Context(), garmclient.Organization)
	if err != nil || len(orgs) != 1 {
		t.Fatalf("ListEntities() = %v, %v, want my-org", orgs, err)
	}
	orgPools, err := client.ListEntityPools(t.Context(), garmclient.Organization, orgs[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	checkListed(orgPools)

	// The templates garm ships pass for templates garm takes.
	shipped, err := client.ListTemplates(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(shipped) == 0 {
		t.Fatal("garm ships no templates")
	}
	slices.SortFunc(shipped, func(a, b params.Template) int { return strings.Compare(a.Name, b.Name) })
	copies, created := "  templates:\n", ""
	for _, template := range shipped {
		template, err := client.GetTemplate(t.Context(), template.ID)
		if err != nil {
			t.Fatal(err)
		}
		data := writeFile(t, t.TempDir(), template.Name, string(template.Data))
		copies += fmt.Sprintf("    copy-of-%s:\n      os_type: %s\n      data: {_secret: %s}\n", template.Name, template.OSType, data)
		created += fmt.Sprintf("create github template copy-of-%s\n", template.Name)
	}
	change("github:\n", "github:\n"+copies)
	reconcile(state, created)

	// This controller is not configured to manage webhooks.
	change("    my-org:\n", "    my-org:\n      install_webhook: true\n")
	path := writeFile(t, t.TempDir(), "garm.yaml", state)
	_, _, err = execute(t, "apply", "-url", url, path)
	if err == nil || !strings.Contains(err.Error(), "garm is not configured to manage webhooks") {
		t.Errorf("apply with a webhook = %v, want it to report that garm does not manage webhooks", err)
	}
}

// TestAgainstGarmWithRefusingForge checks how garm answers a request for a
// webhook that a GitHub Enterprise Server refuses, which the fake of the unit
// tests copies.
func TestAgainstGarmWithRefusingForge(t *testing.T) {
	url, version := startGarm(t, true)
	parsed, err := garmclient.ParseVersion(version)
	hasV022 := err == nil && parsed.Provides(garmclient.Release{Major: 0, Minor: 2, Patch: 2})

	// The forge refuses everything for an organization the way its name
	// says, and counts the requests for its webhooks.
	var mu sync.Mutex
	hookReads := map[string]int{}
	forge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		org, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/api/v3/orgs/"), "/")
		if rest == "hooks" {
			mu.Lock()
			hookReads[org]++
			mu.Unlock()
		}
		header := w.Header()
		header.Set("Content-Type", "application/json")
		switch org {
		case "unauthorized":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"message": "Bad credentials", "documentation_url": "https://docs.github.com/rest"}`))
		case "forbidden":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message": "Resource not accessible by integration", "documentation_url": "https://docs.github.com/rest/orgs/webhooks#list-organization-webhooks"}`))
		case "primary":
			header.Set("X-RateLimit-Limit", "5000")
			header.Set("X-RateLimit-Remaining", "0")
			header.Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message": "API rate limit exceeded for user ID 1.", "documentation_url": "https://docs.github.com/rest/overview/rate-limits-for-the-rest-api"}`))
		case "secondary":
			header.Set("Retry-After", "60")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message": "You have exceeded a secondary rate limit. Please wait a few minutes before you try again.", "documentation_url": "https://docs.github.com/rest/overview/rate-limits-for-the-rest-api#about-secondary-rate-limits"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message": "Not Found"}`))
		}
	}))
	t.Cleanup(forge.Close)

	credentials := t.TempDir()
	writeFile(t, credentials, "admin-password", adminPassword+"\n")
	writeFile(t, credentials, "github-token", "ghp_0000000000000000000000000000000000\n")
	t.Setenv("CREDENTIALS_DIRECTORY", credentials)
	t.Setenv("NOTIFY_SOCKET", "")
	state := fmt.Sprintf(`
admin:
  username: admin
  email: admin@example.com
  password: {_secret: admin-password}
controller:
  metadata_url: %[1]s/api/v1/metadata
  callback_url: %[1]s/api/v1/callbacks
  agent_url: %[1]s/agent
  webhook_url: %[1]s/webhooks
github:
  endpoints:
    ghes:
      api_base_url: %[2]s/api/v3
      base_url: %[2]s
      upload_base_url: %[2]s/api/uploads
  credentials:
    main:
      endpoint: ghes
      pat:
        oauth2_token: {_secret: github-token}
`, url, forge.URL)
	mustExecute(t, "apply", "-url", url, writeFile(t, t.TempDir(), "garm.yaml", state))

	client, err := garmclient.NewClient(url)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Login(t.Context(), "admin", adminPassword); err != nil {
		t.Fatal(err)
	}
	orgs := map[string]string{}
	for _, name := range []string{"unauthorized", "forbidden", "primary", "secondary"} {
		org, err := client.CreateEntity(t.Context(), garmclient.Organization, garmclient.CreateEntityParams{
			Name: name, CredentialsName: "main", WebhookSecret: "secret",
		})
		if err != nil {
			t.Fatal(err)
		}
		orgs[name] = org.ID
	}

	// Garm v0.2.2 passes the 403 on with the error of go-github, which
	// refuses the second request itself while a rate limit lasts.
	hooks := func(org string) string {
		return "error fetching webhook info: error listing hooks: error fetching hooks: forbidden: GET " +
			forge.URL + "/api/v3/orgs/" + org + "/hooks?per_page=100: 403 "
	}
	for _, tt := range []struct {
		org     string
		is      func(error) bool
		details string
	}{
		{org: "unauthorized", is: garmclient.IsForgeUnauthorized},
		{org: "forbidden", is: garmclient.IsPermissionDenied, details: hooks("forbidden") + "Resource not accessible by integration []"},
		{org: "primary", is: garmclient.IsRateLimited, details: hooks("primary") + "API rate limit exceeded for user ID 1. [rate reset in "},
		{org: "primary", is: garmclient.IsRateLimited, details: hooks("primary") + "API rate limit of 5000 still exceeded until "},
		{org: "secondary", is: garmclient.IsRateLimited, details: hooks("secondary") + "You have exceeded a secondary rate limit. "},
		{org: "secondary", is: garmclient.IsRateLimited, details: hooks("secondary") + "API secondary rate limit exceeded until "},
	} {
		_, err := client.GetWebhook(t.Context(), garmclient.Organization, orgs[tt.org])
		var classes int
		for _, is := range []func(error) bool{garmclient.IsForgeUnauthorized, garmclient.IsPermissionDenied, garmclient.IsRateLimited} {
			if is(err) {
				classes++
			}
		}
		var apiErr *garmclient.Error
		switch {
		case !hasV022:
			if !garmclient.IsServerError(err) || classes != 0 {
				t.Errorf("GetWebhook() of %s with garm %s: error = %v, want a server error", tt.org, version, err)
			}
		case !errors.As(err, &apiErr) || !tt.is(err) || classes != 1 || !strings.HasPrefix(apiErr.Details, tt.details):
			t.Errorf("GetWebhook() of %s with garm %s: error = %v, want it classified like the details %q", tt.org, version, err, tt.details)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if want := map[string]int{"unauthorized": 1, "forbidden": 1, "primary": 1, "secondary": 1}; !maps.Equal(hookReads, want) {
		t.Errorf("requests for webhooks = %v, want %v", hookReads, want)
	}
}
