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

// Package garmtest provides an in-memory fake of the garm API. It implements
// the endpoints garm-reconcile uses and mirrors the rules garm enforces on
// them, like refusing to delete a pool that has runners.
package garmtest

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	texttemplate "text/template"

	commonparams "github.com/cloudbase/garm-provider-common/params"
	commonutil "github.com/cloudbase/garm-provider-common/util"
	apiparams "github.com/cloudbase/garm/apiserver/params"
	"github.com/cloudbase/garm/params"
	"github.com/cloudbase/garm/util/appdefaults"

	"github.com/katexochen/garm-reconcile/internal/garm"
)

// Token is what the fake issues to the admin user.
const Token = "garmtest-token"

// State is everything the fake controller stores.
type State struct {
	// Admin is nil until the controller is initialized.
	Admin       *params.NewUserParams
	Controller  params.ControllerInfo
	Endpoints   []*params.ForgeEndpoint
	Credentials []*Credentials
	Templates   []*params.Template
	// Proxies include the passwords garm never returns. The controller
	// only has them if its version is of a release that does.
	Proxies []*params.Proxy
	// Entities include forge instances, which the controller only serves
	// if its version is of a release that has them, like proxies.
	Entities  map[garm.EntityKind][]*Entity
	Pools     []*params.Pool
	ScaleSets []*params.ScaleSet
	Instances []*params.Instance
	// ManageWebhooks is whether the controller is configured to manage
	// webhooks. Without it, garm does not serve the webhook endpoints.
	ManageWebhooks bool
	// FailingWebhookReads is the number of requests for a webhook that
	// fail next, like when garm cannot reach the forge.
	FailingWebhookReads int
	// WebhookReadFailure is the HTTP status with which the forge refuses
	// these requests, like http.StatusUnauthorized for a token it revoked.
	// Zero is for garm not reaching the forge.
	WebhookReadFailure int
	// FailingWebhookInstalls makes requests to install a webhook fail
	// with a server error.
	FailingWebhookInstalls bool
	// MisreportedWebhookInstalls makes the controller answer requests to
	// install a webhook with a server error after installing it, which
	// is what garm v0.2.2 does on Gitea.
	MisreportedWebhookInstalls bool
	// UnreadableWebhooks is the HTTP status with which the forge refuses
	// garm access to webhooks, or zero if it does not: GitHub answers
	// http.StatusNotFound for a classic token without the scope, and
	// http.StatusForbidden for an app or a fine-grained token without the
	// permission.
	UnreadableWebhooks int
	// RateLimitedWebhooks makes the forge refuse garm access to webhooks
	// because the credentials exceeded their rate limit, for which GitHub
	// answers HTTP 403 like for a missing permission.
	RateLimitedWebhooks bool
	// FetchedReleasesURLs lists the URLs for the releases of garm-agent
	// that the controller fetched. Garm v0.2.2 fetches each one it is sent
	// to check it, v0.2.1 none.
	FetchedReleasesURLs []string
	// UnreachableReleasesURL makes that fetch fail.
	UnreachableReleasesURL bool
	// KeepDeletedScaleSets makes the controller keep a scale set it is
	// asked to delete, which is what garm does when GitHub fails to delete
	// its side. Garm v0.2.1 answers with success nevertheless.
	KeepDeletedScaleSets bool
	// Mutations lists the requests that changed the state, as
	// "METHOD /path".
	Mutations []string

	nextID uint
}

// Credentials are credentials including the secret garm never returns.
type Credentials struct {
	params.ForgeCredentials
	PAT params.GithubPAT
	App params.GithubApp
}

// Entity is an entity including the webhook secret garm never returns.
type Entity struct {
	garm.Entity
	WebhookSecret string
	// Webhook is the webhook garm installed in the forge, if any.
	Webhook *params.HookInfo
}

// Server is a fake garm controller.
type Server struct {
	URL string

	mu    sync.Mutex
	state State
}

// NewServer starts a fake controller that is shut down when the test ends.
func NewServer(t *testing.T) *Server {
	t.Helper()
	s := &Server{state: State{Entities: map[garm.EntityKind][]*Entity{}}}
	s.state.Controller.MinimumJobAgeBackoff = 30
	s.state.Controller.GARMAgentReleasesURL = appdefaults.GARMAgentDefaultReleasesURL
	// The fake behaves like this release.
	s.state.Controller.Version = "v0.2.2"
	// Garm ships templates.
	s.state.Templates = []*params.Template{{
		ID: s.state.newID(), Name: "github_linux", OSType: commonparams.Linux,
		ForgeType: params.GithubEndpointType, Owner: params.SystemUser, Data: []byte("#!/bin/sh"),
	}, {
		ID: s.state.newID(), Name: "github_windows", OSType: commonparams.Windows,
		ForgeType: params.GithubEndpointType, Owner: params.SystemUser, Data: []byte("#ps1"),
	}, {
		ID: s.state.newID(), Name: "gitea_linux", OSType: commonparams.Linux,
		ForgeType: params.GiteaEndpointType, Owner: params.SystemUser, Data: []byte("#!/bin/sh"),
	}, {
		ID: s.state.newID(), Name: "gitea_windows", OSType: commonparams.Windows,
		ForgeType: params.GiteaEndpointType, Owner: params.SystemUser, Data: []byte("#ps1"),
	}}
	// It also has an endpoint for github.com.
	s.state.Endpoints = []*params.ForgeEndpoint{{
		Name: "github.com", Description: "The github.com endpoint", EndpointType: params.GithubEndpointType,
		APIBaseURL: "https://api.github.com/", BaseURL: "https://github.com", UploadBaseURL: "https://uploads.github.com/",
	}}

	mux := http.NewServeMux()
	mux.Handle("POST /api/v1/first-run", s.route(public, (*State).firstRun))
	mux.Handle("POST /api/v1/auth/login", s.route(initialized, (*State).login))
	mux.Handle("GET /api/v1/controller", s.route(authenticated, (*State).controllerInfo))
	mux.Handle("PUT /api/v1/controller", s.route(authenticated, (*State).updateController))
	mux.Handle("GET /api/v1/controller-info", s.route(configured, (*State).controllerInfo))
	for _, forge := range []params.EndpointType{params.GithubEndpointType, params.GiteaEndpointType} {
		prefix := "/api/v1/" + string(forge)
		mux.Handle("GET "+prefix+"/endpoints", s.route(configured, listEndpoints(forge)))
		mux.Handle("POST "+prefix+"/endpoints", s.route(configured, createEndpoint(forge)))
		mux.Handle("PUT "+prefix+"/endpoints/{name}", s.route(configured, updateEndpoint(forge)))
		mux.Handle("DELETE "+prefix+"/endpoints/{name}", s.route(configured, deleteEndpoint(forge)))
		mux.Handle("GET "+prefix+"/credentials", s.route(configured, listCredentials(forge)))
		mux.Handle("POST "+prefix+"/credentials", s.route(configured, createCredentials(forge)))
		mux.Handle("PUT "+prefix+"/credentials/{id}", s.route(configured, updateCredentials(forge)))
		mux.Handle("DELETE "+prefix+"/credentials/{id}", s.route(configured, deleteCredentials(forge)))
	}
	mux.Handle("GET /api/v1/templates", s.route(configured, (*State).listTemplates))
	mux.Handle("POST /api/v1/templates", s.route(configured, (*State).createTemplate))
	mux.Handle("GET /api/v1/templates/{id}", s.route(configured, (*State).getTemplate))
	mux.Handle("PUT /api/v1/templates/{id}", s.route(configured, (*State).updateTemplate))
	mux.Handle("DELETE /api/v1/templates/{id}", s.route(configured, (*State).deleteTemplate))
	mux.Handle("GET /api/v1/proxies", s.route(configured, sinceV022((*State).listProxies)))
	mux.Handle("POST /api/v1/proxies", s.route(configured, sinceV022((*State).createProxy)))
	mux.Handle("PUT /api/v1/proxies/{id}", s.route(configured, sinceV022((*State).updateProxy)))
	mux.Handle("DELETE /api/v1/proxies/{id}", s.route(configured, sinceV022((*State).deleteProxy)))
	for kind, collection := range map[garm.EntityKind]string{
		garm.Repository:    "repositories",
		garm.Organization:  "organizations",
		garm.Enterprise:    "enterprises",
		garm.ForgeInstance: "forge-instances",
	} {
		served := func(handle handler) handler { return handle }
		if kind == garm.ForgeInstance {
			served = sinceV022
		}
		prefix := "/api/v1/" + collection
		mux.Handle("GET "+prefix, s.route(configured, served(listEntities(kind))))
		mux.Handle("POST "+prefix, s.route(configured, served(createEntity(kind))))
		mux.Handle("PUT "+prefix+"/{id}", s.route(configured, served(updateEntity(kind))))
		mux.Handle("DELETE "+prefix+"/{id}", s.route(configured, served(deleteEntity(kind))))
		mux.Handle("GET "+prefix+"/{id}/pools", s.route(configured, served(listEntityPools(kind))))
		mux.Handle("POST "+prefix+"/{id}/pools", s.route(configured, served(createEntityPool(kind))))
		mux.Handle(prefix+"/{id}/webhook", s.webhooks(kind, served))
		// Garm has no scale sets for forge instances, which are Gitea's.
		if kind != garm.ForgeInstance {
			mux.Handle("GET "+prefix+"/{id}/scalesets", s.route(configured, listEntityScaleSets(kind)))
			mux.Handle("POST "+prefix+"/{id}/scalesets", s.route(configured, createEntityScaleSet(kind)))
		}
	}
	mux.Handle("GET /api/v1/pools/{id}", s.route(configured, (*State).getPool))
	mux.Handle("PUT /api/v1/pools/{id}", s.route(configured, (*State).updatePool))
	mux.Handle("DELETE /api/v1/pools/{id}", s.route(configured, (*State).deletePool))
	mux.Handle("GET /api/v1/pools/{id}/instances", s.route(configured, (*State).listPoolInstances))
	mux.Handle("GET /api/v1/scalesets/{id}", s.route(configured, (*State).getScaleSet))
	mux.Handle("PUT /api/v1/scalesets/{id}", s.route(configured, (*State).updateScaleSet))
	mux.Handle("DELETE /api/v1/scalesets/{id}", s.route(configured, (*State).deleteScaleSet))
	mux.Handle("GET /api/v1/scalesets/{id}/instances", s.route(configured, (*State).listScaleSetInstances))
	mux.Handle("DELETE /api/v1/instances/{name}", s.route(configured, (*State).deleteInstance))

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	s.URL = srv.URL
	return s
}

