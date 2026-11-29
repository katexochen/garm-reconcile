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

// Package reconcile brings a garm controller to its desired state.
//
// Reconciling has two phases. Ensure creates and updates what is declared,
// after which garm serves the desired state. Prune then removes what is not
// declared, which can take as long as the jobs that still run on the runners
// of removed pools and scale sets.
package reconcile

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	commonutil "github.com/cloudbase/garm-provider-common/util"
	"github.com/cloudbase/garm/params"
	"github.com/cloudbase/garm/util/appdefaults"

	"github.com/katexochen/garm-reconcile/internal/config"
	"github.com/katexochen/garm-reconcile/internal/garm"
)

// defaultJobAgeBackoff is the time in seconds a new controller makes jobs
// wait for a runner of their own.
const defaultJobAgeBackoff = 30

// ErrNotInitialized is returned by a dry run against a controller that
// lacks its admin user or URLs. Garm does not allow inspecting such a
// controller, so everything declared is going to be created.
var ErrNotInitialized = errors.New("garm is not initialized")

// ErrLoginRejected is returned when garm has an admin user already and
// does not accept the declared one. Trying again does not change that.
var ErrLoginRejected = errors.New("garm has an admin user with another name or password")

// Action is what reconciling does to a resource.
type Action string

const (
	Create Action = "create"
	Update Action = "update"
	Delete Action = "delete"
)

// Change is a difference between garm and the desired state.
type Change struct {
	Action Action
	Kind   Kind
	Name   string
	// Fields names the differing fields of an Update.
	Fields []string
}

func (c Change) String() string {
	s := fmt.Sprintf("%s %s", c.Action, c.Kind)
	if c.Name != "" {
		s += " " + c.Name
	}
	if len(c.Fields) > 0 {
		s += " (" + strings.Join(c.Fields, ", ") + ")"
	}
	return s
}

// Kind is the kind of resource a change affects. Kinds that exist per forge
// are prefixed with it, like "github credentials".
type Kind string

const (
	KindAdmin      Kind = "admin user"
	KindController Kind = "controller"
	KindProxy      Kind = "proxy"
)

// forge is a type of forge together with what is declared for it.
type forge struct {
	typ params.EndpointType
	cfg config.Forge

	// Ensure records what pools and scale sets need to refer to
	// templates: the IDs of the declared ones by name, and the templates
	// garm ships.
	templateIDs      map[string]uint
	shippedTemplates []params.Template
}

func (f *forge) kind(resource string) Kind {
	return Kind(string(f.typ) + " " + resource)
}

func (f *forge) entityKind(kind garm.EntityKind) Kind {
	return f.kind(string(kind))
}

// Options configure a Reconciler.
type Options struct {
	// DryRun reports changes without applying them.
	DryRun bool
	// Report is called with every change before it is applied. Pools and
	// scale sets to delete are reported when Prune starts to drain them.
	Report func(Change)
	// Progress is called with what Prune is waiting for, whenever that
	// changes.
	Progress func(string)
	// Notice is called with what Prune keeps although it is not declared,
	// which is not a change.
	Notice func(string)
	// PollInterval is the time between checks on the runners of a pool
	// that is being removed. It defaults to 5 seconds.
	PollInterval time.Duration
	// RetryInterval is the time between attempts to read a webhook from a
	// forge that garm fails to reach. It defaults to 1 second.
	RetryInterval time.Duration
}

// Reconciler brings one garm controller to a desired state.
type Reconciler struct {
	client *garm.Client
	cfg    *config.Config
	forges []*forge
	opts   Options

	// release is the release of the controller, which is known once the
	// controller info was read.
	release controllerRelease

	// proxyIDs holds the IDs of the declared proxies by name, which
	// Ensure records for pools and scale sets to refer to them.
	proxyIDs map[string]uint

	// releasedWebhooks holds the IDs of the entities whose webhook was
	// removed because the webhook URL of the controller changes.
	releasedWebhooks map[string]bool
}

// New returns a Reconciler that brings the controller behind client to the
// state declared in cfg.
func New(client *garm.Client, cfg *config.Config, opts Options) *Reconciler {
	if opts.Report == nil {
		opts.Report = func(Change) {}
	}
	if opts.Progress == nil {
		opts.Progress = func(string) {}
	}
	if opts.Notice == nil {
		opts.Notice = func(string) {}
	}
	if opts.PollInterval == 0 {
		opts.PollInterval = 5 * time.Second
	}
	if opts.RetryInterval == 0 {
		opts.RetryInterval = time.Second
	}
	return &Reconciler{client: client, cfg: cfg, forges: forges(cfg), opts: opts, releasedWebhooks: map[string]bool{}}
}

