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

package garm_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	commonparams "github.com/cloudbase/garm-provider-common/params"
	"github.com/cloudbase/garm/params"

	"github.com/katexochen/garm-reconcile/internal/garm"
	"github.com/katexochen/garm-reconcile/internal/garm/garmtest"
)

var admin = params.NewUserParams{Username: "admin", Email: "admin@example.com", Password: "hunter2"}

func ptr[T any](v T) *T { return &v }

func newClient(t *testing.T, srv *garmtest.Server) *garm.Client {
	t.Helper()
	client, err := garm.NewClient(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

// configuredClient returns a client that is logged in to an initialized
// controller with its URLs set.
func configuredClient(t *testing.T) (*garm.Client, *garmtest.Server) {
	t.Helper()
	ctx := context.Background()
	srv := garmtest.NewServer(t)
	client := newClient(t, srv)
	if err := client.FirstRun(ctx, admin); err != nil {
		t.Fatal(err)
	}
	if err := client.Login(ctx, admin.Username, admin.Password); err != nil {
		t.Fatal(err)
	}
	err := client.UpdateController(ctx, params.UpdateControllerParams{
		MetadataURL: ptr("http://garm/api/v1/metadata"),
		CallbackURL: ptr("http://garm/api/v1/callbacks"),
		AgentURL:    ptr("http://garm/agent"),
	})
	if err != nil {
		t.Fatal(err)
	}
	return client, srv
}

func TestNewClientRejectsRelativeURL(t *testing.T) {
	for _, url := range []string{"", "localhost:9997", "/api"} {
		if _, err := garm.NewClient(url); err == nil {
			t.Errorf("NewClient(%q) succeeded, want an error", url)
		}
	}
}

func TestInitialization(t *testing.T) {
	ctx := context.Background()
	srv := garmtest.NewServer(t)
	client := newClient(t, srv)

	err := client.Login(ctx, admin.Username, admin.Password)
	if !garm.IsNotInitialized(err) {
		t.Fatalf("Login() before the first run: error = %v, want not initialized", err)
	}
	if err := client.FirstRun(ctx, admin); err != nil {
		t.Fatal(err)
	}
	if err := client.FirstRun(ctx, admin); err == nil || garm.IsNotInitialized(err) {
		t.Errorf("second FirstRun(): error = %v, want a conflict", err)
	}

	if _, err := client.ControllerInfo(ctx); err == nil {
		t.Error("ControllerInfo() succeeded without logging in")
	}
	err = client.Login(ctx, admin.Username, "wrong")
	var apiErr *garm.Error
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusUnauthorized {
		t.Errorf("Login() with a wrong password: error = %v, want HTTP 401", err)
	}
	if err := client.Login(ctx, admin.Username, admin.Password); err != nil {
		t.Fatal(err)
	}

	// Everything but the controller settings is unavailable until the
	// controller URLs are set.
	if _, err := client.ListCredentials(ctx, params.GithubEndpointType); err == nil {
		t.Error("ListCredentials() succeeded without controller URLs")
	}
	update := params.UpdateControllerParams{
		MetadataURL: ptr("http://garm/api/v1/metadata"),
		CallbackURL: ptr("http://garm/api/v1/callbacks"),
		AgentURL:    ptr("http://garm/agent"),
	}
	if err := client.UpdateController(ctx, update); err != nil {
		t.Fatal(err)
	}
	info, err := client.ControllerInfo(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if info.MetadataURL != *update.MetadataURL || info.CallbackURL != *update.CallbackURL || info.AgentURL != *update.AgentURL {
		t.Errorf("ControllerInfo() = %+v, want the URLs of %+v", info, update)
	}
	if _, err := client.ListCredentials(ctx, params.GithubEndpointType); err != nil {
		t.Errorf("ListCredentials() with controller URLs: %v", err)
	}
}

func TestCredentials(t *testing.T) {
	ctx := context.Background()
	client, srv := configuredClient(t)

	create := params.CreateGithubCredentialsParams{
		Name:     "main",
		Endpoint: "github.com",
		AuthType: params.ForgeAuthTypePAT,
		PAT:      params.GithubPAT{OAuth2Token: "ghp_old"},
	}
	if err := client.CreateCredentials(ctx, params.GithubEndpointType, create); err != nil {
		t.Fatal(err)
	}
	creds, err := client.ListCredentials(ctx, params.GithubEndpointType)
	if err != nil {
		t.Fatal(err)
	}
	if len(creds) != 1 || creds[0].Name != "main" || creds[0].Endpoint.Name != "github.com" || creds[0].AuthType != params.ForgeAuthTypePAT {
		t.Fatalf("ListCredentials() = %+v, want the created credentials", creds)
	}

	update := params.UpdateGithubCredentialsParams{
		Description: ptr("rotated"),
		PAT:         &params.GithubPAT{OAuth2Token: "ghp_new"},
	}
	if err := client.UpdateCredentials(ctx, params.GithubEndpointType, creds[0].ID, update); err != nil {
		t.Fatal(err)
	}
	srv.State(func(st *garmtest.State) {
		if got := st.Credentials[0]; got.Description != "rotated" || got.PAT.OAuth2Token != "ghp_new" {
			t.Errorf("credentials after update = %+v, want the new description and token", got)
		}
	})

	if err := client.DeleteCredentials(ctx, params.GithubEndpointType, creds[0].ID); err != nil {
		t.Fatal(err)
	}
	srv.State(func(st *garmtest.State) {
		if len(st.Credentials) != 0 {
			t.Errorf("credentials after delete = %+v, want none", st.Credentials)
		}
	})
}

func TestEntitiesAndPools(t *testing.T) {
	ctx := context.Background()
	client, srv := configuredClient(t)
	err := client.CreateCredentials(ctx, params.GithubEndpointType, params.CreateGithubCredentialsParams{
		Name: "main", Endpoint: "github.com", AuthType: params.ForgeAuthTypePAT,
		PAT: params.GithubPAT{OAuth2Token: "ghp_token"},
	})
	if err != nil {
		t.Fatal(err)
	}

	names := map[garm.EntityKind]garm.CreateEntityParams{
		garm.Repository:   {Owner: "owner", Name: "repo"},
		garm.Organization: {Name: "my-org"},
		garm.Enterprise:   {Name: "corp"},
	}
	for kind, create := range names {
		t.Run(string(kind), func(t *testing.T) {
			create.CredentialsName = "main"
			create.WebhookSecret = "secret"
			create.ForgeType = params.GithubEndpointType
			created, err := client.CreateEntity(ctx, kind, create)
			if err != nil {
				t.Fatal(err)
			}

			entities, err := client.ListEntities(ctx, kind)
			if err != nil {
				t.Fatal(err)
			}
			want := garm.Entity{
				ID: created.ID, Owner: create.Owner, Name: create.Name, CredentialsName: "main",
			}
			want.Endpoint = entities[0].Endpoint
			if len(entities) != 1 || !reflect.DeepEqual(entities[0], want) || want.Endpoint.Name != "github.com" {
				t.Fatalf("ListEntities() = %+v, want [%+v]", entities, want)
			}

			update := params.UpdateEntityParams{PoolBalancerType: params.PoolBalancerTypePack, AgentMode: ptr(true)}
			if err := client.UpdateEntity(ctx, kind, created.ID, update); err != nil {
				t.Fatal(err)
			}
			entities, err = client.ListEntities(ctx, kind)
			if err != nil {
				t.Fatal(err)
			}
			if got := entities[0]; got.PoolBalancerType != params.PoolBalancerTypePack || !got.AgentMode {
				t.Errorf("entity after update = %+v, want pack balancing and agent mode", got)
			}

			testPools(t, client, srv, kind, created.ID)

			if err := client.DeleteEntity(ctx, kind, created.ID); err != nil {
				t.Fatal(err)
			}
			entities, err = client.ListEntities(ctx, kind)
			if err != nil {
				t.Fatal(err)
			}
			if len(entities) != 0 {
				t.Errorf("ListEntities() after delete = %+v, want none", entities)
			}
		})
	}
}

func testPools(t *testing.T, client *garm.Client, srv *garmtest.Server, kind garm.EntityKind, entityID string) {
	t.Helper()
	ctx := context.Background()
	create := params.CreatePoolParams{
		RunnerPrefix: params.RunnerPrefix{Prefix: "coco"},
		ProviderName: "incus",
		Image:        "ubuntu",
		Flavor:       "default",
		OSType:       commonparams.Linux,
		OSArch:       commonparams.Amd64,
		Tags:         []string{"coco"},
		MaxRunners:   2,
		ExtraSpecs:   []byte(`{"disable_updates":true}`),
	}
	if err := client.CreateEntityPool(ctx, kind, entityID, create); err != nil {
		t.Fatal(err)
	}
	pools, err := client.ListEntityPools(ctx, kind, entityID)
	if err != nil {
		t.Fatal(err)
	}
	if len(pools) != 1 || pools[0].Prefix != "coco" || pools[0].ProviderName != "incus" {
		t.Fatalf("ListEntityPools() = %+v, want the created pool", pools)
	}
	// Garm stores its default bootstrap timeout only for the pools of
	// repositories, and lists what it stored.
	var listedTimeout uint
	if kind == garm.Repository {
		listedTimeout = 20
	}
	if pools[0].ExtraSpecs != nil || pools[0].TemplateName != "" || pools[0].RunnerBootstrapTimeout != listedTimeout {
		t.Errorf("ListEntityPools() = %+v, want the pool with the bootstrap timeout %d and without extra specs and template name, like garm lists it",
			pools[0], listedTimeout)
	}
	pool, err := client.GetPool(ctx, pools[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if string(pool.ExtraSpecs) != `{"disable_updates":true}` || pool.TemplateName == "" || pool.RunnerBootstrapTimeout != 20 {
		t.Errorf("GetPool() = %+v, want the created extra specs, the name of the template and the default bootstrap timeout", pool)
	}

	if err := client.DeleteEntity(ctx, kind, entityID); !garm.IsBadRequest(err) {
		t.Errorf("DeleteEntity() with a pool: error = %v, want a bad request", err)
	}

	if err := client.UpdatePool(ctx, pool.ID, params.UpdatePoolParams{MaxRunners: ptr(uint(4))}); err != nil {
		t.Fatal(err)
	}
	pool, err = client.GetPool(ctx, pool.ID)
	if err != nil {
		t.Fatal(err)
	}
	if pool.MaxRunners != 4 {
		t.Errorf("max_runners after update = %d, want 4", pool.MaxRunners)
	}
	if err := client.UpdatePool(ctx, pool.ID, params.UpdatePoolParams{ProxyID: ptr(uint(1000))}); !garm.IsBadRequest(err) {
		t.Errorf("UpdatePool() with a proxy that does not exist: error = %v, want a bad request", err)
	}

	srv.State(func(st *garmtest.State) {
		st.Instances = append(st.Instances,
			&params.Instance{Name: "coco-idle", PoolID: pool.ID, Status: commonparams.InstanceRunning, RunnerStatus: params.RunnerIdle},
			&params.Instance{Name: "coco-busy", PoolID: pool.ID, Status: commonparams.InstanceRunning, RunnerStatus: params.RunnerActive},
		)
	})
	instances, err := client.ListPoolInstances(ctx, pool.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(instances) != 2 {
		t.Fatalf("ListPoolInstances() = %+v, want two instances", instances)
	}
	if err := client.DeletePool(ctx, pool.ID); !garm.IsBadRequest(err) {
		t.Errorf("DeletePool() with runners: error = %v, want a bad request", err)
	}
	if err := client.DeleteInstance(ctx, "coco-busy"); !garm.IsBadRequest(err) {
		t.Errorf("DeleteInstance() of a busy runner: error = %v, want a bad request", err)
	}
	if err := client.DeleteInstance(ctx, "coco-idle"); err != nil {
		t.Fatal(err)
	}
	srv.State(func(st *garmtest.State) { st.Instances = nil })
	if err := client.DeletePool(ctx, pool.ID); err != nil {
		t.Fatal(err)
	}
}

func TestForgeInstances(t *testing.T) {
	ctx := context.Background()
	client, srv := configuredClient(t)
	gitea := params.GiteaEndpointType
	for endpoint, creds := range map[string]string{"local": "main", "other": "elsewhere"} {
		create := garm.CreateEndpointParams{Name: endpoint, APIBaseURL: "http://" + endpoint + "/api/v1", BaseURL: "http://" + endpoint}
		if err := client.CreateEndpoint(ctx, gitea, create); err != nil {
			t.Fatal(err)
		}
		err := client.CreateCredentials(ctx, gitea, params.CreateGithubCredentialsParams{
			Name: creds, Endpoint: endpoint, AuthType: params.ForgeAuthTypePAT, PAT: params.GithubPAT{OAuth2Token: "token"},
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	create := garm.CreateEntityParams{EndpointName: "local", CredentialsName: "elsewhere", WebhookSecret: "secret", ForgeType: gitea}
	if _, err := client.CreateEntity(ctx, garm.ForgeInstance, create); !garm.IsBadRequest(err) {
		t.Errorf("CreateEntity() with credentials of another endpoint: error = %v, want a bad request", err)
	}
	create.CredentialsName = "main"
	create.ForgeType = params.GithubEndpointType
	if _, err := client.CreateEntity(ctx, garm.ForgeInstance, create); !garm.IsBadRequest(err) {
		t.Errorf("CreateEntity() for GitHub: error = %v, want a bad request", err)
	}
	create.ForgeType = gitea
	created, err := client.CreateEntity(ctx, garm.ForgeInstance, create)
	if err != nil {
		t.Fatal(err)
	}
	var conflict *garm.Error
	if _, err := client.CreateEntity(ctx, garm.ForgeInstance, create); !errors.As(err, &conflict) || conflict.StatusCode != http.StatusConflict {
		t.Errorf("CreateEntity() for an endpoint that has one: error = %v, want a conflict", err)
	}

	instances, err := client.ListEntities(ctx, garm.ForgeInstance)
	if err != nil {
		t.Fatal(err)
	}
	if len(instances) != 1 || instances[0].ID != created.ID || instances[0].FullName() != "local" || instances[0].CredentialsName != "main" {
		t.Fatalf("ListEntities() = %+v, want the forge instance of the endpoint local", instances)
	}

	update := params.UpdateEntityParams{CredentialsName: "elsewhere"}
	if err := client.UpdateEntity(ctx, garm.ForgeInstance, created.ID, update); !garm.IsBadRequest(err) {
		t.Errorf("UpdateEntity() with credentials of another endpoint: error = %v, want a bad request", err)
	}
	update = params.UpdateEntityParams{PoolBalancerType: params.PoolBalancerTypePack, AgentMode: ptr(true)}
	if err := client.UpdateEntity(ctx, garm.ForgeInstance, created.ID, update); err != nil {
		t.Fatal(err)
	}
	instances, err = client.ListEntities(ctx, garm.ForgeInstance)
	if err != nil {
		t.Fatal(err)
	}
	if got := instances[0]; got.PoolBalancerType != params.PoolBalancerTypePack || !got.AgentMode {
		t.Errorf("forge instance after update = %+v, want pack balancing and agent mode", got)
	}

	// Garm leaves it to its database to refuse.
	creds, err := client.ListCredentials(ctx, gitea)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range creds {
		if err := client.DeleteCredentials(ctx, gitea, c.ID); c.Name == "main" && !garm.IsServerError(err) {
			t.Errorf("DeleteCredentials() of credentials in use: error = %v, want a server error", err)
		}
	}

	srv.State(func(st *garmtest.State) { st.ManageWebhooks = true })
	if _, err := client.GetWebhook(ctx, garm.ForgeInstance, created.ID); !garm.IsNotFound(err) {
		t.Errorf("GetWebhook() = %v, want not found", err)
	}
	if err := client.InstallWebhook(ctx, garm.ForgeInstance, created.ID, params.InstallWebhookParams{}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.GetWebhook(ctx, garm.ForgeInstance, created.ID); err != nil {
		t.Errorf("GetWebhook() after install = %v", err)
	}

	testPools(t, client, srv, garm.ForgeInstance, created.ID)

	if err := client.DeleteEntity(ctx, garm.ForgeInstance, created.ID); err != nil {
		t.Fatal(err)
	}
	if instances, err := client.ListEntities(ctx, garm.ForgeInstance); err != nil || len(instances) != 0 {
		t.Errorf("ListEntities() after delete = %+v, %v, want none", instances, err)
	}

	// Garm v0.2.1 has no forge instances.
	srv.State(func(st *garmtest.State) { st.Controller.Version = "v0.2.1" })
	if _, err := client.ListEntities(ctx, garm.ForgeInstance); !garm.IsNotFound(err) {
		t.Errorf("ListEntities() with garm v0.2.1: error = %v, want not found", err)
	}
	if _, err := client.GetWebhook(ctx, garm.ForgeInstance, created.ID); !errors.Is(err, garm.ErrNoWebhooks) {
		t.Errorf("GetWebhook() with garm v0.2.1: error = %v, want it to look like garm manages no webhooks", err)
	}
}

// Garm answers with HTTP 401 when it rejects a token or a login and, since
// v0.2.2, when the forge rejects the credentials garm uses. With v0.2.2 it
// also passes on that the forge refuses the credentials a permission or
// rate-limits them.
func TestUnauthorizedAndForbidden(t *testing.T) {
	ctx := context.Background()
	client, srv := configuredClient(t)
	err := client.CreateCredentials(ctx, params.GithubEndpointType, params.CreateGithubCredentialsParams{
		Name: "main", Endpoint: "github.com", AuthType: params.ForgeAuthTypePAT,
		PAT: params.GithubPAT{OAuth2Token: "ghp_token"},
	})
	if err != nil {
		t.Fatal(err)
	}
	org, err := client.CreateEntity(ctx, garm.Organization, garm.CreateEntityParams{
		Name: "my-org", CredentialsName: "main", WebhookSecret: "secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.State(func(st *garmtest.State) { st.ManageWebhooks = true })

	for _, version := range []string{"v0.2.1", "v0.2.2"} {
		srv.State(func(st *garmtest.State) {
			st.Controller.Version = version
			st.FailingWebhookReads, st.WebhookReadFailure = 1, http.StatusUnauthorized
		})
		_, err := client.GetWebhook(ctx, garm.Organization, org.ID)
		passedOn := version == "v0.2.2"
		if garm.IsForgeUnauthorized(err) != passedOn || garm.IsServerError(err) == passedOn || garm.IsTokenRejected(err) {
			t.Errorf("GetWebhook() with garm %s and a token the forge rejects: error = %v", version, err)
		}

		srv.State(func(st *garmtest.State) { st.UnreadableWebhooks = http.StatusForbidden })
		_, err = client.GetWebhook(ctx, garm.Organization, org.ID)
		if garm.IsPermissionDenied(err) != passedOn || garm.IsRateLimited(err) || garm.IsServerError(err) == passedOn {
			t.Errorf("GetWebhook() with garm %s and a token without permission: error = %v", version, err)
		}
		srv.State(func(st *garmtest.State) { st.UnreadableWebhooks, st.RateLimitedWebhooks = 0, true })
		_, err = client.GetWebhook(ctx, garm.Organization, org.ID)
		if garm.IsRateLimited(err) != passedOn || garm.IsPermissionDenied(err) || garm.IsServerError(err) == passedOn {
			t.Errorf("GetWebhook() with garm %s and a rate-limited token: error = %v", version, err)
		}
		srv.State(func(st *garmtest.State) { st.RateLimitedWebhooks = false })
	}

	err = client.Login(ctx, admin.Username, "wrong")
	if !garm.IsUnauthorized(err) || garm.IsTokenRejected(err) {
		t.Errorf("Login() with a wrong password: error = %v, want a rejected login", err)
	}
	client.SetToken("malformed")
	if _, err := client.ControllerInfo(ctx); !garm.IsTokenRejected(err) || garm.IsForgeUnauthorized(err) {
		t.Errorf("ControllerInfo() with a token garm did not issue: error = %v, want the token rejected", err)
	}
}

// Garm v0.2.2 answers both a rate limit and a missing permission of the
// forge with HTTP 403 "Forbidden", with the error of go-github in the
// details.
func TestRateLimited(t *testing.T) {
	const prefix = "error fetching webhook info: error listing hooks: error fetching hooks: forbidden: GET https://api.github.com/orgs/my-org/hooks?per_page=100: 403 "
	for _, tt := range []struct {
		name        string
		details     string
		rateLimited bool
	}{
		{name: "primary limit", details: "API rate limit exceeded for user ID 1. [rate reset in 59m59s]", rateLimited: true},
		{name: "primary limit with another message", details: "Forbidden [rate reset in 3s]", rateLimited: true},
		{name: "primary limit that just reset", details: "Forbidden [rate limit was reset 1s ago]", rateLimited: true},
		{name: "primary limit before the request", details: "API rate limit of 5000 still exceeded until 2026-12-13 12:00:00 +0000 UTC, not making remote request. [rate reset in 59m59s]", rateLimited: true},
		{name: "secondary limit", details: "You have exceeded a secondary rate limit. Please wait a few minutes before you try again.", rateLimited: true},
		{name: "secondary limit before the request", details: "API secondary rate limit exceeded until 2026-12-13 12:00:00 +0000 UTC, not making remote request.", rateLimited: true},
		{name: "permission", details: "Resource not accessible by integration []"},
		{name: "admin rights", details: "Must have admin rights to Repository. []"},
	} {
		err := fmt.Errorf("reading: %w", &garm.Error{StatusCode: http.StatusForbidden, Code: "Forbidden", Details: prefix + tt.details})
		if garm.IsRateLimited(err) != tt.rateLimited || garm.IsPermissionDenied(err) == tt.rateLimited {
			t.Errorf("%s: IsRateLimited(%v) = %t, IsPermissionDenied() = %t", tt.name, err, garm.IsRateLimited(err), garm.IsPermissionDenied(err))
		}
	}
	for _, err := range []error{
		&garm.Error{StatusCode: http.StatusInternalServerError, Code: "Server error"},
		&garm.Error{StatusCode: http.StatusBadRequest, Code: "Bad Request", Details: "API rate limit"},
		&garm.Error{StatusCode: http.StatusUnauthorized, Code: "Not Authorized"},
	} {
		if garm.IsRateLimited(err) || garm.IsPermissionDenied(err) {
			t.Errorf("IsRateLimited(%v) = %t, IsPermissionDenied() = %t, want neither", err, garm.IsRateLimited(err), garm.IsPermissionDenied(err))
		}
	}
}

func TestErrorMessage(t *testing.T) {
	ctx := context.Background()
	client := newClient(t, garmtest.NewServer(t))
	err := client.Login(ctx, admin.Username, admin.Password)
	if err == nil || !strings.Contains(err.Error(), "init_required: Missing superuser (HTTP 409)") {
		t.Errorf("error = %v, want it to describe the API error", err)
	}
}

func TestReadOnly(t *testing.T) {
	ctx := context.Background()
	client, srv := configuredClient(t)
	srv.State(func(st *garmtest.State) { st.Mutations = nil })

	client.ReadOnly()
	if err := client.Login(ctx, admin.Username, admin.Password); err != nil {
		t.Errorf("Login() with a read-only client: %v", err)
	}
	if _, err := client.ListCredentials(ctx, params.GithubEndpointType); err != nil {
		t.Errorf("ListCredentials() with a read-only client: %v", err)
	}
	err := client.UpdateController(ctx, params.UpdateControllerParams{WebhookURL: ptr("http://garm/webhooks")})
	if err == nil || !strings.Contains(err.Error(), "refusing PUT controller with a read-only client") {
		t.Errorf("UpdateController() with a read-only client = %v, want it to be refused", err)
	}
	srv.State(func(st *garmtest.State) {
		if len(st.Mutations) != 0 {
			t.Errorf("mutations = %v, want none", st.Mutations)
		}
	})
}

func TestNotFound(t *testing.T) {
	client, _ := configuredClient(t)
	err := client.DeleteInstance(context.Background(), "missing")
	if !garm.IsNotFound(err) || garm.IsBadRequest(err) {
		t.Errorf("DeleteInstance() of a missing instance: error = %v, want not found", err)
	}
}

func TestTemplates(t *testing.T) {
	ctx := context.Background()
	client, _ := configuredClient(t)

	created, err := client.CreateTemplate(ctx, params.CreateTemplateParams{
		Name: "nixos", OSType: commonparams.Linux, ForgeType: params.GithubEndpointType, Data: []byte("#!/bin/sh"),
	})
	if err != nil {
		t.Fatal(err)
	}
	templates, err := client.ListTemplates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Garm ships templates of its own.
	last := templates[len(templates)-1]
	if len(templates) != 5 || last.Name != "nixos" || last.Data != nil {
		t.Fatalf("ListTemplates() = %+v, want the created template without data", templates)
	}

	update := params.UpdateTemplateParams{Description: ptr("changed"), Data: []byte("#!/bin/bash")}
	if err := client.UpdateTemplate(ctx, created.ID, update); err != nil {
		t.Fatal(err)
	}
	template, err := client.GetTemplate(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if template.Description != "changed" || string(template.Data) != "#!/bin/bash" {
		t.Errorf("GetTemplate() = %+v, want the updated template", template)
	}

	if err := client.DeleteTemplate(ctx, created.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := client.GetTemplate(ctx, created.ID); !garm.IsNotFound(err) {
		t.Errorf("GetTemplate() after delete: error = %v, want not found", err)
	}
}

func TestProxies(t *testing.T) {
	ctx := context.Background()
	client, srv := configuredClient(t)

	created, err := client.CreateProxy(ctx, params.CreateProxyParams{
		Name: "egress", HTTPProxy: "http://proxy.example.com:3128", Username: "garm", Password: "hunter2",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.CreateProxy(ctx, params.CreateProxyParams{Name: "Egress", HTTPSProxy: "http://proxy.example.com:3128"})
	if err == nil || !strings.Contains(err.Error(), "a proxy already exists with the specified name") {
		t.Errorf("CreateProxy() with a taken name = %v, want a conflict", err)
	}
	proxies, err := client.ListProxies(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(proxies) != 1 || proxies[0].ID != created.ID || proxies[0].Username != "garm" || proxies[0].Password != "" {
		t.Fatalf("ListProxies() = %+v, want the created proxy without its password", proxies)
	}

	// Garm does not remove the username from a proxy that keeps its
	// password.
	err = client.UpdateProxy(ctx, created.ID, params.UpdateProxyParams{Username: ptr("")})
	if !garm.IsBadRequest(err) {
		t.Errorf("UpdateProxy() without username: error = %v, want a bad request", err)
	}
	update := params.UpdateProxyParams{HTTPProxy: ptr(""), HTTPSProxy: ptr("http://other.example.com:3128"), Username: ptr(""), Password: ptr("")}
	if err := client.UpdateProxy(ctx, created.ID, update); err != nil {
		t.Fatal(err)
	}
	srv.State(func(st *garmtest.State) {
		want := params.Proxy{ID: created.ID, Name: "egress", HTTPSProxy: "http://other.example.com:3128"}
		if got := *st.Proxies[0]; got != want {
			t.Errorf("proxy after update = %+v, want %+v", got, want)
		}
	})
	err = client.UpdateProxy(ctx, created.ID, params.UpdateProxyParams{HTTPSProxy: ptr("")})
	if !garm.IsBadRequest(err) {
		t.Errorf("UpdateProxy() without URLs: error = %v, want a bad request", err)
	}

	srv.State(func(st *garmtest.State) {
		st.Pools = append(st.Pools, &params.Pool{ID: "pool", ProxyID: created.ID, ProxyName: "egress"})
	})
	if err := client.DeleteProxy(ctx, created.ID); !garm.IsBadRequest(err) {
		t.Errorf("DeleteProxy() of a proxy in use: error = %v, want a bad request", err)
	}
	srv.State(func(st *garmtest.State) { st.Pools = nil })
	if err := client.DeleteProxy(ctx, created.ID); err != nil {
		t.Fatal(err)
	}
	if proxies, err := client.ListProxies(ctx); err != nil || len(proxies) != 0 {
		t.Errorf("ListProxies() after delete = %+v, %v, want none", proxies, err)
	}

	// Garm v0.2.1 has no proxies.
	srv.State(func(st *garmtest.State) { st.Controller.Version = "v0.2.1" })
	if _, err := client.ListProxies(ctx); !garm.IsNotFound(err) {
		t.Errorf("ListProxies() with garm v0.2.1: error = %v, want not found", err)
	}
}

func TestScaleSets(t *testing.T) {
	ctx := context.Background()
	client, srv := configuredClient(t)
	err := client.CreateCredentials(ctx, params.GithubEndpointType, params.CreateGithubCredentialsParams{
		Name: "main", Endpoint: "github.com", AuthType: params.ForgeAuthTypePAT,
		PAT: params.GithubPAT{OAuth2Token: "ghp_token"},
	})
	if err != nil {
		t.Fatal(err)
	}
	org, err := client.CreateEntity(ctx, garm.Organization, garm.CreateEntityParams{
		Name: "my-org", CredentialsName: "main", WebhookSecret: "secret",
	})
	if err != nil {
		t.Fatal(err)
	}

	create := params.CreateScaleSetParams{
		Name: "coco-set", ProviderName: "incus", Image: "ubuntu", Flavor: "default",
		OSType: commonparams.Linux, OSArch: commonparams.Amd64, MaxRunners: 2, Enabled: true,
		ExtraSpecs: []byte(`{"disable_updates":true}`),
	}
	if err := client.CreateEntityScaleSet(ctx, garm.Organization, org.ID, create); err != nil {
		t.Fatal(err)
	}
	sets, err := client.ListEntityScaleSets(ctx, garm.Organization, org.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(sets) != 1 || sets[0].Name != "coco-set" || sets[0].ExtraSpecs != nil {
		t.Fatalf("ListEntityScaleSets() = %+v, want the created scale set without extra specs", sets)
	}
	id := sets[0].ID
	set, err := client.GetScaleSet(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if string(set.ExtraSpecs) != `{"disable_updates":true}` {
		t.Errorf("GetScaleSet() returned the extra specs %s, want the created ones", set.ExtraSpecs)
	}

	srv.State(func(st *garmtest.State) {
		st.Instances = []*params.Instance{{Name: "set-idle", ScaleSetID: id, Status: commonparams.InstanceRunning, RunnerStatus: params.RunnerIdle}}
	})
	instances, err := client.ListScaleSetInstances(ctx, id)
	if err != nil || len(instances) != 1 {
		t.Fatalf("ListScaleSetInstances() = %+v, %v, want one instance", instances, err)
	}
	if err := client.DeleteScaleSet(ctx, id); !garm.IsBadRequest(err) {
		t.Errorf("DeleteScaleSet() with runners: error = %v, want a bad request", err)
	}
	if err := client.DeleteInstance(ctx, "set-idle"); err != nil {
		t.Fatal(err)
	}
	if err := client.DeleteScaleSet(ctx, id); !garm.IsBadRequest(err) {
		t.Errorf("DeleteScaleSet() of an enabled scale set: error = %v, want a bad request", err)
	}
	if err := client.DeleteEntity(ctx, garm.Organization, org.ID); !garm.IsBadRequest(err) {
		t.Errorf("DeleteEntity() with a scale set: error = %v, want a bad request", err)
	}
	if err := client.UpdateScaleSet(ctx, id, params.UpdateScaleSetParams{Enabled: ptr(false)}); err != nil {
		t.Fatal(err)
	}
	if err := client.DeleteScaleSet(ctx, id); err != nil {
		t.Fatal(err)
	}
}

// Garm v0.2.1 refuses the architectures that v0.2.2 added for a pool, but
// takes them for a scale set.
func TestArchitecturesOfV022(t *testing.T) {
	ctx := context.Background()
	client, srv := configuredClient(t)
	err := client.CreateCredentials(ctx, params.GithubEndpointType, params.CreateGithubCredentialsParams{
		Name: "main", Endpoint: "github.com", AuthType: params.ForgeAuthTypePAT,
		PAT: params.GithubPAT{OAuth2Token: "ghp_token"},
	})
	if err != nil {
		t.Fatal(err)
	}
	org, err := client.CreateEntity(ctx, garm.Organization, garm.CreateEntityParams{
		Name: "my-org", CredentialsName: "main", WebhookSecret: "secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{"v0.2.1", "v0.2.2"} {
		srv.State(func(st *garmtest.State) { st.Controller.Version = version })
		name := "power-" + version
		pool := params.CreatePoolParams{
			RunnerPrefix: params.RunnerPrefix{Prefix: name}, ProviderName: "incus", Image: "ubuntu", Flavor: "default",
			OSType: commonparams.Linux, OSArch: commonparams.Ppc64le, Tags: []string{"power"}, MaxRunners: 1,
		}
		err := client.CreateEntityPool(ctx, garm.Organization, org.ID, pool)
		if refused := version == "v0.2.1"; refused && !garm.IsBadRequest(err) || !refused && err != nil {
			t.Errorf("CreateEntityPool() of ppc64le with garm %s: error = %v, want refused: %t", version, err, refused)
		}
		set := params.CreateScaleSetParams{
			Name: name, ProviderName: "incus", Image: "ubuntu", Flavor: "default",
			OSType: commonparams.Linux, OSArch: commonparams.Ppc64le, MaxRunners: 1,
		}
		if err := client.CreateEntityScaleSet(ctx, garm.Organization, org.ID, set); err != nil {
			t.Errorf("CreateEntityScaleSet() of ppc64le with garm %s: %v", version, err)
		}
	}
}

func TestGiteaEndpointsAndCredentials(t *testing.T) {
	ctx := context.Background()
	client, _ := configuredClient(t)
	gitea := params.GiteaEndpointType

	create := garm.CreateEndpointParams{
		Name: "local", APIBaseURL: "http://gitea/api/v1", BaseURL: "http://gitea",
		ToolsMetadataURL: "http://gitea/releases.json",
	}
	if err := client.CreateEndpoint(ctx, gitea, create); err != nil {
		t.Fatal(err)
	}
	endpoints, err := client.ListEndpoints(ctx, gitea)
	if err != nil {
		t.Fatal(err)
	}
	if len(endpoints) != 1 || endpoints[0].Name != "local" || endpoints[0].ToolsMetadataURL != create.ToolsMetadataURL {
		t.Fatalf("ListEndpoints() = %+v, want the created endpoint", endpoints)
	}
	github, err := client.ListEndpoints(ctx, params.GithubEndpointType)
	if err != nil || len(github) != 1 || github[0].Name != "github.com" {
		t.Fatalf("ListEndpoints() for GitHub = %+v, %v, want the endpoint garm ships", github, err)
	}

	err = client.CreateCredentials(ctx, gitea, params.CreateGithubCredentialsParams{
		Name: "main", Endpoint: "local", AuthType: params.ForgeAuthTypePAT, PAT: params.GithubPAT{OAuth2Token: "token"},
	})
	if err != nil {
		t.Fatal(err)
	}
	creds, err := client.ListCredentials(ctx, gitea)
	if err != nil || len(creds) != 1 || creds[0].ForgeType != gitea {
		t.Fatalf("ListCredentials() = %+v, %v, want the Gitea credentials", creds, err)
	}
	if creds, err := client.ListCredentials(ctx, params.GithubEndpointType); err != nil || len(creds) != 0 {
		t.Errorf("ListCredentials() for GitHub = %+v, %v, want none", creds, err)
	}

	moved := garm.UpdateEndpointParams{BaseURL: ptr("http://other")}
	if err := client.UpdateEndpoint(ctx, gitea, "local", moved); !garm.IsBadRequest(err) {
		t.Errorf("UpdateEndpoint() of the URL of a used endpoint: error = %v, want a bad request", err)
	}
	if err := client.UpdateEndpoint(ctx, gitea, "local", garm.UpdateEndpointParams{Description: ptr("changed")}); err != nil {
		t.Fatal(err)
	}
	if err := client.DeleteEndpoint(ctx, gitea, "local"); !garm.IsBadRequest(err) {
		t.Errorf("DeleteEndpoint() of a used endpoint: error = %v, want a bad request", err)
	}
	if err := client.DeleteCredentials(ctx, gitea, creds[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := client.DeleteEndpoint(ctx, gitea, "local"); err != nil {
		t.Fatal(err)
	}
}