// State calls fn with the state of the controller, which fn may inspect and
// modify. Requests are blocked while fn runs.
func (s *Server) State(fn func(*State)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(&s.state)
}

// access is what garm requires of the controller and the caller before it
// serves an endpoint.
type access int

const (
	public access = iota
	// initialized endpoints need an admin user to exist.
	initialized
	// authenticated endpoints need the caller to be logged in.
	authenticated
	// configured endpoints need the controller URLs to be set as well.
	configured
)

type apiError struct {
	status  int
	code    string
	details string
}

func (e *apiError) Error() string { return e.details }

func badRequest(format string, args ...any) error {
	return &apiError{http.StatusBadRequest, "Bad Request", fmt.Sprintf(format, args...)}
}

func conflict(format string, args ...any) error {
	return &apiError{http.StatusConflict, "Conflict", fmt.Sprintf(format, args...)}
}

func notFound() error {
	return &apiError{http.StatusNotFound, apiparams.NotFoundResponse.Error, apiparams.NotFoundResponse.Details}
}

// handler serves a request on the locked state and returns the response
// body.
type handler func(st *State, r *http.Request) (any, error)

func (s *Server) route(level access, handle handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()

		resp, err := s.serve(level, handle, r)
		w.Header().Set("Content-Type", "application/json")
		if err != nil {
			var apiErr *apiError
			if !errors.As(err, &apiErr) {
				apiErr = &apiError{http.StatusBadRequest, "Bad Request", err.Error()}
			}
			w.WriteHeader(apiErr.status)
			resp = apiparams.APIErrorResponse{Error: apiErr.code, Details: apiErr.details}
		}
		_ = json.NewEncoder(w).Encode(resp)
	})
}

func (s *Server) serve(level access, handle handler, r *http.Request) (any, error) {
	st := &s.state
	if level >= initialized && st.Admin == nil {
		e := apiparams.InitializationRequired
		return nil, &apiError{http.StatusConflict, e.Error, e.Details}
	}
	ctrl := st.Controller
	if level >= configured && (ctrl.MetadataURL == "" || ctrl.CallbackURL == "" || ctrl.AgentURL == "") {
		e := apiparams.URLsRequired
		return nil, &apiError{http.StatusConflict, e.Error, e.Details}
	}
	if level >= authenticated && r.Header.Get("Authorization") != "Bearer "+Token {
		return nil, &apiError{http.StatusUnauthorized, "Authentication failed", ""}
	}

	resp, err := handle(st, r)
	if err == nil && r.Method != http.MethodGet && r.URL.Path != "/api/v1/auth/login" {
		st.Mutations = append(st.Mutations, r.Method+" "+r.URL.Path)
	}
	return resp, err
}

func decode[T any](r *http.Request) (T, error) {
	var v T
	if err := json.NewDecoder(r.Body).Decode(&v); err != nil {
		return v, badRequest("invalid request body: %v", err)
	}
	return v, nil
}

// isV022 reports whether the controller is of garm v0.2.2 or newer, which
// behaves differently from v0.2.1 in places. A build that does not tell its
// release behaves like v0.2.1.
func (st *State) isV022() bool {
	version, err := garm.ParseVersion(st.Controller.Version)
	return err == nil && version.Provides(garm.Release{Major: 0, Minor: 2, Patch: 2})
}

func (st *State) newID() uint {
	st.nextID++
	return st.nextID
}

func (st *State) firstRun(r *http.Request) (any, error) {
	if st.Admin != nil {
		return nil, conflict("already initialized")
	}
	admin, err := decode[params.NewUserParams](r)
	if err != nil {
		return nil, err
	}
	if admin.Username == "" || admin.Email == "" || admin.Password == "" {
		return nil, badRequest("missing username, password or email")
	}
	st.Admin = &admin
	return params.User{Username: admin.Username, Email: admin.Email, FullName: admin.FullName}, nil
}

func (st *State) login(r *http.Request) (any, error) {
	login, err := decode[params.PasswordLoginParams](r)
	if err != nil {
		return nil, err
	}
	if login.Username != st.Admin.Username || login.Password != st.Admin.Password {
		return nil, &apiError{http.StatusUnauthorized, apiparams.UnauthorizedResponse.Error, ""}
	}
	return params.JWTResponse{Token: Token}, nil
}

func (st *State) controllerInfo(_ *http.Request) (any, error) {
	return st.Controller, nil
}

