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
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/cloudbase/garm/params"

	"github.com/katexochen/garm-reconcile/internal/config"
	"github.com/katexochen/garm-reconcile/internal/garm"
)

// forges returns the types of forges with what cfg declares for them.
func forges(cfg *config.Config) []*forge {
	return []*forge{
		{typ: params.GithubEndpointType, cfg: cfg.GitHub},
		{typ: params.GiteaEndpointType, cfg: cfg.Gitea},
	}
}

// eachDeclaredEntity calls visit with every entity cfg declares, its kind
// and the path of its declaration, like github.organizations.my-org.
func eachDeclaredEntity(cfg *config.Config, visit func(path string, kind garm.EntityKind, entity config.Entity)) {
	for _, f := range forges(cfg) {
		for _, kind := range f.entityKinds() {
			declared := f.declaredEntities(kind)
			for _, name := range sortedKeys(declared) {
				visit(fmt.Sprintf("%s.%s.%s", f.typ, section(kind), name), kind, declared[name])
			}
		}
	}
}

// section returns the name of the section that declares the entities of a
// kind.
func section(kind garm.EntityKind) string {
	switch kind {
	case garm.Repository:
		return "repositories"
	case garm.Organization:
		return "organizations"
	case garm.Enterprise:
		return "enterprises"
	case garm.ForgeInstance:
		return "forge_instances"
	}
	panic("unknown entity kind " + string(kind))
}

// entityKinds returns the kinds of entities the forge has.
func (f *forge) entityKinds() []garm.EntityKind {
	if f.typ == params.GiteaEndpointType {
		return []garm.EntityKind{garm.Repository, garm.Organization, garm.ForgeInstance}
	}
	return []garm.EntityKind{garm.Repository, garm.Organization, garm.Enterprise}
}

// entityKinds returns the kinds of entities of the forge that are
// reconciled.
func (r *Reconciler) entityKinds(f *forge) []garm.EntityKind {
	return slices.DeleteFunc(f.entityKinds(), func(kind garm.EntityKind) bool {
		return kind == garm.ForgeInstance && !r.managesForgeInstances()
	})
}

// managesForgeInstances reports whether forge instances are reconciled.
// Garm has them since v0.2.2. On a controller that is not known to be of
// that release, they cannot be declared and garm is not asked for them.
func (r *Reconciler) managesForgeInstances() bool {
	return r.release.provides(releaseV022)
}

// poolKind returns the kind of the pools of an entity kind. Forge instances
// are named after their endpoint, which an organization may share.
func (f *forge) poolKind(kind garm.EntityKind) Kind {
	if kind == garm.ForgeInstance {
		return f.kind("forge instance pool")
	}
	return f.kind("pool")
}

// webhookKind returns the kind of the webhook of an entity kind, which is
// a system webhook for forge instances.
func (f *forge) webhookKind(kind garm.EntityKind) Kind {
	if kind == garm.ForgeInstance {
		return f.kind("system webhook")
	}
	return f.kind("webhook")
}

// endpointName returns the name of an endpoint the way garm spells it,
// which is how garm requires it to create a forge instance.
func (r *Reconciler) endpointName(ctx context.Context, f *forge, name string) (string, error) {
	endpoints, err := r.client.ListEndpoints(ctx, f.typ)
	if err != nil {
		return "", fmt.Errorf("listing %s: %w", f.kind("endpoints"), err)
	}
	for _, endpoint := range endpoints {
		if strings.EqualFold(endpoint.Name, name) {
			return endpoint.Name, nil
		}
	}
	return name, nil
}

// declaredEntities returns the entities of a kind that are declared for the
// forge, keyed by their full name.
func (f *forge) declaredEntities(kind garm.EntityKind) map[string]config.Entity {
	switch kind {
	case garm.Repository:
		return f.cfg.Repositories
	case garm.Organization:
		return f.cfg.Organizations
	case garm.Enterprise:
		return f.cfg.Enterprises
	case garm.ForgeInstance:
		return f.cfg.ForgeInstances
	}
	panic("unknown entity kind " + string(kind))
}

