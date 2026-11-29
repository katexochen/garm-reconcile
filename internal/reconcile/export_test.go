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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"

	"github.com/cloudbase/garm/params"

	"github.com/katexochen/garm-reconcile/internal/config"
	"github.com/katexochen/garm-reconcile/internal/garm"
	"github.com/katexochen/garm-reconcile/internal/garm/garmtest"
	"github.com/katexochen/garm-reconcile/internal/reconcile"
)

func export(t *testing.T, srv *garmtest.Server, admin config.Admin) (*config.Config, error) {
	t.Helper()
	cfg, _, err := exportWithRefused(t, srv, admin)
	return cfg, err
}

// exportWithRefused exports like export, and also returns what the desired
// state would be refused for.
func exportWithRefused(t *testing.T, srv *garmtest.Server, admin config.Admin) (cfg *config.Config, refused, err error) {
	t.Helper()
	client, err := garm.NewClient(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	client.ReadOnly()
	if err := reconcile.Login(context.Background(), client, admin.Username, admin.Password); err != nil {
		return nil, nil, err
	}
	return reconcile.Export(context.Background(), client, admin.Username)
}

// exportedState exports the controller and reads the result back like a
// state file, with the secrets garm keeps to itself filled in.
func exportedState(t *testing.T, srv *garmtest.Server, admin config.Admin) *config.Config {
	t.Helper()
	cfg, err := export(t, srv, admin)
	if err != nil {
		t.Fatalf("Export(): %v", err)
	}
	data, err := config.Marshal(cfg)
	if err != nil {
		t.Fatalf("Marshal(): %v", err)
	}
	if strings.Contains(string(data), admin.Password) {
		t.Errorf("the state file has the password of the admin:\n%s", data)
	}
	if _, err := config.Parse(data, config.PlaceholderSecrets); err == nil || !strings.Contains(err.Error(), "admin.email: the placeholder") {
		t.Errorf("Parse() = %v, want it to reject the placeholder for the email", err)
	}
	data = bytes.ReplaceAll(data, []byte(config.Placeholder("the email of the admin user")), []byte(admin.Email))
	cfg, err = config.Parse(data, func(ref string) (string, error) {
		if ref == config.AdminPasswordSecret {
			return admin.Password, nil
		}
		return "secret of " + ref, nil
	})
	if err != nil {
		t.Fatalf("Parse(): %v\n%s", err, data)
	}
	return cfg
}

func TestExportedStateChangesNothing(t *testing.T) {
	everything := withGitea()
	everything.GitHub.Templates = map[string]config.Template{
		"custom": {Description: "for custom images", OSType: "linux", Data: "#!/bin/sh\necho install"},
	}
	org := everything.GitHub.Organizations["my-org"]
	org.InstallWebhook = true
	org.PoolBalancerType = params.PoolBalancerTypePack
	org.ScaleSets = map[string]config.ScaleSet{"coco-set": scaleSet(), "custom": scaleSet()}
	custom := org.ScaleSets["custom"]
	custom.Prefix = "custom"
	custom.Template = "custom"
	custom.OSArch = "ppc64le"
	custom.ExtraSpecs = json.RawMessage(`{"disable_updates":true}`)
	org.ScaleSets["custom"] = custom
	withSpecs := pool()
	withSpecs.Template = "custom"
	withSpecs.OSArch = "riscv64"
	withSpecs.RunnerBootstrapTimeout = 5
	withSpecs.ExtraSpecs = json.RawMessage(`{"extra_packages":["git"]}`)
	withSpecs.Proxy = "egress"
	org.Pools["specs"] = withSpecs
	everything.GitHub.Organizations["my-org"] = org
	everything.Proxies = map[string]config.Proxy{
		"egress": {HTTPProxy: "http://proxy.example.com:3128", NoProxy: "localhost", Username: "garm", Password: "hunter2"},
		"unused": {Description: "not in use", HTTPSProxy: "http://proxy.example.com:3128"},
	}
	giteaPool := everything.Gitea.Repositories["owner/repo"].Pools["coco"]
	giteaPool.Proxy = "unused"
	everything.Gitea.Repositories["owner/repo"].Pools["coco"] = giteaPool
	instancePool := pool()
	instancePool.Template = "nixos"
	instancePool.Proxy = "egress"
	everything.Gitea.ForgeInstances = map[string]config.Entity{"local": {
		CredentialsName:  "main",
		InstallWebhook:   true,
		PoolBalancerType: params.PoolBalancerTypePack,
		AgentMode:        true,
		Pools:            map[string]config.Pool{"global": instancePool},
	}}
	everything.Controller.MinimumJobAgeBackoff = new(uint)
	everything.Controller.GARMAgentVersion = "v0.1.1"
	everything.Controller.AllowInsecureGARMAgent = true
	everything.Controller.GARMAgentReleasesURL = "https://mirror.example.com/releases"
	everything.Controller.EnableAgentToolsSync = true
	everything.Controller.CACertBundle = garmtest.Certificate(t)
	creds := everything.GitHub.Credentials["main"]
	creds.ReserveUsageEnabled = true
	creds.ReserveUsagePercentage = 10
	everything.GitHub.Credentials["main"] = creds

	tests := map[string]*config.Config{
		"minimal":    desiredState(),
		"everything": everything,
	}
	for name, cfg := range tests {
		t.Run(name, func(t *testing.T) {
			srv := garmtest.NewServer(t)
			srv.State(func(st *garmtest.State) { st.ManageWebhooks = true })
			run{srv: srv, cfg: cfg}.ensure(t)
			takeMutations(srv)

			exported := exportedState(t, srv, cfg.Admin)
			r := run{srv: srv, cfg: exported, dryRun: true}
			assertEqual(t, "changes", r.ensure(t), nil)
			assertEqual(t, "pruned", r.prune(t), nil)
			assertEqual(t, "requests that change the controller", takeMutations(srv), nil)

			// Everything that was declared is in the exported state.
			assertEqual(t, "github pools", len(exported.GitHub.Organizations["my-org"].Pools), len(cfg.GitHub.Organizations["my-org"].Pools))
			assertEqual(t, "github scale sets", len(exported.GitHub.Organizations["my-org"].ScaleSets), len(cfg.GitHub.Organizations["my-org"].ScaleSets))
			for prefix, pool := range cfg.GitHub.Organizations["my-org"].Pools {
				assertEqual(t, "architecture of pool "+prefix, exported.GitHub.Organizations["my-org"].Pools[prefix].OSArch, pool.OSArch)
			}
			for name, set := range cfg.GitHub.Organizations["my-org"].ScaleSets {
				assertEqual(t, "architecture of scale set "+name, exported.GitHub.Organizations["my-org"].ScaleSets[name].OSArch, set.OSArch)
			}
			assertEqual(t, "agent version", exported.Controller.GARMAgentVersion, cfg.Controller.GARMAgentVersion)
			assertEqual(t, "releases URL", exported.Controller.GARMAgentReleasesURL, cfg.Controller.GARMAgentReleasesURL)
			assertEqual(t, "tools sync", exported.Controller.EnableAgentToolsSync, cfg.Controller.EnableAgentToolsSync)
			assertEqual(t, "CA bundle", exported.Controller.CACertBundle, cfg.Controller.CACertBundle)
			assertEqual(t, "insecure agent", exported.Controller.AllowInsecureGARMAgent, cfg.Controller.AllowInsecureGARMAgent)
			assertEqual(t, "github templates", exported.GitHub.Templates, cfg.GitHub.Templates)
			assertEqual(t, "proxies", len(exported.Proxies), len(cfg.Proxies))
			assertEqual(t, "proxy of the github pool", exported.GitHub.Organizations["my-org"].Pools["specs"].Proxy, cfg.GitHub.Organizations["my-org"].Pools["specs"].Proxy)
			assertEqual(t, "proxy of the gitea pool", exported.Gitea.Repositories["owner/repo"].Pools["coco"].Proxy, cfg.Gitea.Repositories["owner/repo"].Pools["coco"].Proxy)
			assertEqual(t, "reserve", exported.GitHub.Credentials["main"].ReserveUsageEnabled, cfg.GitHub.Credentials["main"].ReserveUsageEnabled)
			assertEqual(t, "reserved percentage", exported.GitHub.Credentials["main"].ReserveUsagePercentage, cfg.GitHub.Credentials["main"].ReserveUsagePercentage)
			assertEqual(t, "gitea endpoints", exported.Gitea.Endpoints, cfg.Gitea.Endpoints)
			assertEqual(t, "gitea repositories", len(exported.Gitea.Repositories), len(cfg.Gitea.Repositories))
			for name, instance := range cfg.Gitea.ForgeInstances {
				got := exported.Gitea.ForgeInstances[name]
				assertEqual(t, "pools of forge instance "+name, len(got.Pools), len(instance.Pools))
				got.Pools, instance.Pools = nil, nil
				assertEqual(t, "forge instance "+name, got, instance)
			}
			assertEqual(t, "gitea forge instances", len(exported.Gitea.ForgeInstances), len(cfg.Gitea.ForgeInstances))
			assertEqual(t, "webhook", exported.GitHub.Organizations["my-org"].InstallWebhook, cfg.GitHub.Organizations["my-org"].InstallWebhook)
		})
	}
}

func TestExportedStateFile(t *testing.T) {
	cfg := desiredState()
	delete(cfg.GitHub.Repositories, "owner/repo")
	delete(cfg.GitHub.Enterprises, "corp")
	cfg.Proxies = map[string]config.Proxy{
		"egress": {HTTPProxy: "http://proxy.example.com:3128", NoProxy: "localhost", Username: "garm", Password: "hunter2"},
	}
	declared := pool()
	declared.Proxy = "egress"
	cfg.GitHub.Organizations["my-org"].Pools["coco"] = declared
	srv := initialized(t, cfg)
	// Of the endpoint garm ships, the state file has what differs from it.
	srv.State(func(st *garmtest.State) { st.Endpoints[0].ToolsMetadataURL = "https://tools.example.com/releases" })

	exported, err := export(t, srv, cfg.Admin)
	if err != nil {
		t.Fatalf("Export(): %v", err)
	}
	data, err := config.Marshal(exported)
	if err != nil {
		t.Fatalf("Marshal(): %v", err)
	}
	want := `admin:
  email: '<fill in: the email of the admin user>'
  password:
    _secret: garm-admin-password
  username: admin
controller:
  agent_url: http://garm/agent
  callback_url: http://garm/api/v1/callbacks
  metadata_url: http://garm/api/v1/metadata
  minimum_job_age_backoff: 30
  webhook_url: http://garm/webhooks
github:
  credentials:
    main:
      endpoint: github.com
      pat:
        oauth2_token:
          _secret: github-main-token
  endpoints:
    github.com:
      description: The github.com endpoint
      tools_metadata_url: https://tools.example.com/releases
  organizations:
    my-org:
      credentials_name: main
      pools:
        coco:
          enable_shell: false
          enabled: true
          flavor: default
          image: ubuntu
          max_runners: 2
          os_arch: amd64
          os_type: linux
          provider_name: incus
          proxy: egress
          runner_bootstrap_timeout: 20
          tags:
          - coco
          - linux
proxies:
  egress:
    http_proxy: http://proxy.example.com:3128
    no_proxy: localhost
    password:
      _secret: proxy-egress-password
    username: garm
`
	if string(data) != want {
		t.Errorf("state file:\n%s\nwant:\n%s", data, want)
	}
}

// The endpoint garm ships is exported with what differs from the way garm
// ships it, for every release that is reconciled.
func TestExportDefaultEndpoint(t *testing.T) {
	const tools = "https://tools.example.com/releases"
	bundle := garmtest.Certificate(t)
	tests := map[string]struct {
		change func(*params.ForgeEndpoint)
		// want is the exported endpoint, apart from its tools metadata
		// URL. It is nil if the endpoint is not exported.
		want *config.Endpoint
		// inUse tells whether credentials use the endpoint, which is when
		// garm keeps its URLs.
		inUse bool
	}{
		"untouched": {change: func(*params.ForgeEndpoint) {}, inUse: true},
		"description": {
			change: func(e *params.ForgeEndpoint) { e.Description = "changed by hand" },
			want:   &config.Endpoint{Description: "changed by hand"},
			inUse:  true,
		},
		"no description": {
			change: func(e *params.ForgeEndpoint) { e.Description = "" },
			want:   &config.Endpoint{},
			inUse:  true,
		},
		"CA bundle": {
			change: func(e *params.ForgeEndpoint) { e.CACertBundle = []byte(bundle) },
			want:   &config.Endpoint{Description: "The github.com endpoint", CACertBundle: bundle},
			inUse:  true,
		},
		"URL": {
			change: func(e *params.ForgeEndpoint) { e.BaseURL = "https://proxy.example.com" },
			want:   &config.Endpoint{Description: "The github.com endpoint", BaseURL: "https://proxy.example.com"},
		},
		"all URLs": {
			change: func(e *params.ForgeEndpoint) {
				e.APIBaseURL, e.BaseURL, e.UploadBaseURL = "https://proxy.example.com/api", "https://proxy.example.com", "https://proxy.example.com/uploads"
			},
			want: &config.Endpoint{
				Description: "The github.com endpoint",
				APIBaseURL:  "https://proxy.example.com/api", BaseURL: "https://proxy.example.com", UploadBaseURL: "https://proxy.example.com/uploads",
			},
		},
	}
	// Only garm v0.2.2 is known to have the tools metadata URL.
	for version, managesTools := range map[string]bool{"v0.2.2": true, "v0.2.1": false, "": false} {
		for name, tt := range tests {
			for _, withTools := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s of garm %q, tools metadata URL %t", name, version, withTools), func(t *testing.T) {
					cfg := desiredState()
					if !tt.inUse {
						cfg = withUnusedDefaultEndpoint()
					}
					srv := initialized(t, cfg)
					srv.State(func(st *garmtest.State) {
						st.Controller.Version = version
						tt.change(st.Endpoints[0])
						if withTools {
							st.Endpoints[0].ToolsMetadataURL = tools
						}
					})
					before := defaultEndpoint(srv)

					want := maps.Clone(cfg.GitHub.Endpoints)
					if want == nil {
						want = map[string]config.Endpoint{}
					}
					switch {
					case tt.want != nil:
						want["github.com"] = *tt.want
					case withTools && managesTools:
						want["github.com"] = config.Endpoint{Description: "The github.com endpoint"}
					}
					if endpoint, ok := want["github.com"]; ok && withTools && managesTools {
						endpoint.ToolsMetadataURL = tools
						want["github.com"] = endpoint
					}
					if len(want) == 0 {
						want = nil
					}

					exported := exportedState(t, srv, cfg.Admin)
					assertEqual(t, "exported endpoints", exported.GitHub.Endpoints, want)
					r := run{srv: srv, cfg: exported, dryRun: true}
					assertEqual(t, "changes", r.ensure(t), nil)
					assertEqual(t, "pruned", r.prune(t), nil)
					assertEqual(t, "requests that change the controller", takeMutations(srv), nil)
					assertEqual(t, "changes of apply", run{srv: srv, cfg: exported}.prune(t), nil)
					assertEqual(t, "endpoint", defaultEndpoint(srv), before)
				})
			}
		}
	}
}

