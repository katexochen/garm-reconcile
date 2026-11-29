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
	"testing"

	"github.com/cloudbase/garm/params"

	"github.com/katexochen/garm-reconcile/internal/config"
	"github.com/katexochen/garm-reconcile/internal/garm/garmtest"
)

// defaultEndpoint returns the endpoint garm ships the way the controller
// has it.
func defaultEndpoint(srv *garmtest.Server) (endpoint params.ForgeEndpoint) {
	srv.State(func(st *garmtest.State) { endpoint = *st.Endpoints[0] })
	return endpoint
}

// withUnusedDefaultEndpoint returns a desired state whose credentials are
// for another endpoint than the one garm ships.
func withUnusedDefaultEndpoint() *config.Config {
	cfg := desiredState()
	cfg.GitHub.Endpoints = map[string]config.Endpoint{
		"ghes": {
			APIBaseURL:    "https://ghes.example.com/api/v3",
			BaseURL:       "https://ghes.example.com",
			UploadBaseURL: "https://ghes.example.com/api/uploads",
		},
	}
	cfg.GitHub.Credentials["main"] = config.Credentials{Endpoint: "ghes", PAT: &config.PAT{OAuth2Token: "t"}}
	return cfg
}

func TestDefaultEndpointIsDeclared(t *testing.T) {
	cfg := desiredState()
	srv := initialized(t, cfg)
	shipped := defaultEndpoint(srv)

	// Its URLs are the ones garm ships unless they are declared.
	bundle := garmtest.Certificate(t)
	cfg.GitHub.Endpoints = map[string]config.Endpoint{"github.com": {
		Description:      "with more runner releases",
		CACertBundle:     bundle,
		ToolsMetadataURL: "https://tools.example.com/releases",
	}}
	want := []string{"update github endpoint github.com (description, ca_cert_bundle, tools_metadata_url)"}
	assertEqual(t, "planned changes", run{srv: srv, cfg: cfg, dryRun: true}.ensure(t), want)
	assertEqual(t, "changes", run{srv: srv, cfg: cfg}.ensure(t), want)
	declared := shipped
	declared.Description = "with more runner releases"
	declared.CACertBundle = []byte(bundle)
	declared.ToolsMetadataURL = "https://tools.example.com/releases"
	assertEqual(t, "endpoint", defaultEndpoint(srv), declared)
	assertEqual(t, "changes of the second run", run{srv: srv, cfg: cfg}.ensure(t), nil)
	assertEqual(t, "pruned", run{srv: srv, cfg: cfg}.prune(t), nil)
	srv.State(func(st *garmtest.State) { assertEqual(t, "endpoints", len(st.Endpoints), 1) })

	// Declaring the URLs it has changes nothing.
	withURLs := cfg.GitHub.Endpoints["github.com"]
	withURLs.APIBaseURL, withURLs.BaseURL, withURLs.UploadBaseURL = shipped.APIBaseURL, shipped.BaseURL, shipped.UploadBaseURL
	cfg.GitHub.Endpoints["github.com"] = withURLs
	assertEqual(t, "changes with its URLs", run{srv: srv, cfg: cfg}.ensure(t), nil)

	// Garm does not protect the endpoint it ships, so its URLs cannot
	// change either while credentials use it.
	withURLs.BaseURL = "https://proxy.example.com"
	cfg.GitHub.Endpoints["github.com"] = withURLs
	rec, _ := run{srv: srv, cfg: cfg}.reconciler(t)
	err := rec.Ensure(context.Background())
	if want := "github endpoint github.com: base_url cannot be changed while credentials use the endpoint, declare a new endpoint instead"; err == nil || err.Error() != want {
		t.Errorf("Ensure() = %v, want %s", err, want)
	}
}