// forgeEntities lists the entities of a kind that live on endpoints of the
// forge.
func (r *Reconciler) forgeEntities(ctx context.Context, f *forge, kind garm.EntityKind) ([]garm.Entity, error) {
	entities, err := r.client.ListEntities(ctx, kind)
	if err != nil {
		return nil, fmt.Errorf("listing %s entities: %w", kind, err)
	}
	return slices.DeleteFunc(entities, func(e garm.Entity) bool {
		return e.Endpoint.EndpointType != f.typ
	}), nil
}

// isEntity reports whether have is the entity declared as name. An entity
// is identified by its name and the endpoint it lives on, which is the
// endpoint of its credentials. Garm compares both without regard to case.
// A forge instance is named after its endpoint.
func (f *forge) isEntity(have garm.Entity, name string, want config.Entity) bool {
	endpoint := f.cfg.Credentials[want.CredentialsName].Endpoint
	return strings.EqualFold(name, have.FullName()) && strings.EqualFold(endpoint, have.Endpoint.Name)
}

// declaration returns what is declared for an entity that exists in garm.
func (f *forge) declaration(kind garm.EntityKind, have garm.Entity) (config.Entity, bool) {
	for name, want := range f.declaredEntities(kind) {
		if f.isEntity(have, name, want) {
			return want, true
		}
	}
	return config.Entity{}, false
}

func (r *Reconciler) ensureEntities(ctx context.Context, f *forge) error {
	for _, kind := range r.entityKinds(f) {
		existing, err := r.forgeEntities(ctx, f, kind)
		if err != nil {
			return err
		}
		declared := f.declaredEntities(kind)
		for _, name := range sortedKeys(declared) {
			want := declared[name]
			id, err := r.ensureEntity(ctx, f, kind, name, want, existing)
			if err != nil {
				return err
			}
			if err := r.ensureWebhook(ctx, f, kind, name, id, want); err != nil {
				return err
			}
			if err := r.ensurePools(ctx, f, kind, name, id, want.Pools); err != nil {
				return err
			}
			if err := r.ensureScaleSets(ctx, f, kind, name, id, want.ScaleSets); err != nil {
				return err
			}
		}
	}
	return nil
}

// ensureEntity returns the ID of the entity, which is empty in a dry run
// that would create it.
func (r *Reconciler) ensureEntity(ctx context.Context, f *forge, kind garm.EntityKind, name string, want config.Entity, existing []garm.Entity) (string, error) {
	idx := slices.IndexFunc(existing, func(have garm.Entity) bool { return f.isEntity(have, name, want) })
	if idx < 0 {
		return r.createEntity(ctx, f, kind, name, want)
	}
	return existing[idx].ID, r.updateEntity(ctx, f, kind, name, want, existing[idx])
}

func (r *Reconciler) createEntity(ctx context.Context, f *forge, kind garm.EntityKind, name string, want config.Entity) (string, error) {
	create := garm.CreateEntityParams{
		Name:             name,
		CredentialsName:  want.CredentialsName,
		WebhookSecret:    want.WebhookSecret,
		PoolBalancerType: want.PoolBalancerType,
		ForgeType:        f.typ,
		AgentMode:        want.AgentMode,
	}
	switch kind {
	case garm.Repository:
		create.Owner, create.Name, _ = strings.Cut(name, "/")
	case garm.ForgeInstance:
		create.Name = ""
	}
	// Garm requires a secret, even if no webhook is going to use it.
	if create.WebhookSecret == "" {
		create.WebhookSecret = rand.Text()
	}

	var id string
	err := r.apply(Change{Action: Create, Kind: f.entityKind(kind), Name: name}, func() error {
		if kind == garm.ForgeInstance {
			var err error
			if create.EndpointName, err = r.endpointName(ctx, f, name); err != nil {
				return err
			}
		}
		entity, err := r.client.CreateEntity(ctx, kind, create)
		id = entity.ID
		return err
	})
	return id, err
}

