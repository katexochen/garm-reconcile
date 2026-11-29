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

package reconcile_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/cloudbase/garm/params"

	"github.com/katexochen/garm-reconcile/internal/config"
	"github.com/katexochen/garm-reconcile/internal/garm"
	"github.com/katexochen/garm-reconcile/internal/garm/garmtest"
)

// withForgeInstance returns a desired state with a forge instance of the
// Gitea endpoint, which has a pool.
func withForgeInstance() *config.Config {
	cfg := withGitea()
	global := pool()
	global.Tags = []string{"global"}
	cfg.Gitea.ForgeInstances = map[string]config.Entity{
		"local": {CredentialsName: "main", Pools: map[string]config.Pool{"global": global}},
	}
	return cfg
}

// changeForgeInstance changes what cfg declares for the forge instance.
func changeForgeInstance(cfg *config.Config, change func(*config.Entity)) {
	instance := cfg.Gitea.ForgeInstances["local"]
	change(&instance)
	cfg.Gitea.ForgeInstances["local"] = instance
}

func forgeInstance(t *testing.T, st *garmtest.State) (*garmtest.Entity, *params.Pool) {
	t.Helper()
	instances := st.Entities[garm.ForgeInstance]
	if len(instances) != 1 {
		t.Fatalf("forge instances = %+v, want one", instances)
	}
	for _, p := range st.Pools {
		if p.ForgeInstanceID == instances[0].ID {
			return instances[0], p
		}
	}
	return instances[0], nil
}

func TestForgeInstances(t *testing.T) {
	cfg := withForgeInstance()
	srv := garmtest.NewServer(t)

	changes := run{srv: srv, cfg: cfg}.ensure(t)
	assertEqual(t, "changes", changes[len(changes)-2:], []string{
		"create gitea forge instance local",
		"create gitea forge instance pool local/global",
	})
	var poolID string
	srv.State(func(st *garmtest.State) {
		instance, pool := forgeInstance(t, st)
		assertEqual(t, "endpoint", instance.Endpoint.Name, "local")
		assertEqual(t, "credentials", instance.CredentialsName, "main")
		if instance.WebhookSecret == "" {
			t.Error("the forge instance was created without a webhook secret")
		}
		if pool == nil {
			t.Fatal("the forge instance has no pool")
		}
		assertEqual(t, "pool prefix", pool.Prefix, "global")
		assertEqual(t, "template of the pool", pool.TemplateName, "gitea_linux")
		poolID = pool.ID
	})
	assertEqual(t, "changes of the second run", run{srv: srv, cfg: cfg}.prune(t), nil)

	// Garm changes these in place, and the credentials only for others
	// of the same endpoint.
	cfg.Gitea.Credentials["second"] = config.Credentials{Endpoint: "local", PAT: &config.PAT{OAuth2Token: "second_token"}}
	changeForgeInstance(cfg, func(instance *config.Entity) {
		instance.CredentialsName = "second"
		instance.PoolBalancerType = params.PoolBalancerTypePack
		instance.AgentMode = true
		instance.WebhookSecret = "declared"
		global := instance.Pools["global"]
		global.MaxRunners = 4
		instance.Pools["global"] = global
	})
	want := []string{
		"create gitea credentials second",
		"update gitea forge instance local (credentials_name, pool_balancer_type, agent_mode)",
		"update gitea forge instance pool local/global (max_runners)",
	}
	assertEqual(t, "changes to plan", run{srv: srv, cfg: cfg, dryRun: true}.ensure(t), want)
	assertEqual(t, "changes", run{srv: srv, cfg: cfg}.ensure(t), want)
	srv.State(func(st *garmtest.State) {
		instance, pool := forgeInstance(t, st)
		assertEqual(t, "credentials", instance.CredentialsName, "second")
		assertEqual(t, "balancer", instance.PoolBalancerType, params.PoolBalancerTypePack)
		assertEqual(t, "agent mode", instance.AgentMode, true)
		assertEqual(t, "webhook secret", instance.WebhookSecret, "declared")
		assertEqual(t, "pool", pool.ID, poolID)
		assertEqual(t, "max runners", pool.MaxRunners, 4)
	})
	assertEqual(t, "changes of the second run", run{srv: srv, cfg: cfg}.prune(t), nil)

	// What is no longer declared goes back to garm's default.
	changeForgeInstance(cfg, func(instance *config.Entity) {
		instance.PoolBalancerType = ""
		instance.AgentMode = false
	})
	want = []string{"update gitea forge instance local (pool_balancer_type, agent_mode)"}
	assertEqual(t, "changes", run{srv: srv, cfg: cfg}.ensure(t), want)
	srv.State(func(st *garmtest.State) {
		instance, _ := forgeInstance(t, st)
		assertEqual(t, "balancer", instance.PoolBalancerType, params.PoolBalancerTypeRoundRobin)
		assertEqual(t, "agent mode", instance.AgentMode, false)
	})

	// A forge instance that is not declared goes after its pools, which
	// garm requires, and these after their runners finished their jobs.
	srv.State(func(st *garmtest.State) {
		st.Instances = []*params.Instance{runner("global-busy", poolID, params.RunnerActive)}
	})
	delete(cfg.Gitea.ForgeInstances, "local")
	want = []string{"delete gitea forge instance pool local/global", "delete gitea forge instance local"}
	assertEqual(t, "changes to plan", run{srv: srv, cfg: cfg, dryRun: true}.prune(t), want)
	var progress []string
	onProgress := func(msg string) {
		progress = append(progress, msg)
		srv.State(func(st *garmtest.State) {
			_, pool := forgeInstance(t, st)
			assertEqual(t, "pool enabled while waiting", pool.Enabled, false)
			st.Instances[0].RunnerStatus = params.RunnerTerminated
		})
	}
	assertEqual(t, "changes", run{srv: srv, cfg: cfg, progress: onProgress}.prune(t), want)
	assertEqual(t, "progress", progress, []string{"waiting for the runners of gitea forge instance pool local/global"})
	srv.State(func(st *garmtest.State) {
		assertEqual(t, "forge instances", len(st.Entities[garm.ForgeInstance]), 0)
		assertEqual(t, "runners", len(st.Instances), 0)
		for _, p := range st.Pools {
			if p.ForgeInstanceID != "" {
				t.Errorf("pool %s of a forge instance is left", p.Prefix)
			}
		}
	})
}

