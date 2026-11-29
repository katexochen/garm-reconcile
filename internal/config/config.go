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

// Package config defines the desired state file read by garm-reconcile.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	commonparams "github.com/cloudbase/garm-provider-common/params"
	"github.com/cloudbase/garm/params"
	"github.com/cloudbase/garm/util/appdefaults"
	"sigs.k8s.io/yaml"
)

// Config is the desired state of a garm controller.
type Config struct {
	Admin      Admin      `json:"admin"`
	Controller Controller `json:"controller"`
	// Proxies are keyed by their name. Pools and scale sets of both forges
	// refer to them. They need garm v0.2.2.
	Proxies map[string]Proxy `json:"proxies,omitempty"`
	GitHub  Forge            `json:"github"`
	Gitea   Forge            `json:"gitea"`
}

// DefaultGitHubEndpoint is the endpoint garm ships, which can be used
// without being declared.
const DefaultGitHubEndpoint = "github.com"

// DefaultGitHubEndpointSettings returns DefaultGitHubEndpoint the way garm
// creates it, which is what the endpoint is to be when it is not declared.
func DefaultGitHubEndpointSettings() Endpoint {
	return Endpoint{
		Description:   "The github.com endpoint",
		APIBaseURL:    appdefaults.GithubDefaultBaseURL,
		BaseURL:       appdefaults.DefaultGithubURL,
		UploadBaseURL: appdefaults.GithubDefaultUploadBaseURL,
	}
}

// IsDefaultGitHubEndpoint reports whether a GitHub endpoint of the given
// name is DefaultGitHubEndpoint. Garm compares the names of endpoints
// without regard to case.
func IsDefaultGitHubEndpoint(name string) bool {
	return strings.EqualFold(name, DefaultGitHubEndpoint)
}

// GitHubEndpoints returns the GitHub endpoints as they are declared, which
// for DefaultGitHubEndpoint is with the URLs of garm where it has none.
func (c *Config) GitHubEndpoints() map[string]Endpoint {
	endpoints := map[string]Endpoint{}
	for name, endpoint := range c.GitHub.Endpoints {
		if IsDefaultGitHubEndpoint(name) {
			settings := DefaultGitHubEndpointSettings()
			if endpoint.APIBaseURL == "" {
				endpoint.APIBaseURL = settings.APIBaseURL
			}
			if endpoint.BaseURL == "" {
				endpoint.BaseURL = settings.BaseURL
			}
			if endpoint.UploadBaseURL == "" {
				endpoint.UploadBaseURL = settings.UploadBaseURL
			}
		}
		endpoints[name] = endpoint
	}
	return endpoints
}

// Admin is the user garm-reconcile authenticates as. It is created when the
// controller is not initialized yet.
type Admin struct {
	Username string `json:"username"`
	Email    string `json:"email"`
	FullName string `json:"full_name,omitempty"`
	Password string `json:"password"`
}

// Controller holds the URLs under which runners and forges reach garm.
type Controller struct {
	MetadataURL string `json:"metadata_url"`
	CallbackURL string `json:"callback_url"`
	AgentURL    string `json:"agent_url"`
	WebhookURL  string `json:"webhook_url"`
	// MinimumJobAgeBackoff is the time in seconds a job has to be queued
	// before garm creates a runner for it. Garm's default applies if it
	// is not set.
	MinimumJobAgeBackoff *uint `json:"minimum_job_age_backoff,omitempty"`
	// GARMAgentVersion is the release of garm-agent that runners in agent
	// mode get. Garm follows the newest release if it is not set or
	// "latest". It needs garm v0.2.2, like AllowInsecureGARMAgent.
	GARMAgentVersion string `json:"garm_agent_version,omitempty"`
	// AllowInsecureGARMAgent makes agents connect to garm without TLS.
	AllowInsecureGARMAgent bool `json:"allow_insecure_garm_agent,omitempty"`
	// GARMAgentReleasesURL is where garm finds the releases of garm-agent.
	// Garm has a default for it.
	GARMAgentReleasesURL string `json:"garm_agent_releases_url,omitempty"`
	// EnableAgentToolsSync makes garm download the release of garm-agent
	// it uses.
	EnableAgentToolsSync bool `json:"enable_agent_tools_sync,omitempty"`
	// CACertBundle holds the PEM encoded certificates that runners
	// verify the certificate of garm with.
	CACertBundle string `json:"ca_cert_bundle,omitempty"`
}

// Proxy is what runners need to reach the forge and garm through a proxy.
// At least one of the URLs has to be set.
type Proxy struct {
	Description string `json:"description,omitempty"`
	HTTPProxy   string `json:"http_proxy,omitempty"`
	HTTPSProxy  string `json:"https_proxy,omitempty"`
	// NoProxy lists the hosts, domains and networks that are reached
	// without the proxy, separated by commas.
	NoProxy string `json:"no_proxy,omitempty"`
	// Username and Password authenticate against the proxy. Garm puts
	// them into the URLs it hands to runners.
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
}

// Forge is everything declared for one forge type.
type Forge struct {
	Endpoints   map[string]Endpoint    `json:"endpoints,omitempty"`
	Credentials map[string]Credentials `json:"credentials,omitempty"`
	Templates   map[string]Template    `json:"templates,omitempty"`
	// Repositories are keyed by "owner/name".
	Repositories  map[string]Entity `json:"repositories,omitempty"`
	Organizations map[string]Entity `json:"organizations,omitempty"`
	Enterprises   map[string]Entity `json:"enterprises,omitempty"`
	// ForgeInstances are whole instances of the forge, keyed by the name
	// of their endpoint. Only Gitea has them, since garm v0.2.2.
	ForgeInstances map[string]Entity `json:"forge_instances,omitempty"`
}