func (r *Reconciler) updateEntity(ctx context.Context, f *forge, kind garm.EntityKind, name string, want config.Entity, have garm.Entity) error {
	update := params.UpdateEntityParams{WebhookSecret: want.WebhookSecret}
	var fields []string
	if !strings.EqualFold(want.CredentialsName, have.CredentialsName) {
		update.CredentialsName = want.CredentialsName
		fields = append(fields, "credentials_name")
	}
	if balancer := poolBalancer(want.PoolBalancerType); balancer != poolBalancer(have.PoolBalancerType) {
		update.PoolBalancerType = balancer
		fields = append(fields, "pool_balancer_type")
	}
	if want.AgentMode != have.AgentMode {
		update.AgentMode = &want.AgentMode
		fields = append(fields, "agent_mode")
	}

	if len(fields) > 0 {
		r.opts.Report(Change{Action: Update, Kind: f.entityKind(kind), Name: name, Fields: fields})
	}
	// Garm does not reveal whether the webhook secret changed, so a
	// declared one is always sent.
	if r.opts.DryRun || (len(fields) == 0 && want.WebhookSecret == "") {
		return nil
	}
	if err := r.client.UpdateEntity(ctx, kind, have.ID, update); err != nil {
		return fmt.Errorf("update %s %s: %w", f.entityKind(kind), name, err)
	}
	return nil
}

