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

	"github.com/katexochen/garm-reconcile/internal/garm"
)

// supportedReleases are the releases of garm that can be reconciled: the
// latest one and the one before it, oldest first.
var supportedReleases = []garm.Release{
	{Major: 0, Minor: 2, Patch: 1},
	{Major: 0, Minor: 2, Patch: 2},
}

// ErrIncompatible is returned when garm is of a release that is not
// supported. Trying again does not change that.
var ErrIncompatible = errors.New("garm is not compatible with garm-reconcile")

// incompatibleError marks an error as ErrIncompatible without adding to its
// message.
type incompatibleError struct{ error }

func (incompatibleError) Is(target error) bool { return target == ErrIncompatible }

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