// Endpoint is an instance of a forge.
type Endpoint struct {
	Description string `json:"description,omitempty"`
	// The URLs are only optional for DefaultGitHubEndpoint.
	APIBaseURL string `json:"api_base_url"`
	BaseURL    string `json:"base_url"`
	// UploadBaseURL is required for GitHub and not used by Gitea.
	UploadBaseURL string `json:"upload_base_url,omitempty"`
	// CACertBundle holds PEM encoded certificates.
	CACertBundle string `json:"ca_cert_bundle,omitempty"`
	// ToolsMetadataURL is where garm finds runner releases. Garm has a
	// default for Gitea endpoints. For GitHub endpoints, which need garm
	// v0.2.2, these releases come on top of the ones GitHub reports.
	ToolsMetadataURL string `json:"tools_metadata_url,omitempty"`
	// UseInternalToolsMetadata makes garm install the runner release it
	// knows of on a Gitea endpoint, without asking ToolsMetadataURL.
	UseInternalToolsMetadata bool `json:"use_internal_tools_metadata,omitempty"`
}

// Credentials authenticate garm against a forge endpoint, either with a
// personal access token or as an app.
type Credentials struct {
	Description string `json:"description,omitempty"`
	Endpoint    string `json:"endpoint"`
	PAT         *PAT   `json:"pat,omitempty"`
	App         *App   `json:"app,omitempty"`
	// ReserveUsageEnabled keeps ReserveUsagePercentage percent of the rate
	// limit of GitHub credentials for removing runners. Both need garm
	// v0.2.2.
	ReserveUsageEnabled    bool `json:"reserve_usage_enabled,omitempty"`
	ReserveUsagePercentage int  `json:"reserve_usage_percentage,omitempty"`
}

// PAT is a personal access token.
type PAT struct {
	OAuth2Token string `json:"oauth2_token"`
}

// App authenticates as an installation of a GitHub app.
type App struct {
	AppID          int64 `json:"app_id"`
	InstallationID int64 `json:"installation_id"`
	// PrivateKey is the PEM encoded private key of the app.
	PrivateKey string `json:"private_key"`
}

// Template is a script that installs the runner on a new instance.
type Template struct {
	Description string              `json:"description,omitempty"`
	OSType      commonparams.OSType `json:"os_type"`
	Data        string              `json:"data"`
}

// Entity is a repository, organization, enterprise or forge instance that
// garm provides runners for.
type Entity struct {
	CredentialsName string `json:"credentials_name"`
	// WebhookSecret is generated when the entity is created without one.
	WebhookSecret    string                  `json:"webhook_secret,omitempty"`
	PoolBalancerType params.PoolBalancerType `json:"pool_balancer_type,omitempty"`
	AgentMode        bool                    `json:"agent_mode,omitempty"`
	// InstallWebhook makes garm install its webhook in the forge, which
	// requires webhook management to be enabled in garm. Otherwise garm's
	// webhook is removed.
	InstallWebhook bool `json:"install_webhook,omitempty"`
	// Pools are keyed by their runner prefix, which identifies a pool
	// within its entity.
	Pools map[string]Pool `json:"pools,omitempty"`
	// ScaleSets are keyed by their name, which is also the label jobs
	// select them with.
	ScaleSets map[string]ScaleSet `json:"scale_sets,omitempty"`
}

// Pool is a pool of runners. Its settings are the ones garm takes to create
// a pool, so the accepted fields follow the garm release this is built
// against.
type Pool struct {
	params.CreatePoolParams
	// Template names the template that installs the runners, in place of
	// the template ID garm takes. It may be a template garm ships. Garm
	// picks one, and keeps the one a pool has, if it is empty.
	Template string `json:"template,omitempty"`
	// Proxy names the declared proxy the runners use, in place of the
	// proxy ID garm takes. The runners use none if it is empty.
	Proxy string `json:"proxy,omitempty"`
}

// ScaleSet is a set of runners that GitHub schedules jobs on. Like for
// pools, its settings are the ones garm takes to create one.
type ScaleSet struct {
	params.CreateScaleSetParams
	// Template names the template that installs the runners, see Pool.
	Template string `json:"template,omitempty"`
	// Proxy names the proxy the runners use, see Pool.
	Proxy string `json:"proxy,omitempty"`
}

// Load reads and validates the desired state from a YAML or JSON file.
func Load(path string, secrets SecretReader) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	cfg, err := Parse(data, secrets)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, nil
}

// Parse decodes and validates the desired state. Secret references are
// replaced with the values secrets returns for them.
func Parse(data []byte, secrets SecretReader) (*Config, error) {
	data, err := yaml.YAMLToJSONStrict(data)
	if err != nil {
		return nil, err
	}

	// Numbers are kept verbatim, so that large IDs survive the round trip
	// through the generic representation.
	var tree any
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(&tree); err != nil {
		return nil, err
	}
	// Secrets are not searched, as they may hold anything.
	placeholders := errors.Join(findPlaceholders(tree, "")...)
	tree, err = resolveSecrets(tree, "", secrets)
	if err != nil {
		return nil, err
	}
	data, err = json.Marshal(tree)
	if err != nil {
		return nil, err
	}

	var cfg Config
	dec = json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return nil, err
	}
	if err := errors.Join(placeholders, cfg.Validate()); err != nil {
		return nil, err
	}
	return &cfg, nil
}