func (r *Reconciler) pruneEntities(ctx context.Context, f *forge) error {
	for _, kind := range r.entityKinds(f) {
		existing, err := r.forgeEntities(ctx, f, kind)
		if err != nil {
			return err
		}
		for _, have := range existing {
			if _, declared := f.declaration(kind, have); declared {
				continue
			}
			err := r.apply(Change{Action: Delete, Kind: f.entityKind(kind), Name: have.FullName()}, func() error {
				return r.client.DeleteEntity(ctx, kind, have.ID)
			})
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// poolBalancer returns the balancer garm uses for a type, which is round
// robin when none is set.
func poolBalancer(t params.PoolBalancerType) params.PoolBalancerType {
	if t == params.PoolBalancerTypeNone {
		return params.PoolBalancerTypeRoundRobin
	}
	return t
}

// ensureWebhook installs or removes the webhook of an entity. entityID is
// empty in a dry run that would create the entity.
func (r *Reconciler) ensureWebhook(ctx context.Context, f *forge, kind garm.EntityKind, name, entityID string, want config.Entity) error {
	// installed is whether the forge delivers to this controller, own
	// whether it does so through the webhook garm installs and removes.
	var installed, own bool
	if entityID != "" && !r.releasedWebhooks[entityID] {
		hook, err := r.getWebhook(ctx, kind, entityID)
		switch {
		case err == nil:
			installed, own = true, !isManualWebhook(hook, r.cfg.Controller.WebhookURL)
		case garm.IsNotFound(err):
		case !want.InstallWebhook && (errors.Is(err, garm.ErrNoWebhooks) || garm.IsBadRequest(err) || garm.IsPermissionDenied(err)):
			// Garm cannot manage webhooks at all or not with the
			// credentials of this entity, so none of its own is there.
			return nil
		default:
			return webhookReadError(f, kind, name, want.CredentialsName, err)
		}
	}

	switch {
	case want.InstallWebhook && !installed:
		return r.apply(Change{Action: Create, Kind: f.webhookKind(kind), Name: name}, func() error {
			return r.installWebhook(ctx, kind, entityID)
		})
	case !want.InstallWebhook && own:
		return r.apply(Change{Action: Delete, Kind: f.webhookKind(kind), Name: name}, func() error {
			return r.client.UninstallWebhook(ctx, kind, entityID)
		})
	}
	return nil
}

// installWebhook installs the webhook of an entity. Garm v0.2.2 reports a
// server error after it installed a webhook in Gitea, so the request only
// failed if the webhook is not there afterwards.
func (r *Reconciler) installWebhook(ctx context.Context, kind garm.EntityKind, entityID string) error {
	err := r.client.InstallWebhook(ctx, kind, entityID, params.InstallWebhookParams{})
	if !garm.IsServerError(err) {
		return err
	}
	if _, readErr := r.getWebhook(ctx, kind, entityID); readErr != nil {
		return err
	}
	return nil
}

// isManualWebhook reports whether a webhook was added to the forge by hand.
// Such a webhook delivers to the webhook URL of the controller, while garm
// installs its own for a URL below it, and refuses to remove any other.
func isManualWebhook(hook params.HookInfo, webhookURL string) bool {
	return strings.EqualFold(strings.TrimRight(hook.URL, "/"), strings.TrimRight(webhookURL, "/"))
}

// releaseWebhooks removes the webhooks garm installed while the controller
// had the given webhook URL. Garm finds its webhooks by the current URL, so
// after a change it could neither remove nor replace them. ensureWebhook
// installs them again where they are declared.
func (r *Reconciler) releaseWebhooks(ctx context.Context, webhookURL string) error {
	for _, f := range r.forges {
		for _, kind := range r.entityKinds(f) {
			entities, err := r.forgeEntities(ctx, f, kind)
			if err != nil {
				return err
			}
			for _, entity := range entities {
				hook, err := r.getWebhook(ctx, kind, entity.ID)
				switch {
				case errors.Is(err, garm.ErrNoWebhooks), garm.IsNotFound(err), garm.IsBadRequest(err), garm.IsPermissionDenied(err):
					continue
				case err != nil:
					return webhookReadError(f, kind, entity.FullName(), entity.CredentialsName, err)
				case isManualWebhook(hook, webhookURL):
					continue
				}
				err = r.apply(Change{Action: Delete, Kind: f.webhookKind(kind), Name: entity.FullName()}, func() error {
					return r.client.UninstallWebhook(ctx, kind, entity.ID)
				})
				if err != nil {
					return err
				}
				r.releasedWebhooks[entity.ID] = true
			}
		}
	}
	return nil
}

// getWebhook reads the webhook of an entity from its forge. Garm starts
// using credentials a moment after they were updated, and the forge rejects
// the previous ones if those were revoked, so failures get a few more
// attempts. Garm v0.2.2 passes the rejection on, v0.2.1 fails on it. A rate
// limit of the forge gets none, as it can last an hour.
func (r *Reconciler) getWebhook(ctx context.Context, kind garm.EntityKind, entityID string) (params.HookInfo, error) {
	const attempts = 10
	for attempt := 1; ; attempt++ {
		hook, err := r.client.GetWebhook(ctx, kind, entityID)
		retry := garm.IsServerError(err) || garm.IsForgeUnauthorized(err)
		if !retry || attempt == attempts {
			return hook, err
		}
		select {
		case <-ctx.Done():
			return hook, ctx.Err()
		case <-time.After(r.opts.RetryInterval):
		}
	}
}

// webhookReadError describes a failure to read the webhook of an entity.
// Garm passes on some answers of the forge in the words of its own, which
// would read as if garm refused the request.
func webhookReadError(f *forge, kind garm.EntityKind, name, credentials string, err error) error {
	switch {
	case garm.IsRateLimited(err):
		err = fmt.Errorf("the forge rate-limits the credentials %s: %w", credentials, err)
	case garm.IsForgeUnauthorized(err):
		err = fmt.Errorf("the forge rejects the credentials %s: %w", credentials, err)
	case garm.IsPermissionDenied(err):
		err = fmt.Errorf("the credentials %s lack the permission to manage webhooks: %w", credentials, err)
	}
	return fmt.Errorf("reading the %s of %s: %w", f.webhookKind(kind), name, err)
}