func (st *State) updateController(r *http.Request) (any, error) {
	update, err := decode[params.UpdateControllerParams](r)
	if err != nil {
		return nil, err
	}
	if err := update.Validate(); err != nil {
		return nil, badRequest("%v", err)
	}
	// Garm keeps the certificates of a bundle and drops the rest, and the
	// bundle it has if that leaves nothing.
	bundle, err := commonutil.SanitizeCABundle(update.CACertBundle)
	if err != nil {
		return nil, badRequest("failed to sanitize CA bundle: %v", err)
	}
	// Garm v0.2.2 changes nothing if it refuses the URL.
	if releasesURL := update.GARMAgentReleasesURL; releasesURL != nil && *releasesURL != "" && st.isV022() {
		st.FetchedReleasesURLs = append(st.FetchedReleasesURLs, *releasesURL)
		if st.UnreachableReleasesURL {
			return nil, badRequest("failed to fetch garm_agent_releases_url")
		}
	}
	for _, field := range []struct{ dst, src *string }{
		{&st.Controller.MetadataURL, update.MetadataURL},
		{&st.Controller.CallbackURL, update.CallbackURL},
		{&st.Controller.WebhookURL, update.WebhookURL},
		{&st.Controller.AgentURL, update.AgentURL},
	} {
		if field.src != nil {
			*field.dst = *field.src
		}
	}
	if releasesURL := update.GARMAgentReleasesURL; releasesURL != nil {
		st.Controller.GARMAgentReleasesURL = *releasesURL
		if *releasesURL == "" {
			st.Controller.GARMAgentReleasesURL = appdefaults.GARMAgentDefaultReleasesURL
		}
	}
	if len(bundle) > 0 {
		st.Controller.CACertBundle = bundle
	}
	if update.ClearCACertBundle != nil && *update.ClearCACertBundle {
		st.Controller.CACertBundle = nil
	}
	setPointer(&st.Controller.SyncGARMAgentTools, update.SyncGARMAgentTools)
	setPointer(&st.Controller.MinimumJobAgeBackoff, update.MinimumJobAgeBackoff)
	setPointer(&st.Controller.AllowInsecureGARMAgent, update.AllowInsecureGARMAgent)
	if update.GARMAgentVersion != nil {
		// Garm keeps no version for following the newest release.
		version := strings.TrimSpace(*update.GARMAgentVersion)
		if version == params.GARMAgentLatestVersion {
			version = ""
		}
		st.Controller.GARMAgentVersion = version
	}
	return st.Controller, nil
}

func (st *State) findEndpoint(forge params.EndpointType, name string) *params.ForgeEndpoint {
	for _, e := range st.Endpoints {
		if e.EndpointType == forge && strings.EqualFold(e.Name, name) {
			return e
		}
	}
	return nil
}

func listEndpoints(forge params.EndpointType) handler {
	return func(st *State, _ *http.Request) (any, error) {
		endpoints := []params.ForgeEndpoint{}
		for _, e := range st.Endpoints {
			if e.EndpointType == forge {
				endpoints = append(endpoints, *e)
			}
		}
		return endpoints, nil
	}
}

func createEndpoint(forge params.EndpointType) handler {
	return func(st *State, r *http.Request) (any, error) {
		create, err := decode[garm.CreateEndpointParams](r)
		if err != nil {
			return nil, err
		}
		if create.Name == "" || create.APIBaseURL == "" || create.BaseURL == "" {
			return nil, badRequest("missing name or URL")
		}
		if forge == params.GithubEndpointType && create.UploadBaseURL == "" {
			return nil, badRequest("missing upload_base_url")
		}
		// Endpoints of all forges share their names.
		for _, e := range st.Endpoints {
			if strings.EqualFold(e.Name, create.Name) {
				return nil, conflict("%s endpoint already exists", forge)
			}
		}
		if forge == params.GiteaEndpointType && create.ToolsMetadataURL == "" {
			create.ToolsMetadataURL = appdefaults.GiteaRunnerReleasesURL
		}
		endpoint := &params.ForgeEndpoint{
			Name: create.Name, Description: create.Description, EndpointType: forge,
			APIBaseURL: create.APIBaseURL, BaseURL: create.BaseURL, UploadBaseURL: create.UploadBaseURL,
			CACertBundle: create.CACertBundle, ToolsMetadataURL: create.ToolsMetadataURL,
		}
		if forge == params.GiteaEndpointType {
			endpoint.UseInternalToolsMetadata = new(false)
			setPointer(endpoint.UseInternalToolsMetadata, create.UseInternalToolsMetadata)
		}
		st.Endpoints = append(st.Endpoints, endpoint)
		return *endpoint, nil
	}
}

func (st *State) endpointInUse(endpoint *params.ForgeEndpoint) bool {
	return slices.ContainsFunc(st.Credentials, func(c *Credentials) bool {
		return c.ForgeType == endpoint.EndpointType && c.Endpoint.Name == endpoint.Name
	})
}

func updateEndpoint(forge params.EndpointType) handler {
	return func(st *State, r *http.Request) (any, error) {
		endpoint := st.findEndpoint(forge, r.PathValue("name"))
		if endpoint == nil {
			return nil, notFound()
		}
		update, err := decode[garm.UpdateEndpointParams](r)
		if err != nil {
			return nil, err
		}
		changesURL := (update.APIBaseURL != nil && *update.APIBaseURL != endpoint.APIBaseURL) ||
			(update.BaseURL != nil && *update.BaseURL != endpoint.BaseURL) ||
			(update.UploadBaseURL != nil && *update.UploadBaseURL != endpoint.UploadBaseURL)
		if changesURL && st.endpointInUse(endpoint) {
			return nil, badRequest("cannot update endpoint URLs with existing credentials")
		}
		setPointer(&endpoint.Description, update.Description)
		setPointer(&endpoint.APIBaseURL, update.APIBaseURL)
		setPointer(&endpoint.BaseURL, update.BaseURL)
		setPointer(&endpoint.UploadBaseURL, update.UploadBaseURL)
		// Only a GitHub endpoint can go without the URL.
		if update.ToolsMetadataURL != nil && (*update.ToolsMetadataURL != "" || forge == params.GithubEndpointType) {
			endpoint.ToolsMetadataURL = *update.ToolsMetadataURL
		}
		if update.CACertBundle != nil {
			endpoint.CACertBundle = update.CACertBundle
		}
		if forge == params.GiteaEndpointType && update.UseInternalToolsMetadata != nil {
			endpoint.UseInternalToolsMetadata = update.UseInternalToolsMetadata
		}
		return *endpoint, nil
	}
}

func deleteEndpoint(forge params.EndpointType) handler {
	return func(st *State, r *http.Request) (any, error) {
		endpoint := st.findEndpoint(forge, r.PathValue("name"))
		if endpoint == nil {
			return nil, nil
		}
		if st.endpointInUse(endpoint) {
			return nil, badRequest("cannot delete endpoint with associated entities")
		}
		st.Endpoints = slices.DeleteFunc(st.Endpoints, func(e *params.ForgeEndpoint) bool { return e == endpoint })
		return nil, nil
	}
}

func listCredentials(forge params.EndpointType) handler {
	return func(st *State, _ *http.Request) (any, error) {
		creds := []params.ForgeCredentials{}
		for _, c := range st.Credentials {
			if c.ForgeType == forge {
				creds = append(creds, c.ForgeCredentials)
			}
		}
		return creds, nil
	}
}

func (st *State) findCredentials(forge params.EndpointType, name string) *Credentials {
	for _, c := range st.Credentials {
		if c.ForgeType == forge && strings.EqualFold(c.Name, name) {
			return c
		}
	}
	return nil
}