func TestExportKeepsWhatAStateFileCannotDeclare(t *testing.T) {
	cfg := desiredState()
	srv := initialized(t, cfg)
	srv.State(func(st *garmtest.State) { st.Pools[0].Prefix = "CoCo" })

	exported, err := export(t, srv, cfg.Admin)
	if err != nil {
		t.Fatalf("Export(): %v", err)
	}
	if _, ok := exported.GitHub.Organizations["my-org"].Pools["CoCo"]; !ok {
		t.Errorf("pools = %+v, want the pool under its prefix", exported.GitHub.Organizations["my-org"].Pools)
	}
	err = exported.Validate()
	want := "github.organizations.my-org.pools.CoCo"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("Validate() = %v, want it to contain %q", err, want)
	}
}

func TestExportManualWebhook(t *testing.T) {
	cfg := withWebhook()
	srv := garmtest.NewServer(t)
	srv.State(func(st *garmtest.State) { st.ManageWebhooks = true })
	run{srv: srv, cfg: cfg}.ensure(t)
	exported := exportedState(t, srv, cfg.Admin)
	assertEqual(t, "webhook of garm", exported.GitHub.Organizations["my-org"].InstallWebhook, true)

	srv.State(func(st *garmtest.State) {
		st.Entities[garm.Organization][0].Webhook.URL = cfg.Controller.WebhookURL
	})
	exported = exportedState(t, srv, cfg.Admin)
	assertEqual(t, "webhook added by hand", exported.GitHub.Organizations["my-org"].InstallWebhook, false)
	assertEqual(t, "changes", run{srv: srv, cfg: exported, dryRun: true}.prune(t), nil)
}

