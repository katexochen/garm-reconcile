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

package config

import (
	"strings"
	"testing"
	"text/template"

	commonparams "github.com/cloudbase/garm-provider-common/params"
	"github.com/cloudbase/garm/params"

	"github.com/katexochen/garm-reconcile/internal/garm/garmtest"
)

func validConfig() *Config {
	return &Config{
		Admin: Admin{Username: "admin", Email: "admin@example.com", Password: "hunter2"},
		Controller: Controller{
			MetadataURL: "http://garm/api/v1/metadata",
			CallbackURL: "http://garm/api/v1/callbacks",
			AgentURL:    "http://garm/agent",
			WebhookURL:  "http://garm/webhooks",
		},
		GitHub: Forge{
			Credentials: map[string]Credentials{
				"main": {Endpoint: "github.com", PAT: &PAT{OAuth2Token: "ghp_token"}},
			},
			Repositories: map[string]Entity{
				"owner/repo": {CredentialsName: "main"},
			},
			Organizations: map[string]Entity{
				"my-org": {
					CredentialsName: "main",
					Pools:           map[string]Pool{"coco": validPool()},
				},
			},
		},
	}
}

func validPool() Pool {
	return Pool{CreatePoolParams: params.CreatePoolParams{
		ProviderName: "incus",
		Image:        "ubuntu",
		Flavor:       "default",
		OSType:       "linux",
		OSArch:       "amd64",
		Tags:         []string{"coco"},
		MaxRunners:   2,
	}}
}