func createCredentials(forge params.EndpointType) handler {
	return func(st *State, r *http.Request) (any, error) {
		create, err := decode[params.CreateGithubCredentialsParams](r)
		if err != nil {
			return nil, err
		}
		if err := create.Validate(); err != nil {
			return nil, badRequest("%v", err)
		}
		if forge == params.GiteaEndpointType && create.AuthType != params.ForgeAuthTypePAT {
			return nil, badRequest("invalid auth_type: %s", create.AuthType)
		}
		endpoint := st.findEndpoint(forge, create.Endpoint)
		if endpoint == nil {
			return nil, notFound()
		}
		if st.findCredentials(forge, create.Name) != nil {
			return nil, conflict("%s credentials already exists", forge)
		}
		creds := &Credentials{
			ForgeCredentials: params.ForgeCredentials{
				ID:          st.newID(),
				Name:        create.Name,
				Description: create.Description,
				AuthType:    create.AuthType,
				ForgeType:   forge,
				Endpoint:    *endpoint,
			},
			PAT: create.PAT,
			App: create.App,
		}
		// Gitea reports no rate limit, garm ignores the reserve for it.
		if forge == params.GithubEndpointType {
			creds.ReserveUsageEnabled = create.ReserveUsageEnabled
			creds.ReserveUsagePercentage = create.ReserveUsagePercentage
		}
		st.Credentials = append(st.Credentials, creds)
		return creds.ForgeCredentials, nil
	}
}

func (st *State) credentialsByID(forge params.EndpointType, r *http.Request) (*Credentials, error) {
	for _, c := range st.Credentials {
		if c.ForgeType == forge && formatID(c.ID) == r.PathValue("id") {
			return c, nil
		}
	}
	return nil, notFound()
}

func updateCredentials(forge params.EndpointType) handler {
	return func(st *State, r *http.Request) (any, error) {
		creds, err := st.credentialsByID(forge, r)
		if err != nil {
			return nil, err
		}
		update, err := decode[params.UpdateGithubCredentialsParams](r)
		if err != nil {
			return nil, err
		}
		if err := update.Validate(); err != nil {
			return nil, badRequest("%v", err)
		}
		if update.PAT != nil && creds.AuthType != params.ForgeAuthTypePAT {
			return nil, badRequest("cannot update PAT credentials for app")
		}
		if update.App != nil && creds.AuthType != params.ForgeAuthTypeApp {
			return nil, badRequest("cannot update app credentials for PAT")
		}
		setPointer(&creds.Name, update.Name)
		setPointer(&creds.Description, update.Description)
		setPointer(&creds.PAT, update.PAT)
		setPointer(&creds.App, update.App)
		if forge == params.GithubEndpointType {
			setPointer(&creds.ReserveUsageEnabled, update.ReserveUsageEnabled)
			setPointer(&creds.ReserveUsagePercentage, update.ReserveUsagePercentage)
		}
		return creds.ForgeCredentials, nil
	}
}

func deleteCredentials(forge params.EndpointType) handler {
	return func(st *State, r *http.Request) (any, error) {
		creds, err := st.credentialsByID(forge, r)
		if err != nil {
			return nil, err
		}
		inUse := func(kind garm.EntityKind) bool {
			return slices.ContainsFunc(st.Entities[kind], func(e *Entity) bool {
				return e.Endpoint.EndpointType == forge && strings.EqualFold(e.CredentialsName, creds.Name)
			})
		}
		if inUse(garm.Repository) || inUse(garm.Organization) || inUse(garm.Enterprise) {
			return nil, badRequest("cannot delete credentials with entities")
		}
		// Garm v0.2.2 does not check for forge instances, its database
		// refuses with an error it does not describe.
		if inUse(garm.ForgeInstance) {
			return nil, &apiError{http.StatusInternalServerError, "Server error", ""}
		}
		st.Credentials = slices.DeleteFunc(st.Credentials, func(c *Credentials) bool { return c == creds })
		return nil, nil
	}
}

// listTemplates leaves out the data of the templates, like garm.
func (st *State) listTemplates(_ *http.Request) (any, error) {
	templates := []params.Template{}
	for _, t := range st.Templates {
		listed := *t
		listed.Data = nil
		templates = append(templates, listed)
	}
	return templates, nil
}

func (st *State) templateByID(id string) *params.Template {
	for _, t := range st.Templates {
		if formatID(t.ID) == id {
			return t
		}
	}
	return nil
}

func formatID(id uint) string {
	return strconv.FormatUint(uint64(id), 10)
}

func (st *State) getTemplate(r *http.Request) (any, error) {
	template := st.templateByID(r.PathValue("id"))
	if template == nil {
		return nil, notFound()
	}
	return *template, nil
}

func (st *State) createTemplate(r *http.Request) (any, error) {
	create, err := decode[params.CreateTemplateParams](r)
	if err != nil {
		return nil, err
	}
	if err := create.Validate(); err != nil {
		return nil, badRequest("invalid create params %q", err)
	}
	if err := st.validateTemplate(create.Data); err != nil {
		return nil, err
	}
	for _, t := range st.Templates {
		if t.Name == create.Name && t.Owner != params.SystemUser {
			return nil, conflict("a template name already exists with the specified name")
		}
	}
	template := &params.Template{
		ID: st.newID(), Name: create.Name, Description: create.Description,
		OSType: create.OSType, ForgeType: create.ForgeType, Data: create.Data, Owner: st.Admin.Username,
	}
	st.Templates = append(st.Templates, template)
	return *template, nil
}

// validateTemplate parses the data of a template, which garm v0.2.1 does
// not.
func (st *State) validateTemplate(data []byte) error {
	if !st.isV022() {
		return nil
	}
	if _, err := texttemplate.New("").Parse(string(data)); err != nil {
		return badRequest("invalid template: %v", err)
	}
	return nil
}

func (st *State) updateTemplate(r *http.Request) (any, error) {
	template := st.templateByID(r.PathValue("id"))
	if template == nil {
		return nil, notFound()
	}
	update, err := decode[params.UpdateTemplateParams](r)
	if err != nil {
		return nil, err
	}
	if len(update.Data) > 0 {
		if err := st.validateTemplate(update.Data); err != nil {
			return nil, err
		}
		template.Data = update.Data
	}
	setPointer(&template.Name, update.Name)
	setPointer(&template.Description, update.Description)
	return *template, nil
}

func (st *State) deleteTemplate(r *http.Request) (any, error) {
	template := st.templateByID(r.PathValue("id"))
	if template == nil {
		return nil, nil
	}
	for _, p := range st.Pools {
		if p.TemplateID == template.ID {
			return nil, badRequest("cannot delete template while in use by pools or scale sets")
		}
	}
	for _, set := range st.ScaleSets {
		if set.TemplateID == template.ID {
			return nil, badRequest("cannot delete template while in use by pools or scale sets")
		}
	}
	st.Templates = slices.DeleteFunc(st.Templates, func(t *params.Template) bool { return t == template })
	return nil, nil
}

// sinceV022 serves an endpoint that garm has since v0.2.2. A controller of
// another version answers like garm does on paths it does not serve.
func sinceV022(handle handler) handler {
	return func(st *State, r *http.Request) (any, error) {
		if !st.isV022() {
			return nil, &apiError{http.StatusNotFound, "Not found", "Resource not found"}
		}
		return handle(st, r)
	}
}

func (st *State) listProxies(_ *http.Request) (any, error) {
	proxies := []params.Proxy{}
	for _, p := range st.Proxies {
		proxies = append(proxies, *p)
	}
	return proxies, nil
}

func (st *State) proxyByID(id string) *params.Proxy {
	for _, p := range st.Proxies {
		if formatID(p.ID) == id {
			return p
		}
	}
	return nil
}

func (st *State) createProxy(r *http.Request) (any, error) {
	create, err := decode[params.CreateProxyParams](r)
	if err != nil {
		return nil, err
	}
	if err := create.Validate(); err != nil {
		return nil, badRequest("failed to validate create params: %v", err)
	}
	for _, p := range st.Proxies {
		if strings.EqualFold(p.Name, create.Name) {
			return nil, conflict("a proxy already exists with the specified name")
		}
	}
	proxy := &params.Proxy{
		ID: st.newID(), Name: create.Name, Description: create.Description,
		HTTPProxy: create.HTTPProxy, HTTPSProxy: create.HTTPSProxy, NoProxy: create.NoProxy,
	}
	// Garm keeps no password without a username.
	if create.Username != "" {
		proxy.Username, proxy.Password = create.Username, create.Password
	}
	st.Proxies = append(st.Proxies, proxy)
	return *proxy, nil
}

