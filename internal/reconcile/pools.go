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
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/cloudbase/garm/params"
	"github.com/cloudbase/garm/util/appdefaults"

	"github.com/katexochen/garm-reconcile/internal/config"
	"github.com/katexochen/garm-reconcile/internal/garm"
)

// isPool reports whether pool is the one declared under prefix. Garm has no
// names for pools, so they are identified by their runner prefix. The
// provider is part of the identity as it cannot be changed: declaring
// another one leaves the existing pool undeclared and creates a new one.
func isPool(pool params.Pool, prefix string, want params.CreatePoolParams) bool {
	return strings.EqualFold(prefix, pool.GetRunnerPrefix()) && want.ProviderName == pool.ProviderName
}

// ensurePools creates and updates the pools of an entity. entityID is empty
// in a dry run that would create the entity.
func (r *Reconciler) ensurePools(ctx context.Context, f *forge, kind garm.EntityKind, entityName, entityID string, declared map[string]config.Pool) error {
	if len(declared) == 0 {
		return nil
	}
	var existing []params.Pool
	if entityID != "" {
		var err error
		existing, err = r.client.ListEntityPools(ctx, kind, entityID)
		if err != nil {
			return fmt.Errorf("listing the pools of %s %s: %w", kind, entityName, err)
		}
	}

	poolKind := f.poolKind(kind)
	for _, prefix := range sortedKeys(declared) {
		want := declared[prefix].CreatePoolParams
		want.Prefix = prefix
		name := entityName + "/" + prefix
		id, err := f.templateID(declared[prefix].Template, want.OSType)
		if err != nil {
			return fmt.Errorf("%s %s: %w", poolKind, name, err)
		}
		want.TemplateID = &id
		want.ProxyID, err = r.proxyID(declared[prefix].Proxy)
		if err != nil {
			return fmt.Errorf("%s %s: %w", poolKind, name, err)
		}

		var matches []params.Pool
		for _, pool := range existing {
			if isPool(pool, prefix, want) {
				matches = append(matches, pool)
			}
		}
		switch len(matches) {
		case 0:
			err = r.apply(Change{Action: Create, Kind: poolKind, Name: name}, func() error {
				return r.client.CreateEntityPool(ctx, kind, entityID, want)
			})
		case 1:
			err = r.updatePool(ctx, poolKind, name, matches[0].ID, want)
		default:
			err = fmt.Errorf("%s %s: %d pools of provider %s share this runner prefix, which has to be unique",
				poolKind, name, len(matches), want.ProviderName)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// updatePool brings the pool with the given ID to its declared state.
func (r *Reconciler) updatePool(ctx context.Context, poolKind Kind, name, id string, want params.CreatePoolParams) error {
	// Listed pools lack some of their settings.
	have, err := r.client.GetPool(ctx, id)
	if err != nil {
		return fmt.Errorf("reading %s %s: %w", poolKind, name, err)
	}
	fields, err := poolDiff(want, have)
	if err != nil || len(fields) == 0 {
		return err
	}
	return r.apply(Change{Action: Update, Kind: poolKind, Name: name, Fields: fields}, func() error {
		return r.client.UpdatePool(ctx, id, poolUpdate(want, fields))
	})
}

// poolDiff returns the fields in which a pool differs from what is declared
// for it.
func poolDiff(want params.CreatePoolParams, pool params.Pool) ([]string, error) {
	have := poolParams(pool)

	// Without a proxy to compare with, proxies are not managed.
	if want.ProxyID == nil {
		have.ProxyID = nil
	}
	want.RunnerBootstrapTimeout = bootstrapTimeout(want.RunnerBootstrapTimeout)
	want.Tags, have.Tags = tagSet(want.Tags), tagSet(have.Tags)
	want.ExtraSpecs, have.ExtraSpecs = extraSpecs(want.ExtraSpecs), extraSpecs(have.ExtraSpecs)

	return changedFields(want, have)
}

// poolParams returns the settings of a pool in the form they are declared.
func poolParams(pool params.Pool) params.CreatePoolParams {
	have := params.CreatePoolParams{
		RunnerPrefix:           params.RunnerPrefix{Prefix: pool.GetRunnerPrefix()},
		ProviderName:           pool.ProviderName,
		MaxRunners:             pool.MaxRunners,
		MinIdleRunners:         pool.MinIdleRunners,
		Image:                  pool.Image,
		Flavor:                 pool.Flavor,
		OSType:                 pool.OSType,
		OSArch:                 pool.OSArch,
		Enabled:                pool.Enabled,
		RunnerBootstrapTimeout: pool.RunnerBootstrapTimeout,
		ExtraSpecs:             pool.ExtraSpecs,
		EnableShell:            pool.EnableShell,
		GitHubRunnerGroup:      pool.GitHubRunnerGroup,
		Priority:               pool.Priority,
		TemplateID:             &pool.TemplateID,
		ProxyID:                &pool.ProxyID,
	}
	for _, tag := range pool.Tags {
		have.Tags = append(have.Tags, tag.Name)
	}
	return have
}

// poolUpdate returns the request that brings a pool to its declared state.
// fields are the fields in which the pool differs from it.
func poolUpdate(want params.CreatePoolParams, fields []string) params.UpdatePoolParams {
	update := params.UpdatePoolParams{
		RunnerPrefix:      want.RunnerPrefix,
		Tags:              want.Tags,
		Enabled:           &want.Enabled,
		MaxRunners:        &want.MaxRunners,
		MinIdleRunners:    &want.MinIdleRunners,
		Image:             want.Image,
		Flavor:            want.Flavor,
		OSType:            want.OSType,
		OSArch:            want.OSArch,
		EnableShell:       &want.EnableShell,
		GitHubRunnerGroup: &want.GitHubRunnerGroup,
		Priority:          &want.Priority,
		TemplateID:        want.TemplateID,
		// Another proxy marks the runners of the pool as outdated. Garm
		// compares the ID with the one it has, so it can always be sent.
		ProxyID: want.ProxyID,
	}
	timeout := bootstrapTimeout(want.RunnerBootstrapTimeout)
	update.RunnerBootstrapTimeout = &timeout
	// Garm compares extra specs byte by byte and recreates the runners of
	// the pool when they differ, so they are only sent on a real change.
	if slices.Contains(fields, "extra_specs") {
		update.ExtraSpecs = want.ExtraSpecs
		if extraSpecs(want.ExtraSpecs) == nil {
			update.ExtraSpecs = json.RawMessage("{}")
		}
	}
	return update
}

// bootstrapTimeout returns the time in minutes a runner gets to come up,
// which is garm's default when none is declared.
func bootstrapTimeout(declared uint) uint {
	if declared == 0 {
		return appdefaults.DefaultRunnerBootstrapTimeout
	}
	return declared
}

// tagSet returns tags in the form garm compares them: as a set, without
// regard to case. Garm keeps the spelling a tag was first created with, for
// all pools.
func tagSet(tags []string) []string {
	var set []string
	for _, tag := range tags {
		set = append(set, strings.ToLower(tag))
	}
	slices.Sort(set)
	return slices.Compact(set)
}

// extraSpecs returns nil for extra specs that carry no settings.
func extraSpecs(specs json.RawMessage) json.RawMessage {
	switch string(bytes.TrimSpace(specs)) {
	case "", "null", "{}":
		return nil
	}
	return specs
}

// stalePools returns the pools that are not declared.
func (r *Reconciler) stalePools(ctx context.Context, f *forge) ([]runnerSet, error) {
	var stale []runnerSet
	for _, kind := range r.entityKinds(f) {
		entities, err := r.forgeEntities(ctx, f, kind)
		if err != nil {
			return nil, err
		}
		for _, entity := range entities {
			// Without a declaration, all pools of the entity are stale.
			want, _ := f.declaration(kind, entity)
			pools, err := r.client.ListEntityPools(ctx, kind, entity.ID)
			if err != nil {
				return nil, fmt.Errorf("listing the pools of %s %s: %w", kind, entity.FullName(), err)
			}
			for _, pool := range pools {
				prefix := strings.ToLower(pool.GetRunnerPrefix())
				if declared, ok := want.Pools[prefix]; ok && isPool(pool, prefix, declared.CreatePoolParams) {
					continue
				}
				stale = append(stale, runnerSet{
					kind:    f.poolKind(kind),
					name:    entity.FullName() + "/" + pool.GetRunnerPrefix(),
					enabled: pool.Enabled,
					disable: func(ctx context.Context) error {
						disabled := false
						return r.client.UpdatePool(ctx, pool.ID, params.UpdatePoolParams{Enabled: &disabled})
					},
					instances: func(ctx context.Context) ([]params.Instance, error) {
						return r.client.ListPoolInstances(ctx, pool.ID)
					},
					delete: func(ctx context.Context) error { return r.client.DeletePool(ctx, pool.ID) },
				})
			}
		}
	}
	return stale, nil
}
