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

package reconcile

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/cloudbase/garm/params"
	"github.com/cloudbase/garm/util/appdefaults"

	"github.com/katexochen/garm-reconcile/internal/config"
	"github.com/katexochen/garm-reconcile/internal/garm"
)

func (r *Reconciler) ensureEndpoints(ctx context.Context, f *forge) error {
	existing, err := r.client.ListEndpoints(ctx, f.typ)
	if err != nil {
		return fmt.Errorf("listing %s: %w", f.kind("endpoints"), err)
	}
	credentials, err := r.client.ListCredentials(ctx, f.typ)
	if err != nil {
		return fmt.Errorf("listing %s: %w", f.kind("credentials"), err)
	}
	wanted := r.endpoints(f)
	for _, name := range sortedKeys(wanted) {
		want := wanted[name]
		idx := slices.IndexFunc(existing, func(have params.ForgeEndpoint) bool {
			return strings.EqualFold(have.Name, name)
		})
		switch {
		case idx >= 0:
			inUse := slices.ContainsFunc(credentials, func(c params.ForgeCredentials) bool {
				return strings.EqualFold(c.Endpoint.Name, name)
			})
			err = r.updateEndpoint(ctx, f, name, want, existing[idx], inUse)
		case f.declaresEndpoint(name) || f.usesEndpoint(name):
			create := garm.CreateEndpointParams{
				Name:             name,
				Description:      want.Description,
				APIBaseURL:       want.APIBaseURL,
				BaseURL:          want.BaseURL,
				UploadBaseURL:    want.UploadBaseURL,
				CACertBundle:     []byte(want.CACertBundle),
				ToolsMetadataURL: want.ToolsMetadataURL,
			}
			if f.typ == params.GiteaEndpointType {
				create.UseInternalToolsMetadata = &want.UseInternalToolsMetadata
			}
			err = r.apply(Change{Action: Create, Kind: f.kind("endpoint"), Name: name}, func() error {
				return r.client.CreateEndpoint(ctx, f.typ, create)
			})
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// endpoints returns what the endpoints of the forge are to be. The endpoint
// garm ships is among them without being declared, as garm ships it: like
// any setting that is not declared, it is garm's default. Where it was
// deleted, it is only created for declared credentials to use, as an
// exported state would not match its controller otherwise.
func (r *Reconciler) endpoints(f *forge) map[string]config.Endpoint {
	if f.typ != params.GithubEndpointType {
		return f.cfg.Endpoints
	}
	endpoints := r.cfg.GitHubEndpoints()
	if !f.declaresEndpoint(config.DefaultGitHubEndpoint) {
		endpoints[config.DefaultGitHubEndpoint] = config.DefaultGitHubEndpointSettings()
	}
	return endpoints
}

// usesEndpoint reports whether declared credentials are for the endpoint.
func (f *forge) usesEndpoint(name string) bool {
	for _, creds := range f.cfg.Credentials {
		if strings.EqualFold(creds.Endpoint, name) {
			return true
		}
	}
	return false
}

// updateEndpoint updates an endpoint. inUse tells whether credentials use
// it, in which case garm does not change its URLs.
func (r *Reconciler) updateEndpoint(ctx context.Context, f *forge, name string, want config.Endpoint, have params.ForgeEndpoint, inUse bool) error {
	update := garm.UpdateEndpointParams{Description: &want.Description}
	instead := "declare a new endpoint instead"
	if !f.declaresEndpoint(name) {
		instead = "declare the endpoint the way it is instead, as export writes it"
	}
	var fields []string
	if want.APIBaseURL != have.APIBaseURL {
		update.APIBaseURL = &want.APIBaseURL
		fields = append(fields, "api_base_url")
	}
	if want.BaseURL != have.BaseURL {
		update.BaseURL = &want.BaseURL
		fields = append(fields, "base_url")
	}
	if want.Description != have.Description {
		fields = append(fields, "description")
	}
	if want.CACertBundle != string(have.CACertBundle) {
		if want.CACertBundle == "" {
			return fmt.Errorf("%s %s: garm cannot remove the CA bundle of an endpoint, %s",
				f.kind("endpoint"), name, instead)
		}
		update.CACertBundle = []byte(want.CACertBundle)
		fields = append(fields, "ca_cert_bundle")
	}
	if tools := f.toolsMetadataURL(want); r.managesToolsMetadataURL(f) && tools != have.ToolsMetadataURL {
		update.ToolsMetadataURL = &tools
		fields = append(fields, "tools_metadata_url")
	}
	// Only GitHub endpoints have an upload URL.
	if want.UploadBaseURL != have.UploadBaseURL {
		update.UploadBaseURL = &want.UploadBaseURL
		fields = append(fields, "upload_base_url")
	}
	// Only Gitea endpoints can do without asking for the runner releases.
	if f.typ == params.GiteaEndpointType {
		update.UseInternalToolsMetadata = &want.UseInternalToolsMetadata
		internal := have.UseInternalToolsMetadata != nil && *have.UseInternalToolsMetadata
		if want.UseInternalToolsMetadata != internal {
			fields = append(fields, "use_internal_tools_metadata")
		}
	}
	if len(fields) == 0 {
		return nil
	}
	for _, url := range []string{"api_base_url", "base_url", "upload_base_url"} {
		if inUse && slices.Contains(fields, url) {
			return fmt.Errorf("%s %s: %s cannot be changed while credentials use the endpoint, %s",
				f.kind("endpoint"), name, url, instead)
		}
	}
	return r.apply(Change{Action: Update, Kind: f.kind("endpoint"), Name: name, Fields: fields}, func() error {
		return r.client.UpdateEndpoint(ctx, f.typ, have.Name, update)
	})
}

func (r *Reconciler) pruneEndpoints(ctx context.Context, f *forge) error {
	existing, err := r.client.ListEndpoints(ctx, f.typ)
	if err != nil {
		return fmt.Errorf("listing %s: %w", f.kind("endpoints"), err)
	}
	for _, have := range existing {
		// The endpoint garm ships is never deleted: not declared, it is
		// the one garm ships.
		if f.declaresEndpoint(have.Name) || (f.typ == params.GithubEndpointType && config.IsDefaultGitHubEndpoint(have.Name)) {
			continue
		}
		err := r.apply(Change{Action: Delete, Kind: f.kind("endpoint"), Name: have.Name}, func() error {
			return r.client.DeleteEndpoint(ctx, f.typ, have.Name)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func (f *forge) declaresEndpoint(name string) bool {
	for declared := range f.cfg.Endpoints {
		if strings.EqualFold(declared, name) {
			return true
		}
	}
	return false
}

// managesToolsMetadataURL reports whether the tools metadata URL of the
// endpoints of a forge is reconciled. GitHub endpoints have one since garm
// v0.2.2. On a controller that is not known to be of that release, the URL
// cannot be declared and is left as it is.
func (r *Reconciler) managesToolsMetadataURL(f *forge) bool {
	return f.typ != params.GithubEndpointType || r.release.provides(releaseV022)
}

// toolsMetadataURL returns where garm looks for the runner releases of an
// endpoint, which is its default when no URL is declared for a Gitea
// endpoint.
func (f *forge) toolsMetadataURL(want config.Endpoint) string {
	if want.ToolsMetadataURL == "" && f.typ == params.GiteaEndpointType {
		return appdefaults.GiteaRunnerReleasesURL
	}
	return want.ToolsMetadataURL
}