// updateProxy applies an update the way garm does, which validates the
// credentials against the ones it has.
func (st *State) updateProxy(r *http.Request) (any, error) {
	proxy := st.proxyByID(r.PathValue("id"))
	if proxy == nil {
		return nil, notFound()
	}
	update, err := decode[params.UpdateProxyParams](r)
	if err != nil {
		return nil, err
	}
	if err := update.Validate(); err != nil {
		return nil, badRequest("failed to validate update params: %v", err)
	}
	updated := *proxy
	setPointer(&updated.Name, update.Name)
	setPointer(&updated.Description, update.Description)
	setPointer(&updated.HTTPProxy, update.HTTPProxy)
	setPointer(&updated.HTTPSProxy, update.HTTPSProxy)
	setPointer(&updated.NoProxy, update.NoProxy)
	setPointer(&updated.Username, update.Username)
	setPointer(&updated.Password, update.Password)
	if updated.HTTPProxy == "" && updated.HTTPSProxy == "" {
		return nil, badRequest("at least one of http_proxy or https_proxy must be set")
	}
	if updated.Username == "" && updated.Password != "" {
		return nil, badRequest("password cannot be set without a username")
	}
	*proxy = updated
	return *proxy, nil
}

func (st *State) deleteProxy(r *http.Request) (any, error) {
	proxy := st.proxyByID(r.PathValue("id"))
	if proxy == nil {
		return nil, nil
	}
	inUse := slices.ContainsFunc(st.Pools, func(p *params.Pool) bool { return p.ProxyID == proxy.ID }) ||
		slices.ContainsFunc(st.ScaleSets, func(set *params.ScaleSet) bool { return set.ProxyID == proxy.ID })
	if inUse {
		return nil, badRequest("cannot delete proxy while in use by pools or scale sets")
	}
	st.Proxies = slices.DeleteFunc(st.Proxies, func(p *params.Proxy) bool { return p == proxy })
	return nil, nil
}

// setProxy gives a pool or scale set the proxy with the given ID, or none
// if that is 0. Without an ID, it keeps the one it has.
func (st *State) setProxy(proxyID *uint, proxyName *string, id *uint) error {
	switch {
	case id == nil:
	case *id == 0:
		*proxyID, *proxyName = 0, ""
	default:
		proxy := st.proxyByID(formatID(*id))
		if proxy == nil {
			return badRequest("proxy with ID %d does not exist", *id)
		}
		*proxyID, *proxyName = proxy.ID, proxy.Name
	}
	return nil
}

// wireEntity converts an entity to the type garm serializes for its kind.
func wireEntity(kind garm.EntityKind, e *Entity) any {
	switch kind {
	case garm.Repository:
		return params.Repository{
			ID: e.ID, Owner: e.Owner, Name: e.Name, CredentialsName: e.CredentialsName,
			PoolBalancerType: e.PoolBalancerType, AgentMode: e.AgentMode, Endpoint: e.Endpoint,
		}
	case garm.Organization:
		return params.Organization{
			ID: e.ID, Name: e.Name, CredentialsName: e.CredentialsName,
			PoolBalancerType: e.PoolBalancerType, AgentMode: e.AgentMode, Endpoint: e.Endpoint,
		}
	case garm.Enterprise:
		return params.Enterprise{
			ID: e.ID, Name: e.Name, CredentialsName: e.CredentialsName,
			PoolBalancerType: e.PoolBalancerType, AgentMode: e.AgentMode, Endpoint: e.Endpoint,
		}
	default:
		return params.ForgeInstance{
			ID: e.ID, CredentialsName: e.CredentialsName,
			PoolBalancerType: e.PoolBalancerType, AgentMode: e.AgentMode, Endpoint: e.Endpoint,
		}
	}
}

func listEntities(kind garm.EntityKind) handler {
	return func(st *State, _ *http.Request) (any, error) {
		entities := []any{}
		for _, e := range st.Entities[kind] {
			entities = append(entities, wireEntity(kind, e))
		}
		return entities, nil
	}
}

func createEntity(kind garm.EntityKind) handler {
	return func(st *State, r *http.Request) (any, error) {
		create, err := decode[garm.CreateEntityParams](r)
		if err != nil {
			return nil, err
		}
		if kind == garm.ForgeInstance {
			return st.createForgeInstance(create)
		}
		if create.Name == "" || (kind == garm.Repository && create.Owner == "") {
			return nil, badRequest("missing name")
		}
		if create.WebhookSecret == "" {
			return nil, badRequest("missing secret")
		}
		forge := create.ForgeType
		if forge == params.AutoEndpointType {
			forge = params.GithubEndpointType
		}
		if forge == params.GiteaEndpointType && kind == garm.Enterprise {
			return nil, badRequest("invalid forge type")
		}
		creds := st.findCredentials(forge, create.CredentialsName)
		if creds == nil {
			return nil, badRequest("credentials %s not defined", create.CredentialsName)
		}
		entity := &Entity{
			Entity: garm.Entity{
				Owner:            create.Owner,
				Name:             create.Name,
				CredentialsName:  creds.Name,
				PoolBalancerType: create.PoolBalancerType,
				AgentMode:        create.AgentMode,
				Endpoint:         creds.Endpoint,
			},
			WebhookSecret: create.WebhookSecret,
		}
		for _, e := range st.Entities[kind] {
			if strings.EqualFold(e.FullName(), entity.FullName()) && e.Endpoint.Name == entity.Endpoint.Name {
				return nil, conflict("%s %s already exists", kind, entity.FullName())
			}
		}
		entity.ID = fmt.Sprintf("%s-%d", kind, st.newID())
		st.Entities[kind] = append(st.Entities[kind], entity)
		return wireEntity(kind, entity), nil
	}
}

// createForgeInstance creates a forge instance, which is identified by its
// endpoint, like garm does.
func (st *State) createForgeInstance(create garm.CreateEntityParams) (any, error) {
	if create.EndpointName == "" || create.CredentialsName == "" || create.WebhookSecret == "" {
		return nil, badRequest("missing endpoint name, credentials name or webhook secret")
	}
	if create.ForgeType != params.GiteaEndpointType {
		return nil, badRequest("forge type %q does not support instance-level pools", create.ForgeType)
	}
	creds := st.findCredentials(params.GiteaEndpointType, create.CredentialsName)
	if creds == nil {
		return nil, badRequest("credentials %s not defined", create.CredentialsName)
	}
	// Unlike elsewhere, garm compares the names with regard to case.
	if creds.Endpoint.Name != create.EndpointName {
		return nil, badRequest("credentials endpoint %q does not match requested endpoint %q", creds.Endpoint.Name, create.EndpointName)
	}
	for _, e := range st.Entities[garm.ForgeInstance] {
		if strings.EqualFold(e.Endpoint.Name, create.EndpointName) {
			return nil, conflict("forge instance for endpoint %s already exists", create.EndpointName)
		}
	}
	instance := &Entity{
		Entity: garm.Entity{
			ID:               fmt.Sprintf("forge-instance-%d", st.newID()),
			CredentialsName:  creds.Name,
			PoolBalancerType: create.PoolBalancerType,
			AgentMode:        create.AgentMode,
			Endpoint:         creds.Endpoint,
		},
		WebhookSecret: create.WebhookSecret,
	}
	st.Entities[garm.ForgeInstance] = append(st.Entities[garm.ForgeInstance], instance)
	return wireEntity(garm.ForgeInstance, instance), nil
}