// The description of a declared endpoint is the declared one, also where
// that is none.
func TestDefaultEndpointDeclaredWithoutDescription(t *testing.T) {
	cfg := desiredState()
	srv := initialized(t, cfg)
	cfg.GitHub.Endpoints = map[string]config.Endpoint{"github.com": {ToolsMetadataURL: "https://tools.example.com/releases"}}
	want := []string{"update github endpoint github.com (description, tools_metadata_url)"}
	assertEqual(t, "changes", run{srv: srv, cfg: cfg}.ensure(t), want)
	assertEqual(t, "description", defaultEndpoint(srv).Description, "")
	assertEqual(t, "changes of the second run", run{srv: srv, cfg: cfg}.ensure(t), nil)
}

func TestDefaultEndpointIsMatchedWithoutCase(t *testing.T) {
	cfg := desiredState()
	srv := initialized(t, cfg)
	cfg.GitHub.Endpoints = map[string]config.Endpoint{"GitHub.com": {Description: "declared"}}
	assertEqual(t, "changes", run{srv: srv, cfg: cfg}.ensure(t), []string{"update github endpoint GitHub.com (description)"})
	assertEqual(t, "description", defaultEndpoint(srv).Description, "declared")
	assertEqual(t, "pruned", run{srv: srv, cfg: cfg}.prune(t), nil)
}

// Like every setting that is not declared, the endpoint garm ships is
// garm's default unless it is declared. Its tools metadata URL is left
// alone where garm is not known to have one.
func TestUndeclaredDefaultEndpointIsReset(t *testing.T) {
	const tools = "https://tools.example.com/releases"
	for version, managesTools := range map[string]bool{"v0.2.2": true, "v0.2.1": false, "": false} {
		cfg := withUnusedDefaultEndpoint()
		srv := initialized(t, cfg)
		srv.State(func(st *garmtest.State) { st.Controller.Version = version })
		shipped := defaultEndpoint(srv)
		assertEqual(t, "changes of an untouched controller with garm "+version, run{srv: srv, cfg: cfg}.ensure(t), nil)

		srv.State(func(st *garmtest.State) {
			st.Endpoints[0].Description = "changed by hand"
			st.Endpoints[0].APIBaseURL = "https://proxy.example.com/api"
			st.Endpoints[0].BaseURL = "https://proxy.example.com"
			st.Endpoints[0].UploadBaseURL = "https://proxy.example.com/uploads"
			st.Endpoints[0].ToolsMetadataURL = tools
		})
		want := []string{"update github endpoint github.com (api_base_url, base_url, description, upload_base_url)"}
		if managesTools {
			want = []string{"update github endpoint github.com (api_base_url, base_url, description, tools_metadata_url, upload_base_url)"}
		} else {
			shipped.ToolsMetadataURL = tools
		}
		assertEqual(t, "planned changes with garm "+version, run{srv: srv, cfg: cfg, dryRun: true}.ensure(t), want)
		assertEqual(t, "changes with garm "+version, run{srv: srv, cfg: cfg}.ensure(t), want)
		assertEqual(t, "endpoint with garm "+version, defaultEndpoint(srv), shipped)
		assertEqual(t, "changes of the second run with garm "+version, run{srv: srv, cfg: cfg}.ensure(t), nil)
		assertEqual(t, "pruned with garm "+version, run{srv: srv, cfg: cfg}.prune(t), nil)
	}
}

func TestUndeclaredDefaultEndpointThatCannotBeReset(t *testing.T) {
	const instead = ", declare the endpoint the way it is instead, as export writes it"
	bundle := []byte(garmtest.Certificate(t))
	tests := map[string]struct {
		change  func(*params.ForgeEndpoint)
		wantErr string
	}{
		"CA bundle": {
			change:  func(e *params.ForgeEndpoint) { e.CACertBundle = bundle },
			wantErr: "github endpoint github.com: garm cannot remove the CA bundle of an endpoint" + instead,
		},
		"URL of an endpoint in use": {
			change:  func(e *params.ForgeEndpoint) { e.UploadBaseURL = "https://proxy.example.com/uploads" },
			wantErr: "github endpoint github.com: upload_base_url cannot be changed while credentials use the endpoint" + instead,
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			cfg := desiredState()
			srv := initialized(t, cfg)
			srv.State(func(st *garmtest.State) { tt.change(st.Endpoints[0]) })
			for _, dryRun := range []bool{true, false} {
				rec, _ := run{srv: srv, cfg: cfg, dryRun: dryRun}.reconciler(t)
				if err := rec.Ensure(context.Background()); err == nil || err.Error() != tt.wantErr {
					t.Errorf("Ensure() = %v, want %s", err, tt.wantErr)
				}
			}
			assertEqual(t, "mutations", takeMutations(srv), nil)

			// The exported state declares it, and is accepted.
			exported := exportedState(t, srv, cfg.Admin)
			assertEqual(t, "changes with the exported state", run{srv: srv, cfg: exported}.prune(t), nil)
		})
	}
}

