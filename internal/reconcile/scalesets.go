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
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/cloudbase/garm/params"

	"github.com/katexochen/garm-reconcile/internal/config"
	"github.com/katexochen/garm-reconcile/internal/garm"
)

// defaultRunnerGroup is the runner group garm puts scale sets in that do
// not name one.
const defaultRunnerGroup = "Default"

// ensureScaleSets creates and updates the scale sets of an entity, which
// are identified by their name. entityID is empty in a dry run that would
// create the entity.
func (r *Reconciler) ensureScaleSets(ctx context.Context, f *forge, kind garm.EntityKind, entityName, entityID string, declared map[string]config.ScaleSet) error {
	if len(declared) == 0 {
		return nil
	}
	var existing []params.ScaleSet
	if entityID != "" {
		var err error
		existing, err = r.client.ListEntityScaleSets(ctx, kind, entityID)
		if err != nil {
			return fmt.Errorf("listing the scale sets of %s %s: %w", kind, entityName, err)
		}
	}

	for _, setName := range sortedKeys(declared) {
		want := declared[setName].CreateScaleSetParams
		want.Name = setName
		name := entityName + "/" + setName
		id, err := f.templateID(declared[setName].Template, want.OSType)
		if err != nil {
			return fmt.Errorf("%s %s: %w", f.kind("scale set"), name, err)
		}
		want.TemplateID = &id
		want.ProxyID, err = r.proxyID(declared[setName].Proxy)
		if err != nil {
			return fmt.Errorf("%s %s: %w", f.kind("scale set"), name, err)
		}

		var matches []params.ScaleSet
		for _, set := range existing {
			if set.Name == setName {
				matches = append(matches, set)
			}
		}
		switch len(matches) {
		case 0:
			err = r.apply(Change{Action: Create, Kind: f.kind("scale set"), Name: name}, func() error {
				return r.client.CreateEntityScaleSet(ctx, kind, entityID, want)
			})
		case 1:
			err = r.updateScaleSet(ctx, f, name, matches[0].ID, want)
		default:
			// Garm does not keep names unique, it only intends to per
			// runner group.
			err = fmt.Errorf("%s %s: %d scale sets share this name, which has to be unique", f.kind("scale set"), name, len(matches))
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (r *Reconciler) updateScaleSet(ctx context.Context, f *forge, name string, id uint, want params.CreateScaleSetParams) error {
	// Listed scale sets lack their extra specs.
	have, err := r.client.GetScaleSet(ctx, id)
	if err != nil {
		return fmt.Errorf("reading %s %s: %w", f.kind("scale set"), name, err)
	}
	fields, err := scaleSetDiff(want, have)
	if err != nil || len(fields) == 0 {
		return err
	}
	// Garm cannot change these, and GitHub has no room for a replacement
	// under the same name.
	for _, immutable := range []string{"provider_name", "labels"} {
		if slices.Contains(fields, immutable) {
			return fmt.Errorf("%s %s: %s cannot be changed, declare a scale set with another name instead",
				f.kind("scale set"), name, immutable)
		}
	}
	if slices.Contains(fields, "disable_update") && !r.release.provides(releaseV022) {
		return fmt.Errorf("%s %s: disable_update can only be changed by garm %s or newer, declare a scale set with another name instead",
			f.kind("scale set"), name, releaseV022)
	}
	return r.apply(Change{Action: Update, Kind: f.kind("scale set"), Name: name, Fields: fields}, func() error {
		return r.client.UpdateScaleSet(ctx, id, scaleSetUpdate(want, fields))
	})
}

// scaleSetDiff returns the fields in which a scale set differs from what is
// declared for it.
func scaleSetDiff(want params.CreateScaleSetParams, set params.ScaleSet) ([]string, error) {
	have := scaleSetParams(set)

	// See poolDiff.
	if want.ProxyID == nil {
		have.ProxyID = nil
	}
	want.RunnerBootstrapTimeout = bootstrapTimeout(want.RunnerBootstrapTimeout)
	if want.GitHubRunnerGroup == "" {
		want.GitHubRunnerGroup = defaultRunnerGroup
	}
	want.Prefix = want.GetRunnerPrefix()
	want.Labels, have.Labels = tagSet(want.Labels), tagSet(have.Labels)
	want.ExtraSpecs, have.ExtraSpecs = extraSpecs(want.ExtraSpecs), extraSpecs(have.ExtraSpecs)

	return changedFields(want, have)
}

// scaleSetParams returns the settings of a scale set in the form they are
// declared.
func scaleSetParams(set params.ScaleSet) params.CreateScaleSetParams {
	have := params.CreateScaleSetParams{
		RunnerPrefix:           params.RunnerPrefix{Prefix: set.GetRunnerPrefix()},
		Name:                   set.Name,
		DisableUpdate:          set.DisableUpdate,
		ProviderName:           set.ProviderName,
		MaxRunners:             set.MaxRunners,
		MinIdleRunners:         set.MinIdleRunners,
		Image:                  set.Image,
		Flavor:                 set.Flavor,
		OSType:                 set.OSType,
		OSArch:                 set.OSArch,
		Enabled:                set.Enabled,
		RunnerBootstrapTimeout: set.RunnerBootstrapTimeout,
		ExtraSpecs:             set.ExtraSpecs,
		EnableShell:            set.EnableShell,
		GitHubRunnerGroup:      set.GitHubRunnerGroup,
		TemplateID:             &set.TemplateID,
		ProxyID:                &set.ProxyID,
	}
	for _, tag := range set.Tags {
		have.Labels = append(have.Labels, tag.Name)
	}
	return have
}

// scaleSetUpdate returns the request that brings a scale set to its
// declared state. fields are the fields in which it differs from it.
func scaleSetUpdate(want params.CreateScaleSetParams, fields []string) params.UpdateScaleSetParams {
	runnerGroup := want.GitHubRunnerGroup
	if runnerGroup == "" {
		runnerGroup = defaultRunnerGroup
	}
	update := params.UpdateScaleSetParams{
		RunnerPrefix:      params.RunnerPrefix{Prefix: want.GetRunnerPrefix()},
		DisableUpdate:     &want.DisableUpdate,
		Enabled:           &want.Enabled,
		MaxRunners:        &want.MaxRunners,
		MinIdleRunners:    &want.MinIdleRunners,
		Image:             want.Image,
		Flavor:            want.Flavor,
		OSType:            want.OSType,
		OSArch:            want.OSArch,
		EnableShell:       &want.EnableShell,
		GitHubRunnerGroup: &runnerGroup,
		TemplateID:        want.TemplateID,
		ProxyID:           want.ProxyID,
	}
	timeout := bootstrapTimeout(want.RunnerBootstrapTimeout)
	update.RunnerBootstrapTimeout = &timeout
	// See poolUpdate.
	if slices.Contains(fields, "extra_specs") {
		update.ExtraSpecs = want.ExtraSpecs
		if extraSpecs(want.ExtraSpecs) == nil {
			update.ExtraSpecs = json.RawMessage("{}")
		}
	}
	return update
}

// staleScaleSets returns the scale sets that are not declared.
func (r *Reconciler) staleScaleSets(ctx context.Context, f *forge) ([]runnerSet, error) {
	// Gitea has no scale sets.
	if f.typ != params.GithubEndpointType {
		return nil, nil
	}
	var stale []runnerSet
	for _, kind := range r.entityKinds(f) {
		entities, err := r.forgeEntities(ctx, f, kind)
		if err != nil {
			return nil, err
		}
		for _, entity := range entities {
			// Without a declaration, all scale sets of the entity are
			// stale.
			want, _ := f.declaration(kind, entity)
			sets, err := r.client.ListEntityScaleSets(ctx, kind, entity.ID)
			if err != nil {
				return nil, fmt.Errorf("listing the scale sets of %s %s: %w", kind, entity.FullName(), err)
			}
			for _, set := range sets {
				if _, declared := want.ScaleSets[set.Name]; declared {
					continue
				}
				stale = append(stale, runnerSet{
					kind:    f.kind("scale set"),
					name:    entity.FullName() + "/" + set.Name,
					enabled: set.Enabled,
					disable: func(ctx context.Context) error {
						disabled := false
						return r.client.UpdateScaleSet(ctx, set.ID, params.UpdateScaleSetParams{Enabled: &disabled})
					},
					instances: func(ctx context.Context) ([]params.Instance, error) {
						return r.client.ListScaleSetInstances(ctx, set.ID)
					},
					delete: func(ctx context.Context) error { return r.deleteScaleSet(ctx, set.ID) },
				})
			}
		}
	}
	return stale, nil
}

// deleteScaleSet deletes a scale set and checks that it is gone. Garm
// reports success when it could not delete the scale set from GitHub, in
// which case it keeps it. Garm v0.2.2 reports the error, the check can go
// once older releases are not supported.
func (r *Reconciler) deleteScaleSet(ctx context.Context, id uint) error {
	if err := r.client.DeleteScaleSet(ctx, id); err != nil {
		return err
	}
	_, err := r.client.GetScaleSet(ctx, id)
	switch {
	case garm.IsNotFound(err):
		return nil
	case err != nil:
		return err
	}
	return errors.New("garm did not delete the scale set, its log has the reason")
}