func (st *State) entityByID(kind garm.EntityKind, r *http.Request) (*Entity, error) {
	for _, e := range st.Entities[kind] {
		if e.ID == r.PathValue("id") {
			return e, nil
		}
	}
	return nil, notFound()
}

func updateEntity(kind garm.EntityKind) handler {
	return func(st *State, r *http.Request) (any, error) {
		entity, err := st.entityByID(kind, r)
		if err != nil {
			return nil, err
		}
		update, err := decode[params.UpdateEntityParams](r)
		if err != nil {
			return nil, err
		}
		if update.CredentialsName != "" {
			creds := st.findCredentials(entity.Endpoint.EndpointType, update.CredentialsName)
			if creds == nil {
				return nil, badRequest("credentials %s not defined", update.CredentialsName)
			}
			if creds.Endpoint.Name != entity.Endpoint.Name {
				return nil, badRequest("endpoint mismatch")
			}
			entity.CredentialsName = creds.Name
		}
		if update.WebhookSecret != "" {
			entity.WebhookSecret = update.WebhookSecret
		}
		if update.PoolBalancerType != "" {
			entity.PoolBalancerType = update.PoolBalancerType
		}
		if update.AgentMode != nil {
			entity.AgentMode = *update.AgentMode
		}
		return wireEntity(kind, entity), nil
	}
}

func (st *State) entityPools(entity *Entity) []*params.Pool {
	var pools []*params.Pool
	for _, p := range st.Pools {
		if entity.ID == p.RepoID || entity.ID == p.OrgID || entity.ID == p.EnterpriseID || entity.ID == p.ForgeInstanceID {
			pools = append(pools, p)
		}
	}
	return pools
}

func deleteEntity(kind garm.EntityKind) handler {
	return func(st *State, r *http.Request) (any, error) {
		entity, err := st.entityByID(kind, r)
		if err != nil {
			return nil, err
		}
		if len(st.entityPools(entity)) > 0 {
			return nil, badRequest("%s has pools defined", kind)
		}
		if len(st.entityScaleSets(entity)) > 0 {
			return nil, badRequest("%s has scale sets defined; delete them first", kind)
		}
		st.Entities[kind] = slices.DeleteFunc(st.Entities[kind], func(e *Entity) bool { return e == entity })
		return nil, nil
	}
}

func listEntityPools(kind garm.EntityKind) handler {
	return func(st *State, r *http.Request) (any, error) {
		entity, err := st.entityByID(kind, r)
		if err != nil {
			return nil, err
		}
		// Like garm, the listing leaves out some settings of the pools.
		pools := []params.Pool{}
		for _, p := range st.entityPools(entity) {
			listed := *p
			listed.ExtraSpecs = nil
			listed.TemplateName = ""
			listed.ProxyName = ""
			pools = append(pools, listed)
		}
		return pools, nil
	}
}

func createEntityPool(kind garm.EntityKind) handler {
	return func(st *State, r *http.Request) (any, error) {
		entity, err := st.entityByID(kind, r)
		if err != nil {
			return nil, err
		}
		create, err := decode[params.CreatePoolParams](r)
		if err != nil {
			return nil, err
		}
		if err := create.Validate(); err != nil {
			return nil, badRequest("failed to validate params: %v", err)
		}
		if create.OSType != commonparams.Linux && create.OSType != commonparams.Windows {
			return nil, badRequest("invalid OS type %s", create.OSType)
		}
		// Garm checks neither when a pool is updated, nor for scale sets.
		switch create.OSArch {
		case commonparams.Amd64, commonparams.Arm64, commonparams.Arm:
		case commonparams.Ppc64le, commonparams.S390x, commonparams.Riscv64:
			if !st.isV022() {
				return nil, badRequest("invalid OS architecture %s", create.OSArch)
			}
		default:
			return nil, badRequest("invalid OS architecture %s", create.OSArch)
		}
		pool := &params.Pool{
			RunnerPrefix:           params.RunnerPrefix{Prefix: create.GetRunnerPrefix()},
			ID:                     fmt.Sprintf("pool-%d", st.newID()),
			ProviderName:           create.ProviderName,
			MaxRunners:             create.MaxRunners,
			MinIdleRunners:         create.MinIdleRunners,
			Image:                  create.Image,
			Flavor:                 create.Flavor,
			OSType:                 create.OSType,
			OSArch:                 create.OSArch,
			Enabled:                create.Enabled,
			EnableShell:            create.EnableShell,
			RunnerBootstrapTimeout: create.RunnerBootstrapTimeout,
			ExtraSpecs:             create.ExtraSpecs,
			GitHubRunnerGroup:      create.GitHubRunnerGroup,
			Priority:               create.Priority,
		}
		for _, tag := range create.Tags {
			pool.Tags = append(pool.Tags, params.Tag{ID: tag, Name: tag})
		}
		// Garm stores its default only for the pools of repositories. For
		// the others, it sets it in the request after it copied that.
		if pool.RunnerBootstrapTimeout == 0 && kind == garm.Repository {
			pool.RunnerBootstrapTimeout = appdefaults.DefaultRunnerBootstrapTimeout
		}
		// Without a template, garm picks the one it ships for the OS.
		for _, t := range st.Templates {
			if create.TemplateID == nil && t.Owner == params.SystemUser && t.OSType == create.OSType && t.ForgeType == entity.Endpoint.EndpointType {
				create.TemplateID = &t.ID
			}
		}
		if create.TemplateID == nil {
			return nil, badRequest("no template ID supplied and no default template can be found")
		}
		template := st.templateByID(formatID(*create.TemplateID))
		if template == nil {
			return nil, badRequest("failed to find suitable template")
		}
		if template.OSType != create.OSType {
			return nil, badRequest("selected template OS type (%s) and OS type (%s) do not match", template.OSType, create.OSType)
		}
		pool.TemplateID, pool.TemplateName = template.ID, template.Name
		if err := st.setProxy(&pool.ProxyID, &pool.ProxyName, create.ProxyID); err != nil {
			return nil, err
		}
		switch kind {
		case garm.Repository:
			pool.RepoID = entity.ID
		case garm.Organization:
			pool.OrgID = entity.ID
		case garm.Enterprise:
			pool.EnterpriseID = entity.ID
		case garm.ForgeInstance:
			pool.ForgeInstanceID = entity.ID
		}
		st.Pools = append(st.Pools, pool)
		return *pool, nil
	}
}

func (st *State) poolByID(r *http.Request) *params.Pool {
	for _, p := range st.Pools {
		if p.ID == r.PathValue("id") {
			return p
		}
	}
	return nil
}

// getPool returns a pool with garm's default in place of a bootstrap
// timeout it did not store, like garm does, unlike its listings.
func (st *State) getPool(r *http.Request) (any, error) {
	pool := st.poolByID(r)
	if pool == nil {
		return nil, notFound()
	}
	got := *pool
	got.RunnerBootstrapTimeout = got.RunnerTimeout()
	return got, nil
}