// Garm lets the endpoint it ships be deleted and only creates it anew when
// no endpoint is left.
func TestDefaultEndpointThatWasDeleted(t *testing.T) {
	shipped := params.ForgeEndpoint{
		Name:          "github.com",
		Description:   "The github.com endpoint",
		EndpointType:  params.GithubEndpointType,
		APIBaseURL:    "https://api.github.com/",
		BaseURL:       "https://github.com",
		UploadBaseURL: "https://uploads.github.com/",
	}
	deleted := func(t *testing.T) (*config.Config, *garmtest.Server) {
		cfg := withUnusedDefaultEndpoint()
		srv := initialized(t, cfg)
		srv.State(func(st *garmtest.State) { st.Endpoints = st.Endpoints[1:] })
		return cfg, srv
	}
	created := func(srv *garmtest.Server) (endpoint params.ForgeEndpoint) {
		srv.State(func(st *garmtest.State) { endpoint = *st.Endpoints[1] })
		return endpoint
	}

	t.Run("not used", func(t *testing.T) {
		cfg, srv := deleted(t)
		assertEqual(t, "changes", run{srv: srv, cfg: cfg}.ensure(t), nil)
		assertEqual(t, "pruned", run{srv: srv, cfg: cfg}.prune(t), nil)
		exported := exportedState(t, srv, cfg.Admin)
		assertEqual(t, "exported endpoints", exported.GitHub.Endpoints, cfg.GitHub.Endpoints)
		r := run{srv: srv, cfg: exported, dryRun: true}
		assertEqual(t, "changes with the exported state", r.ensure(t), nil)
		assertEqual(t, "pruned with the exported state", r.prune(t), nil)
		srv.State(func(st *garmtest.State) { assertEqual(t, "endpoints", len(st.Endpoints), 1) })
	})

	// Credentials can name it without it being declared.
	t.Run("used by declared credentials", func(t *testing.T) {
		cfg, srv := deleted(t)
		cfg.GitHub.Credentials["public"] = config.Credentials{Endpoint: "github.com", PAT: &config.PAT{OAuth2Token: "t"}}
		want := []string{"create github endpoint github.com", "create github credentials public"}
		assertEqual(t, "planned changes", run{srv: srv, cfg: cfg, dryRun: true}.ensure(t), want)
		assertEqual(t, "changes", run{srv: srv, cfg: cfg}.ensure(t), want)
		assertEqual(t, "endpoint", created(srv), shipped)
		assertEqual(t, "changes of the second run", run{srv: srv, cfg: cfg}.ensure(t), nil)
		assertEqual(t, "pruned", run{srv: srv, cfg: cfg}.prune(t), nil)
	})

	t.Run("declared", func(t *testing.T) {
		cfg, srv := deleted(t)
		cfg.GitHub.Endpoints["github.com"] = config.Endpoint{Description: "declared"}
		assertEqual(t, "changes", run{srv: srv, cfg: cfg}.ensure(t), []string{"create github endpoint github.com"})
		declared := shipped
		declared.Description = "declared"
		assertEqual(t, "endpoint", created(srv), declared)
		assertEqual(t, "changes of the second run", run{srv: srv, cfg: cfg}.ensure(t), nil)
		assertEqual(t, "pruned", run{srv: srv, cfg: cfg}.prune(t), nil)
	})
}
