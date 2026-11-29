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
	"errors"
	"fmt"

	"github.com/katexochen/garm-reconcile/internal/config"
	"github.com/katexochen/garm-reconcile/internal/garm"
)

// supportedReleases are the releases of garm that can be reconciled: the
// latest one and the one before it, oldest first.
var supportedReleases = []garm.Release{
	{Major: 0, Minor: 2, Patch: 1},
	{Major: 0, Minor: 2, Patch: 2},
}

// ErrIncompatible is returned when garm is of a release that is not
// supported or that lacks a declared setting. Trying again does not change
// that.
var ErrIncompatible = errors.New("garm is not compatible with garm-reconcile or the desired state")

// incompatibleError marks an error as ErrIncompatible without adding to its
// message.
type incompatibleError struct{ error }

func (incompatibleError) Is(target error) bool { return target == ErrIncompatible }

// The releases that introduced what the oldest supported release lacks.
// One that becomes the oldest supported release is removed from here,
// along with everything that asks for it.
var releaseV022 = garm.Release{Major: 0, Minor: 2, Patch: 2}

// controllerRelease is what is known about the release of the controller.
type controllerRelease struct {
	// version is what garm reports in the controller info.
	version string
	parsed  garm.Version
	// parseErr is why the version does not tell the release.
	parseErr error
}

// readRelease returns the release of garm that reports the given version,
// or ErrIncompatible if that release is not supported. A release that is
// newer than the supported ones is reconciled like the latest of them, and
// a build that does not tell its release like the oldest.
func readRelease(version string) (controllerRelease, error) {
	release := controllerRelease{version: version}
	release.parsed, release.parseErr = garm.ParseVersion(version)
	oldest, latest := supportedReleases[0], supportedReleases[len(supportedReleases)-1]
	if release.parseErr == nil && !release.parsed.Provides(oldest) {
		return release, incompatibleError{fmt.Errorf("garm %s is not supported, the supported releases are %s and %s", version, oldest, latest)}
	}
	return release, nil
}

// provides reports whether the controller is known to have what the given
// release introduced. A build that does not tell its release is reconciled
// like the oldest supported one: what that release does not know is left
// alone.
func (c controllerRelease) provides(release garm.Release) bool {
	return c.parseErr == nil && c.parsed.Provides(release)
}

// requirement is a declared setting that garm does not have in all
// supported releases.
type requirement struct {
	// setting is the path of the setting in the desired state.
	setting string
	// since is the release that introduced the setting.
	since garm.Release
}

// requirements returns what cfg declares that the oldest supported release
// does not have. Garm ignores settings it does not know, so they would be
// reported as a change by every run. An architecture it does not know has
// no runners to install: garm refuses a pool of one after other changes were
// made, and takes a scale set of one.
//
// A setting that a newer release adds has to be added here, which no test
// can tell.
func requirements(cfg *config.Config) []requirement {
	var required []requirement
	require := func(since garm.Release, format string, args ...any) {
		required = append(required, requirement{setting: fmt.Sprintf(format, args...), since: since})
	}
	if cfg.Controller.AllowInsecureGARMAgent {
		require(releaseV022, "controller.allow_insecure_garm_agent")
	}
	if cfg.Controller.GARMAgentVersion != "" {
		require(releaseV022, "controller.garm_agent_version")
	}
	for _, name := range sortedKeys(cfg.GitHub.Endpoints) {
		if cfg.GitHub.Endpoints[name].ToolsMetadataURL != "" {
			require(releaseV022, "github.endpoints.%s.tools_metadata_url", name)
		}
	}
	for _, name := range sortedKeys(cfg.GitHub.Credentials) {
		creds := cfg.GitHub.Credentials[name]
		if creds.ReserveUsageEnabled {
			require(releaseV022, "github.credentials.%s.reserve_usage_enabled", name)
		}
		if creds.ReserveUsagePercentage != 0 {
			require(releaseV022, "github.credentials.%s.reserve_usage_percentage", name)
		}
	}
	for _, f := range []struct {
		name string
		cfg  config.Forge
	}{{"github", cfg.GitHub}, {"gitea", cfg.Gitea}} {
		for _, entities := range []struct {
			name     string
			declared map[string]config.Entity
		}{
			{"repositories", f.cfg.Repositories},
			{"organizations", f.cfg.Organizations},
			{"enterprises", f.cfg.Enterprises},
		} {
			for _, name := range sortedKeys(entities.declared) {
				entity := entities.declared[name]
				path := fmt.Sprintf("%s.%s.%s", f.name, entities.name, name)
				for _, prefix := range sortedKeys(entity.Pools) {
					if arch := entity.Pools[prefix].OSArch; config.OSArchSinceV022(arch) {
						require(releaseV022, "%s.pools.%s.os_arch %s", path, prefix, arch)
					}
				}
				for _, set := range sortedKeys(entity.ScaleSets) {
					if arch := entity.ScaleSets[set].OSArch; config.OSArchSinceV022(arch) {
						require(releaseV022, "%s.scale_sets.%s.os_arch %s", path, set, arch)
					}
				}
			}
		}
	}
	return required
}

// checkRequirements returns ErrIncompatible for the settings cfg declares
// that the controller is not known to have.
func (c controllerRelease) checkRequirements(cfg *config.Config) error {
	var problems []error
	for _, required := range requirements(cfg) {
		switch {
		case c.parseErr != nil:
			problems = append(problems, fmt.Errorf("%s requires garm %s, but the version of garm could not be determined: %w",
				required.setting, required.since, c.parseErr))
		case !c.provides(required.since):
			problems = append(problems, fmt.Errorf("%s requires garm %s, but garm is %s", required.setting, required.since, c.version))
		}
	}
	if len(problems) == 0 {
		return nil
	}
	return incompatibleError{errors.Join(problems...)}
}