// updatePool applies an update the way garm does: zero values of fields
// that are not pointers leave the pool unchanged.
func (st *State) updatePool(r *http.Request) (any, error) {
	pool := st.poolByID(r)
	if pool == nil {
		return nil, notFound()
	}
	update, err := decode[params.UpdatePoolParams](r)
	if err != nil {
		return nil, err
	}
	if update.RunnerBootstrapTimeout != nil && *update.RunnerBootstrapTimeout == 0 {
		return nil, badRequest("runner_bootstrap_timeout cannot be 0")
	}

	setString(&pool.Prefix, update.Prefix)
	setString(&pool.Image, update.Image)
	setString(&pool.Flavor, update.Flavor)
	setString((*string)(&pool.OSType), string(update.OSType))
	setString((*string)(&pool.OSArch), string(update.OSArch))
	setPointer(&pool.Enabled, update.Enabled)
	setPointer(&pool.MaxRunners, update.MaxRunners)
	setPointer(&pool.MinIdleRunners, update.MinIdleRunners)
	setPointer(&pool.RunnerBootstrapTimeout, update.RunnerBootstrapTimeout)
	setPointer(&pool.EnableShell, update.EnableShell)
	setPointer(&pool.GitHubRunnerGroup, update.GitHubRunnerGroup)
	setPointer(&pool.Priority, update.Priority)
	if err := st.setProxy(&pool.ProxyID, &pool.ProxyName, update.ProxyID); err != nil {
		return nil, err
	}
	if update.TemplateID != nil {
		template := st.templateByID(formatID(*update.TemplateID))
		if template == nil {
			return nil, badRequest("failed to find template")
		}
		pool.TemplateID, pool.TemplateName = template.ID, template.Name
	}
	if update.ExtraSpecs != nil {
		pool.ExtraSpecs = update.ExtraSpecs
	}
	if len(update.Tags) > 0 {
		pool.Tags = nil
		for _, tag := range update.Tags {
			pool.Tags = append(pool.Tags, params.Tag{ID: tag, Name: tag})
		}
	}
	if pool.MinIdleRunners > pool.MaxRunners {
		return nil, badRequest("min_idle_runners cannot be larger than max_runners")
	}
	return *pool, nil
}

func setString(dst *string, src string) {
	if src != "" {
		*dst = src
	}
}

func setPointer[T any](dst, src *T) {
	if src != nil {
		*dst = *src
	}
}

func (st *State) poolInstances(poolID string) []params.Instance {
	instances := []params.Instance{}
	for _, i := range st.Instances {
		if i.PoolID == poolID {
			instances = append(instances, *i)
		}
	}
	return instances
}

func (st *State) deletePool(r *http.Request) (any, error) {
	pool := st.poolByID(r)
	if pool == nil {
		return nil, nil
	}
	if len(st.poolInstances(pool.ID)) > 0 {
		return nil, badRequest("pool has runners")
	}
	st.Pools = slices.DeleteFunc(st.Pools, func(p *params.Pool) bool { return p == pool })
	return nil, nil
}

func (st *State) listPoolInstances(r *http.Request) (any, error) {
	return st.poolInstances(r.PathValue("id")), nil
}

// deleteInstance removes a runner immediately. Like garm, it refuses for
// instances that are still being set up, and like GitHub for runners that
// execute a job.
func (st *State) deleteInstance(r *http.Request) (any, error) {
	idx := slices.IndexFunc(st.Instances, func(i *params.Instance) bool { return i.Name == r.PathValue("name") })
	if idx < 0 {
		return nil, notFound()
	}
	instance := st.Instances[idx]
	switch instance.Status {
	case commonparams.InstanceRunning, commonparams.InstanceError,
		commonparams.InstancePendingDelete, commonparams.InstancePendingForceDelete:
	default:
		return nil, badRequest("runner must be in one of the following states: running, error, pending_delete, pending_force_delete")
	}
	if instance.RunnerStatus == params.RunnerActive {
		return nil, badRequest("error removing runner from github: runner is executing a job")
	}
	st.Instances = slices.Delete(st.Instances, idx, idx+1)
	return nil, nil
}

func (st *State) entityScaleSets(entity *Entity) []*params.ScaleSet {
	var sets []*params.ScaleSet
	for _, set := range st.ScaleSets {
		if entity.ID == set.RepoID || entity.ID == set.OrgID || entity.ID == set.EnterpriseID {
			sets = append(sets, set)
		}
	}
	return sets
}

// listEntityScaleSets leaves out the extra specs, like garm.
func listEntityScaleSets(kind garm.EntityKind) handler {
	return func(st *State, r *http.Request) (any, error) {
		entity, err := st.entityByID(kind, r)
		if err != nil {
			return nil, err
		}
		sets := []params.ScaleSet{}
		for _, set := range st.entityScaleSets(entity) {
			listed := *set
			listed.ExtraSpecs = nil
			sets = append(sets, listed)
		}
		return sets, nil
	}
}

func createEntityScaleSet(kind garm.EntityKind) handler {
	return func(st *State, r *http.Request) (any, error) {
		entity, err := st.entityByID(kind, r)
		if err != nil {
			return nil, err
		}
		create, err := decode[params.CreateScaleSetParams](r)
		if err != nil {
			return nil, err
		}
		if entity.Endpoint.EndpointType != params.GithubEndpointType {
			return nil, badRequest("scale sets are only supported for github entities")
		}
		if err := create.Validate(); err != nil {
			return nil, badRequest("%v", err)
		}
		for _, set := range st.entityScaleSets(entity) {
			if set.Name == create.Name {
				return nil, conflict("scale set %s already exists", create.Name)
			}
		}
		set := &params.ScaleSet{
			RunnerPrefix:           params.RunnerPrefix{Prefix: create.GetRunnerPrefix()},
			ID:                     st.newID(),
			Name:                   create.Name,
			DisableUpdate:          create.DisableUpdate,
			State:                  params.ScaleSetCreated,
			ProviderName:           create.ProviderName,
			MaxRunners:             create.MaxRunners,
			MinIdleRunners:         create.MinIdleRunners,
			Image:                  create.Image,
			Flavor:                 create.Flavor,
			OSType:                 create.OSType,
			OSArch:                 create.OSArch,
			Enabled:                create.Enabled,
			EnableShell:            create.EnableShell,
			RunnerBootstrapTimeout: create.RunnerBootstrapTimeout,
			ExtraSpecs:             create.ExtraSpecs,
			GitHubRunnerGroup:      create.GitHubRunnerGroup,
		}
		for _, label := range create.Labels {
			set.Tags = append(set.Tags, params.Tag{ID: label, Name: label})
		}
		if set.RunnerBootstrapTimeout == 0 {
			set.RunnerBootstrapTimeout = appdefaults.DefaultRunnerBootstrapTimeout
		}
		if set.GitHubRunnerGroup == "" {
			set.GitHubRunnerGroup = "Default"
		}
		for _, t := range st.Templates {
			if create.TemplateID == nil && t.Owner == params.SystemUser && t.OSType == create.OSType && t.ForgeType == entity.Endpoint.EndpointType {
				create.TemplateID = &t.ID
			}
		}
		if create.TemplateID == nil {
			return nil, badRequest("no template ID supplied and no default template can be found")
		}
		template := st.templateByID(formatID(*create.TemplateID))
		if template == nil {
			return nil, badRequest("failed to find suitable template")
		}
		if template.OSType != create.OSType {
			return nil, badRequest("selected template OS type (%s) and OS type (%s) do not match", template.OSType, create.OSType)
		}
		set.TemplateID, set.TemplateName = template.ID, template.Name
		if err := st.setProxy(&set.ProxyID, &set.ProxyName, create.ProxyID); err != nil {
			return nil, err
		}
		switch kind {
		case garm.Repository:
			set.RepoID = entity.ID
		case garm.Organization:
			set.OrgID = entity.ID
		case garm.Enterprise:
			set.EnterpriseID = entity.ID
		}
		st.ScaleSets = append(st.ScaleSets, set)
		return *set, nil
	}
}

func (st *State) scaleSetByID(r *http.Request) *params.ScaleSet {
	for _, set := range st.ScaleSets {
		if formatID(set.ID) == r.PathValue("id") {
			return set
		}
	}
	return nil
}

func (st *State) getScaleSet(r *http.Request) (any, error) {
	set := st.scaleSetByID(r)
	if set == nil {
		return nil, notFound()
	}
	return *set, nil
}