// Ensure creates and updates resources until garm has everything that is
// declared. It initializes the controller if needed and never deletes
// anything. A release of garm that is not supported or lacks a declared
// setting is refused before anything but the admin user is created.
func (r *Reconciler) Ensure(ctx context.Context) error {
	if err := r.authenticate(ctx); err != nil {
		return err
	}
	// Garm only tells its version once the admin user is logged in.
	info, err := r.client.ControllerInfo(ctx)
	if err != nil {
		return fmt.Errorf("reading the controller settings: %w", err)
	}
	if r.release, err = readRelease(info.Version); err != nil {
		return err
	}
	if err := r.release.checkRequirements(r.cfg); err != nil {
		return err
	}
	if err := r.ensureController(ctx, info); err != nil {
		return err
	}
	if err := r.ensureProxies(ctx); err != nil {
		return err
	}
	for _, f := range r.forges {
		if err := r.ensureEndpoints(ctx, f); err != nil {
			return err
		}
		if err := r.ensureCredentials(ctx, f); err != nil {
			return err
		}
		if err := r.ensureTemplates(ctx, f); err != nil {
			return err
		}
		if err := r.ensureEntities(ctx, f); err != nil {
			return err
		}
	}
	return nil
}

// Prune deletes the resources that are not declared. It must be called after
// Ensure.
//
// Pools and scale sets are disabled first, so that they take no new jobs.
// Their idle runners are removed, and Prune blocks until the remaining
// runners finished their jobs before it deletes them.
func (r *Reconciler) Prune(ctx context.Context) error {
	if err := r.pruneRunners(ctx); err != nil {
		return err
	}
	for _, f := range r.forges {
		if err := r.pruneEntities(ctx, f); err != nil {
			return err
		}
		if err := r.pruneTemplates(ctx, f); err != nil {
			return err
		}
		if err := r.pruneCredentials(ctx, f); err != nil {
			return err
		}
		if err := r.pruneEndpoints(ctx, f); err != nil {
			return err
		}
	}
	return r.pruneProxies(ctx)
}

// apply reports a change and carries it out, unless this is a dry run.
func (r *Reconciler) apply(change Change, do func() error) error {
	r.opts.Report(change)
	if r.opts.DryRun {
		return nil
	}
	if err := do(); err != nil {
		return fmt.Errorf("%s: %w", change, err)
	}
	return nil
}

func (r *Reconciler) authenticate(ctx context.Context) error {
	admin := r.cfg.Admin
	err := r.client.Login(ctx, admin.Username, admin.Password)
	if err == nil {
		return nil
	}
	if !garm.IsNotInitialized(err) {
		return loginError(admin.Username, err)
	}

	err = r.apply(Change{Action: Create, Kind: KindAdmin, Name: admin.Username}, func() error {
		return r.client.FirstRun(ctx, params.NewUserParams{
			Username: admin.Username,
			Email:    admin.Email,
			FullName: admin.FullName,
			Password: admin.Password,
		})
	})
	if err != nil {
		return err
	}
	if r.opts.DryRun {
		return ErrNotInitialized
	}
	if err := r.client.Login(ctx, admin.Username, admin.Password); err != nil {
		return loginError(admin.Username, err)
	}
	return nil
}

func loginError(username string, err error) error {
	if garm.IsUnauthorized(err) {
		err = ErrLoginRejected
	}
	return fmt.Errorf("logging in as %s: %w", username, err)
}