// garm refuses to delete templates and credentials that a forge instance
// uses, so it is deleted before them.
func TestPruneDeletesForgeInstanceBeforeWhatItUses(t *testing.T) {
	cfg := withForgeInstance()
	cfg.Gitea.Credentials["instance"] = config.Credentials{Endpoint: "local", PAT: &config.PAT{OAuth2Token: "instance_token"}}
	cfg.Gitea.Templates["global"] = config.Template{OSType: "linux", Data: "#!/bin/sh"}
	changeForgeInstance(cfg, func(instance *config.Entity) {
		instance.CredentialsName = "instance"
		global := instance.Pools["global"]
		global.Template = "global"
		instance.Pools["global"] = global
	})
	srv := initialized(t, cfg)

	cfg = withGitea()
	want := []string{
		"delete gitea forge instance pool local/global",
		"delete gitea forge instance local",
		"delete gitea template global",
		"delete gitea credentials instance",
	}
	assertEqual(t, "changes to plan", run{srv: srv, cfg: cfg, dryRun: true}.prune(t), want)
	assertEqual(t, "changes", run{srv: srv, cfg: cfg}.prune(t), want)
	assertEqual(t, "changes of the second run", run{srv: srv, cfg: cfg}.prune(t), nil)
}

func TestWebhookOfForgeInstance(t *testing.T) {
	cfg := withForgeInstance()
	changeForgeInstance(cfg, func(instance *config.Entity) { instance.InstallWebhook = true })
	srv := garmtest.NewServer(t)
	// Garm v0.2.2 reports installing any webhook in Gitea as failed.
	srv.State(func(st *garmtest.State) { st.ManageWebhooks, st.MisreportedWebhookInstalls = true, true })
	installed := func() *params.HookInfo {
		var hook *params.HookInfo
		srv.State(func(st *garmtest.State) {
			instance, _ := forgeInstance(t, st)
			hook = instance.Webhook
		})
		return hook
	}

	changes := run{srv: srv, cfg: cfg}.ensure(t)
	assertEqual(t, "changes", changes[len(changes)-3:], []string{
		"create gitea forge instance local",
		"create gitea system webhook local",
		"create gitea forge instance pool local/global",
	})
	if hook := installed(); hook == nil || !strings.HasPrefix(hook.URL, cfg.Controller.WebhookURL+"/") {
		t.Errorf("webhook of the forge instance = %+v, want one for the controller", hook)
	}
	assertEqual(t, "changes of the second run", run{srv: srv, cfg: cfg}.ensure(t), nil)

	cfg.Controller.WebhookURL = "https://new.example.com/webhooks"
	want := []string{
		"delete gitea system webhook local",
		"update controller (webhook_url)",
		"create gitea system webhook local",
	}
	assertEqual(t, "changes to plan", run{srv: srv, cfg: cfg, dryRun: true}.ensure(t), want)
	assertEqual(t, "changes", run{srv: srv, cfg: cfg}.ensure(t), want)
	if hook := installed(); hook == nil || !strings.HasPrefix(hook.URL, "https://new.example.com/webhooks/") {
		t.Errorf("webhook of the forge instance = %+v, want one for the new URL", hook)
	}

	changeForgeInstance(cfg, func(instance *config.Entity) { instance.InstallWebhook = false })
	assertEqual(t, "changes", run{srv: srv, cfg: cfg}.ensure(t), []string{"delete gitea system webhook local"})
	assertEqual(t, "webhook", installed(), nil)

	// A system webhook that was added by hand is left alone.
	srv.State(func(st *garmtest.State) {
		instance, _ := forgeInstance(t, st)
		instance.Webhook = &params.HookInfo{ID: 1, URL: cfg.Controller.WebhookURL}
	})
	assertEqual(t, "changes without a declared webhook", run{srv: srv, cfg: cfg}.ensure(t), nil)
	changeForgeInstance(cfg, func(instance *config.Entity) { instance.InstallWebhook = true })
	assertEqual(t, "changes with a declared webhook", run{srv: srv, cfg: cfg}.ensure(t), nil)
	exported := exportedState(t, srv, cfg.Admin)
	assertEqual(t, "exported webhook added by hand", exported.Gitea.ForgeInstances["local"].InstallWebhook, false)
}