// updateScaleSet applies an update the way garm does, see updatePool.
func (st *State) updateScaleSet(r *http.Request) (any, error) {
	set := st.scaleSetByID(r)
	if set == nil {
		return nil, notFound()
	}
	update, err := decode[params.UpdateScaleSetParams](r)
	if err != nil {
		return nil, err
	}
	if update.RunnerBootstrapTimeout != nil && *update.RunnerBootstrapTimeout == 0 {
		return nil, badRequest("runner_bootstrap_timeout cannot be 0")
	}

	setString(&set.Prefix, update.Prefix)
	setString(&set.Name, update.Name)
	setString(&set.Image, update.Image)
	setString(&set.Flavor, update.Flavor)
	setString((*string)(&set.OSType), string(update.OSType))
	setString((*string)(&set.OSArch), string(update.OSArch))
	setPointer(&set.DisableUpdate, update.DisableUpdate)
	setPointer(&set.Enabled, update.Enabled)
	setPointer(&set.MaxRunners, update.MaxRunners)
	setPointer(&set.MinIdleRunners, update.MinIdleRunners)
	setPointer(&set.RunnerBootstrapTimeout, update.RunnerBootstrapTimeout)
	setPointer(&set.EnableShell, update.EnableShell)
	setPointer(&set.GitHubRunnerGroup, update.GitHubRunnerGroup)
	if err := st.setProxy(&set.ProxyID, &set.ProxyName, update.ProxyID); err != nil {
		return nil, err
	}
	if update.ExtraSpecs != nil {
		set.ExtraSpecs = update.ExtraSpecs
	}
	if update.TemplateID != nil {
		template := st.templateByID(formatID(*update.TemplateID))
		if template == nil {
			return nil, badRequest("failed to find template")
		}
		set.TemplateID, set.TemplateName = template.ID, template.Name
	}
	if set.MinIdleRunners > set.MaxRunners {
		return nil, badRequest("min_idle_runners cannot be larger than max_runners")
	}
	return *set, nil
}

func (st *State) scaleSetInstances(id uint) []params.Instance {
	instances := []params.Instance{}
	for _, i := range st.Instances {
		if i.ScaleSetID == id && id != 0 {
			instances = append(instances, *i)
		}
	}
	return instances
}

func (st *State) deleteScaleSet(r *http.Request) (any, error) {
	set := st.scaleSetByID(r)
	if set == nil {
		return nil, nil
	}
	if len(st.scaleSetInstances(set.ID)) > 0 {
		return nil, badRequest("scale set has runners")
	}
	if set.Enabled {
		return nil, badRequest("scale set is enabled; disable it first")
	}
	if st.KeepDeletedScaleSets {
		if st.isV022() {
			return nil, &apiError{http.StatusInternalServerError, "Server error", ""}
		}
		return nil, nil
	}
	st.ScaleSets = slices.DeleteFunc(st.ScaleSets, func(s *params.ScaleSet) bool { return s == set })
	return nil, nil
}

func (st *State) listScaleSetInstances(r *http.Request) (any, error) {
	set := st.scaleSetByID(r)
	if set == nil {
		return []params.Instance{}, nil
	}
	return st.scaleSetInstances(set.ID), nil
}

// webhooks serves the webhook of an entity, unless the controller does not
// manage webhooks or the entity is an enterprise, for which garm has none.
// served is how the entities of the kind are served.
func (s *Server) webhooks(kind garm.EntityKind, served func(handler) handler) http.Handler {
	serve := s.route(configured, served(func(st *State, r *http.Request) (any, error) {
		entity, err := st.entityByID(kind, r)
		if err != nil {
			return nil, err
		}
		switch {
		case st.RateLimitedWebhooks:
			return nil, st.forgeError(r, kind, entity, http.StatusForbidden, "API rate limit exceeded for user ID 1. [rate reset in 59m59s]")
		case st.UnreadableWebhooks != 0:
			return nil, st.forgeError(r, kind, entity, st.UnreadableWebhooks, "Resource not accessible by integration []")
		}
		// Garm only recognizes a webhook by the current URLs of the
		// controller.
		own := entity.Webhook != nil && entity.Webhook.URL == st.webhookURL()
		manual := entity.Webhook != nil && entity.Webhook.URL == st.Controller.WebhookURL
		switch r.Method {
		case http.MethodGet:
			if st.FailingWebhookReads > 0 {
				st.FailingWebhookReads--
				return nil, st.forgeError(r, kind, entity, st.WebhookReadFailure, "")
			}
			if !own && !manual {
				return nil, notFound()
			}
		case http.MethodPost:
			install, err := decode[params.InstallWebhookParams](r)
			if err != nil {
				return nil, err
			}
			if entity.Webhook != nil {
				return nil, conflict("a webhook containing the controller ID or hostname of this controller is already installed")
			}
			serverError := &apiError{http.StatusInternalServerError, "Server error", ""}
			if st.FailingWebhookInstalls {
				return nil, serverError
			}
			entity.Webhook = &params.HookInfo{
				ID: int64(st.newID()), URL: st.webhookURL(), Active: true,
				Events: []string{"workflow_job"}, InsecureSSL: install.InsecureSSL,
			}
			if st.MisreportedWebhookInstalls {
				return nil, serverError
			}
		case http.MethodDelete:
			switch {
			case own:
				entity.Webhook = nil
			case manual:
				return nil, badRequest("base hook found (%s) and must be deleted manually", entity.Webhook.URL)
			}
			return nil, nil
		}
		return *entity.Webhook, nil
	}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		managed := s.state.ManageWebhooks && kind != garm.Enterprise
		s.mu.Unlock()
		if !managed {
			// Garm answers paths it has no route for like this.
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(apiparams.APIErrorResponse{Error: "Not found", Details: "Resource not found"})
			return
		}
		serve.ServeHTTP(w, r)
	})
}

// forgeError returns how the controller answers a request for the webhook
// of an entity that the forge refused with status, or that did not reach
// the forge if status is zero. Garm v0.2.2 passes on a 401 and a 403 of the
// forge, with the error of go-github for the 403, which ends with message,
// and garm v0.2.1 fails on them.
func (st *State) forgeError(r *http.Request, kind garm.EntityKind, entity *Entity, status int, message string) error {
	// Garm lists the webhooks of the entity first, whatever the request.
	prefix := "error fetching webhook info: "
	switch {
	case r.Method == http.MethodPost:
		prefix = "error installing webhook: "
	case r.Method == http.MethodDelete:
		prefix = "error uninstalling webhook: "
	case kind == garm.Repository:
		prefix = "error getting webhook info: "
	}
	prefix += "error listing hooks: "
	switch {
	case status == http.StatusNotFound:
		return badRequest("%srepository not found or your PAT does not have access to manage webhooks", prefix)
	case status == http.StatusUnauthorized && st.isV022():
		return &apiError{http.StatusUnauthorized, "Not Authorized", ""}
	case status == http.StatusForbidden && st.isV022():
		hooks := "orgs/" + entity.Name + "/hooks"
		switch kind {
		case garm.Repository:
			hooks = "repos/" + entity.Owner + "/" + entity.Name + "/hooks"
		case garm.ForgeInstance:
			hooks = "admin/hooks"
		}
		return &apiError{http.StatusForbidden, "Forbidden", fmt.Sprintf("%serror fetching hooks: forbidden: GET %s/%s?per_page=100: 403 %s",
			prefix, strings.TrimSuffix(entity.Endpoint.APIBaseURL, "/"), hooks, message)}
	}
	return &apiError{http.StatusInternalServerError, "Server error", ""}
}

// webhookURL returns the URL garm installs its webhooks for.
func (st *State) webhookURL() string {
	return st.Controller.WebhookURL + "/" + st.Controller.ControllerID.String()
}