func TestExportAppCredentials(t *testing.T) {
	cfg, _ := withAppCredentials(t)
	srv := initialized(t, cfg)

	exported, err := export(t, srv, cfg.Admin)
	if err != nil {
		t.Fatalf("Export(): %v", err)
	}
	data, err := config.Marshal(exported)
	if err != nil {
		t.Fatalf("Marshal(): %v", err)
	}
	// Garm does not tell which app the credentials are for.
	want := `
    main:
      app:
        app_id: 0
        installation_id: 0
        private_key:
          _secret: github-main-private-key
      endpoint: github.com
`
	if !strings.Contains(string(data), want) {
		t.Errorf("state file:\n%s\nwant it to contain:%s", data, want)
	}
}

func TestExportErrors(t *testing.T) {
	admin := desiredState().Admin

	t.Run("not initialized", func(t *testing.T) {
		_, err := export(t, garmtest.NewServer(t), admin)
		if !errors.Is(err, reconcile.ErrNotInitialized) {
			t.Errorf("Export() = %v, want %v", err, reconcile.ErrNotInitialized)
		}
	})
	t.Run("wrong password", func(t *testing.T) {
		srv := initialized(t, desiredState())
		wrong := admin
		wrong.Password = "changed"
		_, err := export(t, srv, wrong)
		if !errors.Is(err, reconcile.ErrLoginRejected) {
			t.Errorf("Export() = %v, want %v", err, reconcile.ErrLoginRejected)
		}
	})
	t.Run("pools with the same runner prefix", func(t *testing.T) {
		srv := initialized(t, desiredState())
		srv.State(func(st *garmtest.State) {
			twin := *st.Pools[0]
			twin.ID = "twin"
			twin.Prefix = "COCO"
			twin.ProviderName = "other"
			st.Pools = append(st.Pools, &twin)
		})
		_, err := export(t, srv, admin)
		want := "github pool my-org/COCO: several pools of the organization share this runner prefix"
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Export() = %v, want it to contain %q", err, want)
		}
	})
	t.Run("template that is not text", func(t *testing.T) {
		for _, data := range []string{"echo \xff", "echo \u0085", "echo \x7f"} {
			srv := initialized(t, withTemplate())
			srv.State(func(st *garmtest.State) { findTemplate(t, st, "nixos").Data = []byte(data) })
			_, err := export(t, srv, admin)
			want := "github template nixos: its data is not text"
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("Export() with the data %q = %v, want it to contain %q", data, err, want)
			}
		}
	})
	t.Run("scale sets with the same name", func(t *testing.T) {
		srv := initialized(t, withScaleSet())
		srv.State(func(st *garmtest.State) {
			twin := *st.ScaleSets[0]
			twin.ID++
			st.ScaleSets = append(st.ScaleSets, &twin)
		})
		_, err := export(t, srv, admin)
		want := "github scale set my-org/coco-set: several scale sets of the organization share this name"
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Export() = %v, want it to contain %q", err, want)
		}
	})
}