// ensureController updates the settings of the controller, of which info
// is what garm has.
func (r *Reconciler) ensureController(ctx context.Context, info params.ControllerInfo) error {
	want := r.cfg.Controller
	backoff := uint(defaultJobAgeBackoff)
	if want.MinimumJobAgeBackoff != nil {
		backoff = *want.MinimumJobAgeBackoff
	}
	update := params.UpdateControllerParams{
		MetadataURL:          &want.MetadataURL,
		CallbackURL:          &want.CallbackURL,
		AgentURL:             &want.AgentURL,
		WebhookURL:           &want.WebhookURL,
		MinimumJobAgeBackoff: &backoff,
		SyncGARMAgentTools:   &want.EnableAgentToolsSync,
	}
	var fields []string
	// Garm v0.2.2 fetches every URL for the releases of garm-agent it is
	// sent, even the one it has, and refuses the whole update if that
	// fails. So the URL is only sent when it changes. Garm's default is
	// sent as no URL, which garm does not fetch. Another URL is sent on
	// its own and first, as webhooks are removed for the rest of an
	// update that then has to succeed.
	if releasesURL := agentReleasesURL(want.GARMAgentReleasesURL); releasesURL != info.GARMAgentReleasesURL {
		if releasesURL == appdefaults.GARMAgentDefaultReleasesURL {
			update.GARMAgentReleasesURL = new("")
			fields = append(fields, "garm_agent_releases_url")
		} else {
			err := r.apply(Change{Action: Update, Kind: KindController, Fields: []string{"garm_agent_releases_url"}}, func() error {
				return r.client.UpdateController(ctx, params.UpdateControllerParams{GARMAgentReleasesURL: &releasesURL})
			})
			if err != nil {
				return err
			}
		}
	}
	if want.AgentURL != info.AgentURL {
		fields = append(fields, "agent_url")
	}
	if caBundle([]byte(want.CACertBundle)) != caBundle(info.CACertBundle) {
		if want.CACertBundle == "" {
			update.ClearCACertBundle = new(true)
		} else {
			update.CACertBundle = []byte(want.CACertBundle)
		}
		fields = append(fields, "ca_cert_bundle")
	}
	if want.CallbackURL != info.CallbackURL {
		fields = append(fields, "callback_url")
	}
	if want.EnableAgentToolsSync != info.SyncGARMAgentTools {
		fields = append(fields, "enable_agent_tools_sync")
	}
	if want.MetadataURL != info.MetadataURL {
		fields = append(fields, "metadata_url")
	}
	if backoff != info.MinimumJobAgeBackoff {
		fields = append(fields, "minimum_job_age_backoff")
	}
	if want.WebhookURL != info.WebhookURL {
		fields = append(fields, "webhook_url")
	}
	if r.managesAgentSettings() {
		version := agentVersion(want.GARMAgentVersion)
		update.GARMAgentVersion = &version
		update.AllowInsecureGARMAgent = &want.AllowInsecureGARMAgent
		if version != info.GARMAgentVersion {
			fields = append(fields, "garm_agent_version")
		}
		if want.AllowInsecureGARMAgent != info.AllowInsecureGARMAgent {
			fields = append(fields, "allow_insecure_garm_agent")
		}
	}
	slices.Sort(fields)
	if len(fields) == 0 {
		return nil
	}
	if info.WebhookURL != "" && want.WebhookURL != info.WebhookURL {
		if err := r.releaseWebhooks(ctx, info.WebhookURL); err != nil {
			return err
		}
	}
	err := r.apply(Change{Action: Update, Kind: KindController, Fields: fields}, func() error {
		return r.client.UpdateController(ctx, update)
	})
	if err != nil {
		return err
	}
	// Garm serves nothing but the controller settings without these URLs.
	if r.opts.DryRun && (info.MetadataURL == "" || info.CallbackURL == "" || info.AgentURL == "") {
		return ErrNotInitialized
	}
	return nil
}

// managesAgentSettings reports whether the settings of the controller that
// garm has for its agent since v0.2.2 are reconciled. On a controller that
// is not known to be of that release, they cannot be declared and are left
// as they are.
func (r *Reconciler) managesAgentSettings() bool {
	return r.release.provides(releaseV022)
}

// caBundle returns a CA bundle the way garm stores the one of the
// controller: its certificates, each of them once, without what is around
// them. A bundle that garm would not store is returned as it is, so that
// it differs from every bundle that can be declared, and from none.
func caBundle(bundle []byte) string {
	if sanitized, err := commonutil.SanitizeCABundle(bundle); err == nil && len(sanitized) > 0 {
		return string(sanitized)
	}
	return string(bundle)
}

// agentReleasesURL returns where garm looks for the releases of garm-agent,
// which is its default when no URL is declared.
func agentReleasesURL(declared string) string {
	if declared == "" {
		return appdefaults.GARMAgentDefaultReleasesURL
	}
	return declared
}

// agentVersion returns a declared version of garm-agent the way garm
// reports it, which is empty for following the newest release.
func agentVersion(declared string) string {
	version := strings.TrimSpace(declared)
	if version == params.GARMAgentLatestVersion {
		return ""
	}
	return version
}

func sortedKeys[V any](m map[string]V) []string {
	return slices.Sorted(maps.Keys(m))
}

// declares reports whether a section declares name. Garm compares names
// without regard to case.
func declares[V any](section map[string]V, name string) bool {
	for declared := range section {
		if strings.EqualFold(declared, name) {
			return true
		}
	}
	return false
}