func TestDryRunWithNewForgeInstance(t *testing.T) {
	srv := initialized(t, withGitea())
	srv.State(func(st *garmtest.State) { st.ManageWebhooks = true })
	cfg := withForgeInstance()
	changeForgeInstance(cfg, func(instance *config.Entity) { instance.InstallWebhook = true })

	changes := run{srv: srv, cfg: cfg, dryRun: true}.ensure(t)
	assertEqual(t, "changes", changes, []string{
		"create gitea forge instance local",
		"create gitea system webhook local",
		"create gitea forge instance pool local/global",
	})
	assertEqual(t, "mutations", takeMutations(srv), nil)
}

// A controller that is not known to have forge instances is not asked for
// them: garm v0.2.1 would fail the request.
func TestForgeInstancesOfUnknownReleaseAreLeftAlone(t *testing.T) {
	for _, version := range releasesWithoutV022 {
		srv := initialized(t, withForgeInstance())
		srv.State(func(st *garmtest.State) { st.Controller.Version = version })

		cfg := withGitea()
		r := run{srv: srv, cfg: cfg}
		assertEqual(t, "changes with garm "+version, r.ensure(t), nil)
		assertEqual(t, "changes to prune with garm "+version, r.prune(t), nil)
		srv.State(func(st *garmtest.State) {
			if _, pool := forgeInstance(t, st); pool == nil {
				t.Errorf("the pool of the forge instance is gone with garm %s", version)
			}
		})

		exported := exportedState(t, srv, cfg.Admin)
		assertEqual(t, "exported forge instances with garm "+version, exported.Gitea.ForgeInstances, nil)
		assertEqual(t, "changes with the exported state and garm "+version, run{srv: srv, cfg: exported, dryRun: true}.prune(t), nil)
	}
}

func TestExportForgeInstances(t *testing.T) {
	cfg := withForgeInstance()
	changeForgeInstance(cfg, func(instance *config.Entity) {
		instance.InstallWebhook = true
		instance.PoolBalancerType = params.PoolBalancerTypePack
		instance.AgentMode = true
		global := instance.Pools["global"]
		global.Template = "nixos"
		global.ExtraSpecs = json.RawMessage(`{"disable_updates":true}`)
		instance.Pools["global"] = global
	})
	srv := garmtest.NewServer(t)
	srv.State(func(st *garmtest.State) { st.ManageWebhooks = true })
	run{srv: srv, cfg: cfg}.ensure(t)
	takeMutations(srv)

	exported, err := export(t, srv, cfg.Admin)
	if err != nil {
		t.Fatalf("Export(): %v", err)
	}
	data, err := config.Marshal(exported)
	if err != nil {
		t.Fatalf("Marshal(): %v", err)
	}
	want := `
  forge_instances:
    local:
      agent_mode: true
      credentials_name: main
      install_webhook: true
      pool_balancer_type: pack
      pools:
        global:
          enable_shell: false
          enabled: true
          extra_specs:
            disable_updates: true
          flavor: default
          image: ubuntu
          max_runners: 2
          os_arch: amd64
          os_type: linux
          provider_name: incus
          runner_bootstrap_timeout: 20
          tags:
          - global
          template: nixos
`
	if !strings.Contains(string(data), want) {
		t.Errorf("state file:\n%s\nwant it to contain:%s", data, want)
	}

	state := exportedState(t, srv, cfg.Admin)
	r := run{srv: srv, cfg: state, dryRun: true}
	assertEqual(t, "changes with the exported state", r.prune(t), nil)
	assertEqual(t, "requests that change the controller", takeMutations(srv), nil)
}