func TestValidate(t *testing.T) {
	if err := validConfig().Validate(); err != nil {
		t.Fatalf("valid desired state rejected: %v", err)
	}

	withPool := func(name string, change func(*Pool)) func(*Config) {
		return func(c *Config) {
			pool := validPool()
			change(&pool)
			c.GitHub.Organizations["my-org"].Pools[name] = pool
		}
	}
	withScaleSet := func(change func(*ScaleSet)) func(*Config) {
		return func(c *Config) {
			set := ScaleSet{CreateScaleSetParams: params.CreateScaleSetParams{
				ProviderName: "incus", Image: "ubuntu", Flavor: "default",
				OSType: "linux", OSArch: "amd64", MaxRunners: 2,
			}}
			change(&set)
			org := c.GitHub.Organizations["my-org"]
			org.ScaleSets = map[string]ScaleSet{"coco-set": set}
			c.GitHub.Organizations["my-org"] = org
		}
	}
	if cfg := validConfig(); true {
		withScaleSet(func(*ScaleSet) {})(cfg)
		if err := cfg.Validate(); err != nil {
			t.Fatalf("valid scale set rejected: %v", err)
		}
	}
	for _, arch := range []commonparams.OSArch{"amd64", "arm64", "arm", "ppc64le", "s390x", "riscv64"} {
		cfg := validConfig()
		withPool("coco", func(p *Pool) { p.OSArch = arch })(cfg)
		withScaleSet(func(s *ScaleSet) { s.OSArch = arch })(cfg)
		if err := cfg.Validate(); err != nil {
			t.Errorf("architecture %s rejected: %v", arch, err)
		}
	}
	for _, data := range []string{
		"#!/bin/sh",
		// What is in the context is only known when a runner is created.
		`{{ if .AgentMode }}echo {{ index .ExtraContext "cache" | printf "%q" }}{{ else }}{{ .Unknown.Field }}{{ end }}`,
		"{{- /* trimmed */ -}}\n{{ range $k, $v := .Labels }}{{ $k }}={{ $v }}\n{{ end }}",
		`{{ define "unit" }}[Unit]{{ end }}{{ template "unit" . }}`,
		"<secret>",
	} {
		cfg := validConfig()
		cfg.GitHub.Templates = map[string]Template{"tpl": {OSType: "linux", Data: data}}
		if err := cfg.Validate(); err != nil {
			t.Errorf("template %q rejected: %v", data, err)
		}
	}
	withProxy := func(proxy Proxy) func(*Config) {
		return func(c *Config) { c.Proxies = map[string]Proxy{"egress": proxy} }
	}
	for _, proxy := range []Proxy{
		{HTTPProxy: "http://proxy.example.com:3128"},
		{HTTPSProxy: "socks5://proxy.example.com:1080", Username: "garm"},
		{
			Description: "the way out", HTTPProxy: "http://proxy.example.com:3128", HTTPSProxy: "https://proxy.example.com:3129",
			NoProxy: "localhost,10.0.0.0/8", Username: "garm", Password: "hunter2",
		},
	} {
		cfg := validConfig()
		withProxy(proxy)(cfg)
		withPool("coco", func(p *Pool) { p.Proxy = "egress" })(cfg)
		withScaleSet(func(s *ScaleSet) { s.Proxy = "egress" })(cfg)
		if err := cfg.Validate(); err != nil {
			t.Errorf("proxy %+v rejected: %v", proxy, err)
		}
	}
	for _, version := range []string{"", "latest", " latest ", "v0.1.1", "0.1.1", "v1.0.0-rc1"} {
		cfg := validConfig()
		cfg.Controller.GARMAgentVersion = version
		if err := cfg.Validate(); err != nil {
			t.Errorf("agent version %q rejected: %v", version, err)
		}
	}
	if cfg := validConfig(); true {
		// A secret is read without its trailing newline.
		cfg.Controller.CACertBundle = strings.TrimSpace(garmtest.Certificate(t))
		if err := cfg.Validate(); err != nil {
			t.Errorf("CA bundle rejected: %v", err)
		}
	}
	if cfg := validConfig(); true {
		// Like garm, only the first certificate of the bundle of an
		// endpoint is looked at.
		bundle := garmtest.Certificate(t) + "and more"
		cfg.GitHub.Endpoints = map[string]Endpoint{"ghes": {
			APIBaseURL: "https://ghes/api/v3", BaseURL: "https://ghes", UploadBaseURL: "https://ghes/up", CACertBundle: bundle,
		}}
		cfg.Gitea.Endpoints = map[string]Endpoint{"local": {APIBaseURL: "http://gitea/api/v1", BaseURL: "http://gitea", CACertBundle: bundle}}
		if err := cfg.Validate(); err != nil {
			t.Errorf("CA bundles of endpoints rejected: %v", err)
		}
	}
	withCredentials := func(creds Credentials) func(*Config) {
		return func(c *Config) { c.GitHub.Credentials["main"] = creds }
	}

	tests := map[string]struct {
		change  func(*Config)
		wantErr string
	}{
		"missing admin username": {
			change:  func(c *Config) { c.Admin.Username = "" },
			wantErr: "admin.username: must be set",
		},
		"admin named like garm itself": {
			change:  func(c *Config) { c.Admin.Username = "system" },
			wantErr: "admin.username: system is reserved by garm",
		},
		"missing admin email": {
			change:  func(c *Config) { c.Admin.Email = "" },
			wantErr: "admin.email: must be set",
		},
		"missing admin password": {
			change:  func(c *Config) { c.Admin.Password = "" },
			wantErr: "admin.password: must be set",
		},
		"missing metadata URL": {
			change:  func(c *Config) { c.Controller.MetadataURL = "" },
			wantErr: "controller.metadata_url: must be set",
		},
		"relative callback URL": {
			change:  func(c *Config) { c.Controller.CallbackURL = "/api/v1/callbacks" },
			wantErr: `controller.callback_url: "/api/v1/callbacks" is not an absolute URL`,
		},
		"missing webhook URL": {
			change:  func(c *Config) { c.Controller.WebhookURL = "" },
			wantErr: "controller.webhook_url: must be set",
		},
		"invalid webhook URL": {
			change:  func(c *Config) { c.Controller.WebhookURL = "garm" },
			wantErr: `controller.webhook_url: "garm" is not an absolute URL`,
		},
		"credentials without endpoint": {
			change:  withCredentials(Credentials{PAT: &PAT{OAuth2Token: "ghp_token"}}),
			wantErr: "github.credentials.main.endpoint: must be set",
		},
		"credentials without authentication": {
			change:  withCredentials(Credentials{Endpoint: "github.com"}),
			wantErr: "github.credentials.main: one of pat or app must be set",
		},
		"credentials with both authentication types": {
			change:  withCredentials(Credentials{Endpoint: "github.com", PAT: &PAT{OAuth2Token: "t"}, App: &App{}}),
			wantErr: "github.credentials.main: pat and app are mutually exclusive",
		},
		"empty token": {
			change:  withCredentials(Credentials{Endpoint: "github.com", PAT: &PAT{}}),
			wantErr: "github.credentials.main.pat.oauth2_token: must be set",
		},
		"incomplete app": {
			change:  withCredentials(Credentials{Endpoint: "github.com", App: &App{AppID: 1}}),
			wantErr: "github.credentials.main.app.installation_id: must be set",
		},
		"repository without owner": {
			change:  func(c *Config) { c.GitHub.Repositories["repo"] = Entity{CredentialsName: "main"} },
			wantErr: "github.repositories.repo: repositories must be named owner/name",
		},
		"repository with nested name": {
			change:  func(c *Config) { c.GitHub.Repositories["a/b/c"] = Entity{CredentialsName: "main"} },
			wantErr: "github.repositories.a/b/c: repositories must be named owner/name",
		},
		"entity without credentials": {
			change:  func(c *Config) { c.GitHub.Enterprises = map[string]Entity{"corp": {}} },
			wantErr: "github.enterprises.corp.credentials_name: must be set",
		},
		"undeclared credentials": {
			change:  func(c *Config) { c.GitHub.Repositories["owner/repo"] = Entity{CredentialsName: "other"} },
			wantErr: `github.repositories.owner/repo.credentials_name: credentials "other" are not declared`,
		},
		"unknown pool balancer": {
			change: func(c *Config) {
				c.GitHub.Repositories["owner/repo"] = Entity{CredentialsName: "main", PoolBalancerType: "random"}
			},
			wantErr: `github.repositories.owner/repo.pool_balancer_type: unknown type "random"`,
		},
		"pool name with invalid characters": {
			change:  withPool("Co_Co", func(*Pool) {}),
			wantErr: "github.organizations.my-org.pools.Co_Co: pool names must consist of",
		},
		"pool with runner prefix": {
			change:  withPool("coco", func(p *Pool) { p.Prefix = "other" }),
			wantErr: "github.organizations.my-org.pools.coco.runner_prefix: must not be set",
		},
		"pool without OS type": {
			change:  withPool("coco", func(p *Pool) { p.OSType = "" }),
			wantErr: "github.organizations.my-org.pools.coco.os_type: must be linux or windows",
		},
		"pool with unknown architecture": {
			change:  withPool("coco", func(p *Pool) { p.OSArch = "mips64" }),
			wantErr: "github.organizations.my-org.pools.coco.os_arch: must be amd64, arm64, arm, ppc64le, s390x or riscv64",
		},
		"names that only differ in case": {
			change:  func(c *Config) { c.GitHub.Organizations["My-Org"] = Entity{CredentialsName: "main"} },
			wantErr: "github.organizations: My-Org and my-org only differ in case",
		},
		"empty name": {
			change: func(c *Config) {
				c.GitHub.Credentials[""] = Credentials{Endpoint: "github.com", PAT: &PAT{OAuth2Token: "t"}}
			},
			wantErr: "github.credentials: names must not be empty",
		},
		"pool with template ID": {
			change:  withPool("coco", func(p *Pool) { id := uint(1); p.TemplateID = &id }),
			wantErr: "github.organizations.my-org.pools.coco.template_id: must not be set",
		},
		"pool with proxy ID": {
			change:  withPool("coco", func(p *Pool) { id := uint(1); p.ProxyID = &id }),
			wantErr: "github.organizations.my-org.pools.coco.proxy_id: must not be set, name the proxy in proxy instead",
		},
		"pool with proxy that is not declared": {
			change: func(c *Config) {
				withProxy(Proxy{HTTPProxy: "http://proxy.example.com:3128"})(c)
				withPool("coco", func(p *Pool) { p.Proxy = "Egress" })(c)
			},
			wantErr: `github.organizations.my-org.pools.coco.proxy: proxy "Egress" is not declared`,
		},
		"proxy without URL": {
			change:  withProxy(Proxy{NoProxy: "localhost"}),
			wantErr: "proxies.egress: at least one of http_proxy or https_proxy must be set",
		},
		"proxy with unknown scheme": {
			change:  withProxy(Proxy{HTTPProxy: "ftp://proxy.example.com"}),
			wantErr: `proxies.egress: invalid proxy URL scheme "ftp"; supported schemes are http, https and socks5`,
		},
		"proxy without scheme": {
			change:  withProxy(Proxy{HTTPSProxy: "proxy.example.com:3128"}),
			wantErr: "proxies.egress: invalid proxy URL",
		},
		"proxy without host": {
			change:  withProxy(Proxy{HTTPProxy: "http://proxy.example.com:3128", HTTPSProxy: "http://"}),
			wantErr: `proxies.egress: invalid proxy URL: "http://"; missing host`,
		},
		"proxy with credentials in the URL": {
			change:  withProxy(Proxy{HTTPProxy: "http://garm:hunter2@proxy.example.com:3128"}),
			wantErr: "proxies.egress: proxy URLs must not embed credentials; use the username and password fields instead",
		},
		"proxy with password but no username": {
			change:  withProxy(Proxy{HTTPProxy: "http://proxy.example.com:3128", Password: "hunter2"}),
			wantErr: "proxies.egress: password cannot be set without a username",
		},
		"proxies that only differ in case": {
			change: func(c *Config) {
				c.Proxies = map[string]Proxy{"egress": {HTTPProxy: "http://a.example.com"}, "Egress": {HTTPProxy: "http://b.example.com"}}
			},
			wantErr: "proxies: Egress and egress only differ in case",
		},
		"proxy without name": {
			change:  func(c *Config) { c.Proxies = map[string]Proxy{"": {HTTPProxy: "http://proxy.example.com"}} },
			wantErr: "proxies: names must not be empty",
		},
		"proxy with a name garm has no room for": {
			change: func(c *Config) {
				c.Proxies = map[string]Proxy{strings.Repeat("x", 65): {HTTPProxy: "http://proxy.example.com"}}
			},
			wantErr: ": names must not be longer than 64 characters",
		},
		"pool with template for another OS": {
			change: func(c *Config) {
				c.GitHub.Templates = map[string]Template{"win": {OSType: "windows", Data: "#ps1"}}
				withPool("coco", func(p *Pool) { p.Template = "win" })(c)
			},
			wantErr: "github.organizations.my-org.pools.coco.template: template win is for windows",
		},
		"template without data": {
			change:  func(c *Config) { c.GitHub.Templates = map[string]Template{"empty": {OSType: "linux"}} },
			wantErr: "github.templates.empty.data: must be set",
		},
		"template without OS type": {
			change:  func(c *Config) { c.GitHub.Templates = map[string]Template{"tpl": {Data: "#!/bin/sh"}} },
			wantErr: "github.templates.tpl.os_type: must be linux or windows",
		},
		"scale set with name": {
			change:  withScaleSet(func(s *ScaleSet) { s.Name = "other" }),
			wantErr: "github.organizations.my-org.scale_sets.coco-set.name: must not be set",
		},
		"scale set with GitHub ID": {
			change:  withScaleSet(func(s *ScaleSet) { s.ScaleSetID = 3 }),
			wantErr: "github.organizations.my-org.scale_sets.coco-set.scale_set_id: must not be set",
		},
		"scale set with invalid runner prefix": {
			change:  withScaleSet(func(s *ScaleSet) { s.Prefix = "Co_Co" }),
			wantErr: "github.organizations.my-org.scale_sets.coco-set.runner_prefix: must consist of",
		},
		"scale set with template ID": {
			change:  withScaleSet(func(s *ScaleSet) { id := uint(1); s.TemplateID = &id }),
			wantErr: "github.organizations.my-org.scale_sets.coco-set.template_id: must not be set",
		},
		"scale set with proxy ID": {
			change:  withScaleSet(func(s *ScaleSet) { id := uint(1); s.ProxyID = &id }),
			wantErr: "github.organizations.my-org.scale_sets.coco-set.proxy_id: must not be set, name the proxy in proxy instead",
		},
		"scale set with proxy that is not declared": {
			change:  withScaleSet(func(s *ScaleSet) { s.Proxy = "egress" }),
			wantErr: `github.organizations.my-org.scale_sets.coco-set.proxy: proxy "egress" is not declared`,
		},
		"scale set without architecture": {
			change:  withScaleSet(func(s *ScaleSet) { s.OSArch = "" }),
			wantErr: "github.organizations.my-org.scale_sets.coco-set.os_arch: must be amd64, arm64, arm, ppc64le, s390x or riscv64",
		},
		"scale set without OS type": {
			change:  withScaleSet(func(s *ScaleSet) { s.OSType = "" }),
			wantErr: "github.organizations.my-org.scale_sets.coco-set.os_type: must be linux or windows",
		},
		"scale set rejected by garm": {
			change:  withScaleSet(func(s *ScaleSet) { s.Image = "" }),
			wantErr: "github.organizations.my-org.scale_sets.coco-set: missing image",
		},
		"credentials for undeclared endpoint": {
			change:  withCredentials(Credentials{Endpoint: "ghes", PAT: &PAT{OAuth2Token: "t"}}),
			wantErr: `github.credentials.main.endpoint: endpoint "ghes" is not declared`,
		},
		"CA bundle without certificate": {
			change:  func(c *Config) { c.Controller.CACertBundle = "/etc/ssl/certs/ca.pem" },
			wantErr: "controller.ca_cert_bundle: holds no PEM encoded certificate",
		},
		"CA bundle with a certificate that is none": {
			change: func(c *Config) {
				c.Controller.CACertBundle = "-----BEGIN CERTIFICATE-----\nZ2FybQ==\n-----END CERTIFICATE-----\n"
			},
			wantErr: "controller.ca_cert_bundle: invalid certificate in PEM bundle",
		},
		"releases URL that is none": {
			change:  func(c *Config) { c.Controller.GARMAgentReleasesURL = "releases.json" },
			wantErr: `controller.garm_agent_releases_url: "releases.json" is not an absolute URL`,
		},
		"agent version that is none": {
			change:  func(c *Config) { c.Controller.GARMAgentVersion = "newest" },
			wantErr: `controller.garm_agent_version: "newest" is neither latest nor a version like v1.2.3`,
		},
		"agent version without patch level": {
			change:  func(c *Config) { c.Controller.GARMAgentVersion = "v0.1" },
			wantErr: `controller.garm_agent_version: "v0.1" is neither latest nor a version like v1.2.3`,
		},
		"credentials reserving too much": {
			change:  withCredentials(Credentials{Endpoint: "github.com", PAT: &PAT{OAuth2Token: "t"}, ReserveUsageEnabled: true, ReserveUsagePercentage: 51}),
			wantErr: "github.credentials.main.reserve_usage_percentage: must be between 0 and 50",
		},
		"credentials reserving less than nothing": {
			change:  withCredentials(Credentials{Endpoint: "github.com", PAT: &PAT{OAuth2Token: "t"}, ReserveUsagePercentage: -1}),
			wantErr: "github.credentials.main.reserve_usage_percentage: must be between 0 and 50",
		},
		"GitHub endpoint without upload URL": {
			change: func(c *Config) {
				c.GitHub.Endpoints = map[string]Endpoint{"ghes": {APIBaseURL: "https://ghes/api/v3", BaseURL: "https://ghes"}}
			},
			wantErr: "github.endpoints.ghes.upload_base_url: must be set",
		},
		"GitHub endpoint with invalid tools metadata URL": {
			change: func(c *Config) {
				c.GitHub.Endpoints = map[string]Endpoint{"ghes": {
					APIBaseURL: "https://ghes/api/v3", BaseURL: "https://ghes", UploadBaseURL: "https://ghes/up",
					ToolsMetadataURL: "releases.json",
				}}
			},
			wantErr: `github.endpoints.ghes.tools_metadata_url: "releases.json" is not an absolute URL`,
		},
		"GitHub endpoint with internal tools metadata": {
			change: func(c *Config) {
				c.GitHub.Endpoints = map[string]Endpoint{"ghes": {
					APIBaseURL: "https://ghes/api/v3", BaseURL: "https://ghes", UploadBaseURL: "https://ghes/up",
					UseInternalToolsMetadata: true,
				}}
			},
			wantErr: "github.endpoints.ghes.use_internal_tools_metadata: only Gitea endpoints have internal tools metadata",
		},
		"GitHub endpoint with a CA bundle that is not PEM": {
			change: func(c *Config) {
				c.GitHub.Endpoints = map[string]Endpoint{"ghes": {
					APIBaseURL: "https://ghes/api/v3", BaseURL: "https://ghes", UploadBaseURL: "https://ghes/up",
					CACertBundle: "/etc/ssl/certs/ca.pem",
				}}
			},
			wantErr: "github.endpoints.ghes.ca_cert_bundle: holds no PEM encoded certificate",
		},
		"Gitea endpoint with a CA bundle that starts with no certificate": {
			change: func(c *Config) {
				c.Gitea.Endpoints = map[string]Endpoint{"local": {
					APIBaseURL: "http://gitea/api/v1", BaseURL: "http://gitea",
					CACertBundle: "-----BEGIN CERTIFICATE-----\nZ2FybQ==\n-----END CERTIFICATE-----\n" + garmtest.Certificate(t),
				}}
			},
			wantErr: "gitea.endpoints.local.ca_cert_bundle: x509: malformed certificate",
		},
		"Gitea endpoint with upload URL": {
			change: func(c *Config) {
				c.Gitea.Endpoints = map[string]Endpoint{"local": {
					APIBaseURL: "http://gitea/api/v1", BaseURL: "http://gitea", UploadBaseURL: "http://gitea/up",
				}}
			},
			wantErr: "gitea.endpoints.local.upload_base_url: Gitea endpoints have no upload URL",
		},
		"Gitea endpoint without URL": {
			change:  func(c *Config) { c.Gitea.Endpoints = map[string]Endpoint{"local": {BaseURL: "http://gitea"}} },
			wantErr: "gitea.endpoints.local.api_base_url: must be set",
		},
		"Gitea credentials on the GitHub endpoint": {
			change: func(c *Config) {
				c.Gitea.Credentials = map[string]Credentials{"main": {Endpoint: "github.com", PAT: &PAT{OAuth2Token: "t"}}}
			},
			wantErr: `gitea.credentials.main.endpoint: endpoint "github.com" is not declared`,
		},
		"Gitea app": {
			change: func(c *Config) {
				c.Gitea.Endpoints = map[string]Endpoint{"local": {APIBaseURL: "http://gitea/api/v1", BaseURL: "http://gitea"}}
				c.Gitea.Credentials = map[string]Credentials{"main": {Endpoint: "local", App: &App{AppID: 1, InstallationID: 2, PrivateKey: "k"}}}
			},
			wantErr: "gitea.credentials.main.app: Gitea has no apps",
		},
		"Gitea credentials with a reserve": {
			change: func(c *Config) {
				c.Gitea.Endpoints = map[string]Endpoint{"local": {APIBaseURL: "http://gitea/api/v1", BaseURL: "http://gitea"}}
				c.Gitea.Credentials = map[string]Credentials{"main": {Endpoint: "local", PAT: &PAT{OAuth2Token: "t"}, ReserveUsageEnabled: true}}
			},
			wantErr: "gitea.credentials.main: reserve_usage_enabled and reserve_usage_percentage must not be set, Gitea reports no rate limit",
		},
		"Gitea credentials with a reserved percentage": {
			change: func(c *Config) {
				c.Gitea.Endpoints = map[string]Endpoint{"local": {APIBaseURL: "http://gitea/api/v1", BaseURL: "http://gitea"}}
				c.Gitea.Credentials = map[string]Credentials{"main": {Endpoint: "local", PAT: &PAT{OAuth2Token: "t"}, ReserveUsagePercentage: 10}}
			},
			wantErr: "gitea.credentials.main: reserve_usage_enabled and reserve_usage_percentage must not be set, Gitea reports no rate limit",
		},
		"Gitea enterprise": {
			change:  func(c *Config) { c.Gitea.Enterprises = map[string]Entity{"corp": {}} },
			wantErr: "gitea.enterprises: Gitea has no enterprises",
		},
		"Gitea scale set": {
			change: func(c *Config) {
				c.Gitea.Organizations = map[string]Entity{"org": {ScaleSets: map[string]ScaleSet{"set": {}}}}
			},
			wantErr: "gitea.organizations.org.scale_sets: Gitea has no scale sets",
		},
		"template declared for both forges": {
			change: func(c *Config) {
				c.GitHub.Templates = map[string]Template{"nixos": {OSType: "linux", Data: "#!/bin/sh"}}
				c.Gitea.Templates = map[string]Template{"nixos": {OSType: "linux", Data: "#!/bin/sh"}}
			},
			wantErr: "gitea.templates.nixos: garm has no room for a GitHub and a Gitea template of the same name",
		},
		"endpoint declared for both forges": {
			change: func(c *Config) {
				c.GitHub.Endpoints = map[string]Endpoint{"Local": {APIBaseURL: "https://ghes/api/v3", BaseURL: "https://ghes", UploadBaseURL: "https://ghes/up"}}
				c.Gitea.Endpoints = map[string]Endpoint{"local": {APIBaseURL: "http://gitea/api/v1", BaseURL: "http://gitea"}}
			},
			wantErr: "gitea.endpoints.local: garm has no room for this endpoint next to the GitHub endpoint Local",
		},
		"Gitea endpoint named like the one garm ships": {
			change: func(c *Config) {
				c.Gitea.Endpoints = map[string]Endpoint{"GitHub.com": {APIBaseURL: "http://gitea/api/v1", BaseURL: "http://gitea"}}
			},
			wantErr: "gitea.endpoints.GitHub.com: garm has no room for this endpoint next to the GitHub endpoint github.com",
		},
		"default endpoint with a relative URL": {
			change: func(c *Config) {
				c.GitHub.Endpoints = map[string]Endpoint{"github.com": {UploadBaseURL: "uploads"}}
			},
			wantErr: `github.endpoints.github.com.upload_base_url: "uploads" is not an absolute URL`,
		},
		"gitea endpoint named like the default one": {
			change: func(c *Config) {
				c.GitHub = Forge{}
				c.Gitea.Endpoints = map[string]Endpoint{"github.com": {}}
			},
			wantErr: "gitea.endpoints.github.com.api_base_url: must be set",
		},
		"endpoints that only differ in case": {
			change: func(c *Config) {
				c.Gitea.Endpoints = map[string]Endpoint{
					"local": {APIBaseURL: "http://gitea/api/v1", BaseURL: "http://gitea"},
					"Local": {APIBaseURL: "http://gitea/api/v1", BaseURL: "http://gitea"},
				}
			},
			wantErr: "gitea.endpoints: Local and local only differ in case",
		},
		"Gitea endpoint with invalid tools metadata URL": {
			change: func(c *Config) {
				c.Gitea.Endpoints = map[string]Endpoint{"local": {
					APIBaseURL: "http://gitea/api/v1", BaseURL: "http://gitea", ToolsMetadataURL: "releases.json",
				}}
			},
			wantErr: `gitea.endpoints.local.tools_metadata_url: "releases.json" is not an absolute URL`,
		},
		"Gitea repository with scale set": {
			change: func(c *Config) {
				c.Gitea.Repositories = map[string]Entity{"owner/repo": {ScaleSets: map[string]ScaleSet{"set": {}}}}
			},
			wantErr: "gitea.repositories.owner/repo.scale_sets: Gitea has no scale sets",
		},
		"forge instance of GitHub": {
			change:  func(c *Config) { c.GitHub.ForgeInstances = map[string]Entity{"github.com": {CredentialsName: "main"}} },
			wantErr: "github.forge_instances: GitHub has no forge instances",
		},
		"forge instance of an endpoint that is not declared": {
			change: func(c *Config) {
				withGitea(c)
				c.Gitea.ForgeInstances = map[string]Entity{"other": {CredentialsName: "main"}}
			},
			wantErr: `gitea.forge_instances.other: endpoint "other" is not declared`,
		},
		"forge instance with credentials of another endpoint": {
			change: func(c *Config) {
				withGitea(c)
				c.Gitea.Endpoints["other"] = Endpoint{APIBaseURL: "http://other/api/v1", BaseURL: "http://other"}
				c.Gitea.ForgeInstances = map[string]Entity{"other": {CredentialsName: "main"}}
			},
			wantErr: `gitea.forge_instances.other.credentials_name: credentials "main" are for the endpoint "local"`,
		},
		"forge instance with credentials that are not declared": {
			change: func(c *Config) {
				withGitea(c)
				c.Gitea.ForgeInstances = map[string]Entity{"local": {CredentialsName: "other"}}
			},
			wantErr: `gitea.forge_instances.local.credentials_name: credentials "other" are not declared`,
		},
		"forge instance with a pool that garm rejects": {
			change: func(c *Config) {
				withGitea(c)
				pool := validPool()
				pool.MinIdleRunners = 3
				c.Gitea.ForgeInstances = map[string]Entity{"local": {CredentialsName: "main", Pools: map[string]Pool{"global": pool}}}
			},
			wantErr: "gitea.forge_instances.local.pools.global: min_idle_runners cannot be larger than max_runners",
		},
		"forge instance with a scale set": {
			change: func(c *Config) {
				withGitea(c)
				c.Gitea.ForgeInstances = map[string]Entity{"local": {CredentialsName: "main", ScaleSets: map[string]ScaleSet{"set": {}}}}
			},
			wantErr: "gitea.forge_instances.local.scale_sets: Gitea has no scale sets",
		},
		"enterprise with webhook": {
			change: func(c *Config) {
				c.GitHub.Enterprises = map[string]Entity{"corp": {CredentialsName: "main", InstallWebhook: true}}
			},
			wantErr: "github.enterprises.corp.install_webhook: garm cannot install webhooks for enterprises",
		},
		"pool rejected by garm": {
			change:  withPool("coco", func(p *Pool) { p.MinIdleRunners = 3 }),
			wantErr: "github.organizations.my-org.pools.coco: min_idle_runners cannot be larger than max_runners",
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			cfg := validConfig()
			tt.change(cfg)
			err := cfg.Validate()
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("Validate() = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

// withGitea declares a Gitea endpoint with credentials.
func withGitea(c *Config) {
	c.Gitea.Endpoints = map[string]Endpoint{"local": {APIBaseURL: "http://gitea/api/v1", BaseURL: "http://gitea"}}
	c.Gitea.Credentials = map[string]Credentials{"main": {Endpoint: "local", PAT: &PAT{OAuth2Token: "t"}}}
}

func TestValidateForgeInstance(t *testing.T) {
	cfg := validConfig()
	withGitea(cfg)
	cfg.Gitea.ForgeInstances = map[string]Entity{"local": {
		CredentialsName: "main",
		InstallWebhook:  true,
		Pools:           map[string]Pool{"global": validPool()},
	}}
	if err := cfg.Validate(); err != nil {
		t.Errorf("Validate() = %v, want a forge instance to be accepted", err)
	}

	// Credentials name their endpoint without regard to case, like garm.
	cfg.Gitea.Credentials["main"] = Credentials{Endpoint: "LOCAL", PAT: &PAT{OAuth2Token: "t"}}
	cfg.Gitea.Endpoints["LOCAL"] = cfg.Gitea.Endpoints["local"]
	delete(cfg.Gitea.Endpoints, "local")
	cfg.Gitea.ForgeInstances["LOCAL"] = cfg.Gitea.ForgeInstances["local"]
	delete(cfg.Gitea.ForgeInstances, "local")
	if err := cfg.Validate(); err != nil {
		t.Errorf("Validate() = %v, want the forge instance to be accepted", err)
	}
}

func TestValidateForgeInstanceOfGitHub(t *testing.T) {
	cfg := validConfig()
	cfg.GitHub.ForgeInstances = map[string]Entity{"ghes": {CredentialsName: "other"}, "GHES": {}, "": {}}
	const want = "github.forge_instances: GitHub has no forge instances"
	if err := cfg.Validate(); err == nil || err.Error() != want {
		t.Errorf("Validate() = %v, want only %q", err, want)
	}
}

// The endpoint garm ships has its URLs already.
func TestValidateDefaultGitHubEndpoint(t *testing.T) {
	for _, name := range []string{"github.com", "GitHub.com"} {
		cfg := validConfig()
		cfg.GitHub.Endpoints = map[string]Endpoint{name: {ToolsMetadataURL: "https://tools.example.com/releases"}}
		if err := cfg.Validate(); err != nil {
			t.Errorf("Validate() with %s = %v, want it to pass without URLs", name, err)
		}
		want := Endpoint{
			APIBaseURL:       "https://api.github.com/",
			BaseURL:          "https://github.com",
			UploadBaseURL:    "https://uploads.github.com/",
			ToolsMetadataURL: "https://tools.example.com/releases",
		}
		if got := cfg.GitHubEndpoints()[name]; got != want {
			t.Errorf("GitHubEndpoints()[%s] = %+v, want %+v", name, got, want)
		}

		declared := Endpoint{APIBaseURL: "https://proxy/api", BaseURL: "https://proxy", UploadBaseURL: "https://proxy/uploads"}
		cfg.GitHub.Endpoints[name] = declared
		if err := cfg.Validate(); err != nil {
			t.Errorf("Validate() with the URLs of %s = %v, want it to pass", name, err)
		}
		if got := cfg.GitHubEndpoints()[name]; got != declared {
			t.Errorf("GitHubEndpoints()[%s] = %+v, want %+v", name, got, declared)
		}
	}
}

func TestValidateTemplateThatDoesNotParse(t *testing.T) {
	for _, data := range []string{
		"#!/bin/sh\necho {{ .RunnerName\n",
		"{{ if .AgentMode }}\necho agent\n",
		"echo {{ .RunnerName }",
		// Garm has no functions of its own.
		"echo {{ upper .RunnerName }}",
		`{{ define "unit" }}[Unit]{{ end }}{{ template "unit" }`,
	} {
		// The parser words the problem, after the line it is in.
		_, parseErr := template.New("").Parse(data)
		if parseErr == nil {
			t.Fatalf("the template %q parses", data)
		}
		want := "gitea.templates.tpl.data:" + strings.TrimPrefix(parseErr.Error(), "template: :")

		cfg := validConfig()
		cfg.Gitea.Templates = map[string]Template{"tpl": {OSType: "linux", Data: data}}
		err := cfg.Validate()
		if err == nil || err.Error() != want || strings.Contains(want, "template: ") {
			t.Errorf("Validate() with the template %q = %v, want %s", data, err, want)
		}
	}
}

func TestValidateReportsAllProblems(t *testing.T) {
	cfg := validConfig()
	cfg.Admin.Username = ""
	cfg.Controller.AgentURL = ""
	err := cfg.Validate()
	for _, want := range []string{"admin.username", "controller.agent_url"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Validate() = %v, want it to mention %s", err, want)
		}
	}
}

func TestValidateReportsGiteaReserveOnce(t *testing.T) {
	cfg := validConfig()
	cfg.Gitea.Endpoints = map[string]Endpoint{"local": {APIBaseURL: "http://gitea/api/v1", BaseURL: "http://gitea"}}
	cfg.Gitea.Credentials = map[string]Credentials{"main": {
		Endpoint: "local", PAT: &PAT{OAuth2Token: "t"}, ReserveUsageEnabled: true, ReserveUsagePercentage: 10,
	}}
	const want = "gitea.credentials.main: reserve_usage_enabled and reserve_usage_percentage must not be set, Gitea reports no rate limit"
	if err := cfg.Validate(); err == nil || err.Error() != want {
		t.Errorf("Validate() = %v, want %s", err, want)
	}
}