// Garm only creates a forge instance for the endpoint spelled the way it
// spells it, unlike how it matches endpoints elsewhere.
func TestForgeInstanceOfEndpointSpelledOtherwise(t *testing.T) {
	cfg := withForgeInstance()
	srv := garmtest.NewServer(t)
	srv.State(func(st *garmtest.State) {
		declared := cfg.Gitea.Endpoints["local"]
		st.Endpoints = append(st.Endpoints, &params.ForgeEndpoint{
			Name: "Local", EndpointType: params.GiteaEndpointType,
			APIBaseURL: declared.APIBaseURL, BaseURL: declared.BaseURL, ToolsMetadataURL: declared.ToolsMetadataURL,
			UseInternalToolsMetadata: new(false),
		})
	})

	changes := run{srv: srv, cfg: cfg}.ensure(t)
	assertEqual(t, "changes", changes[len(changes)-2:], []string{
		"create gitea forge instance local",
		"create gitea forge instance pool local/global",
	})
	srv.State(func(st *garmtest.State) {
		instance, _ := forgeInstance(t, st)
		assertEqual(t, "endpoint", instance.Endpoint.Name, "Local")
	})

	// The forge instance is the declared one, which is updated in place
	// and kept.
	changeForgeInstance(cfg, func(instance *config.Entity) { instance.AgentMode = true })
	assertEqual(t, "changes", run{srv: srv, cfg: cfg}.ensure(t), []string{"update gitea forge instance local (agent_mode)"})
	assertEqual(t, "changes to prune", run{srv: srv, cfg: cfg}.prune(t), nil)
	srv.State(func(st *garmtest.State) {
		instance, pool := forgeInstance(t, st)
		assertEqual(t, "agent mode", instance.AgentMode, true)
		if pool == nil {
			t.Error("the pool of the forge instance is gone")
		}
	})
	exported := exportedState(t, srv, cfg.Admin)
	assertEqual(t, "changes with the exported state", run{srv: srv, cfg: exported, dryRun: true}.prune(t), nil)
}

// An organization can have the name of the endpoint of a forge instance.
func TestOrganizationNamedLikeForgeInstance(t *testing.T) {
	cfg := withForgeInstance()
	instance := cfg.Gitea.ForgeInstances["local"]
	instance.InstallWebhook = true
	cfg.Gitea.ForgeInstances["local"] = instance
	cfg.Gitea.Organizations = map[string]config.Entity{"local": instance}
	srv := garmtest.NewServer(t)
	srv.State(func(st *garmtest.State) { st.ManageWebhooks = true })

	changes := run{srv: srv, cfg: cfg}.ensure(t)
	assertEqual(t, "changes", changes[len(changes)-6:], []string{
		"create gitea organization local",
		"create gitea webhook local",
		"create gitea pool local/global",
		"create gitea forge instance local",
		"create gitea system webhook local",
		"create gitea forge instance pool local/global",
	})
	assertEqual(t, "changes of the second run", run{srv: srv, cfg: cfg}.prune(t), nil)

	delete(cfg.Gitea.Organizations, "local")
	assertEqual(t, "changes to prune", run{srv: srv, cfg: cfg}.prune(t), []string{
		"delete gitea pool local/global",
		"delete gitea organization local",
	})
	srv.State(func(st *garmtest.State) {
		if _, pool := forgeInstance(t, st); pool == nil {
			t.Error("the pool of the forge instance is gone")
		}
	})
}

// A build of garm that does not tell its release may have forge instances,
// whose credentials garm fails to delete. Garm v0.2.1 has none.
func TestCredentialsOfUnmanagedForgeInstance(t *testing.T) {
	for version, hint := range map[string]string{"": ": if a forge instance uses the credentials, declare them", "v0.2.1": ""} {
		cfg := withForgeInstance()
		cfg.Gitea.Credentials["instance"] = config.Credentials{Endpoint: "local", PAT: &config.PAT{OAuth2Token: "instance_token"}}
		changeForgeInstance(cfg, func(instance *config.Entity) { instance.CredentialsName = "instance" })
		srv := initialized(t, cfg)
		srv.State(func(st *garmtest.State) { st.Controller.Version = version })

		rec, _ := run{srv: srv, cfg: withGitea()}.reconciler(t)
		if err := rec.Ensure(context.Background()); err != nil {
			t.Fatal(err)
		}
		err := rec.Prune(context.Background())
		want := "delete gitea credentials instance: garm: Server error (HTTP 500)" + hint
		if err == nil || err.Error() != want {
			t.Errorf("Prune() with garm %q = %v, want %s", version, err, want)
		}
	}
}
