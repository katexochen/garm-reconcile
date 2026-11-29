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

package garm

import (
	"cmp"
	"errors"
	"fmt"
	"regexp"
	"strconv"
)

// Release is a release of garm.
type Release struct {
	Major, Minor, Patch uint
}

func (r Release) String() string {
	return fmt.Sprintf("v%d.%d.%d", r.Major, r.Minor, r.Patch)
}

// Compare returns a negative number if r is older than other, zero if they
// are the same release and a positive number if r is newer.
func (r Release) Compare(other Release) int {
	return cmp.Or(cmp.Compare(r.Major, other.Major), cmp.Compare(r.Minor, other.Minor), cmp.Compare(r.Patch, other.Patch))
}

// Version is what a build of garm reports as its version.
type Version struct {
	// Release is the release the build is of or, for a build from a
	// commit after a release, the release it is based on.
	Release Release
	// Prerelease is set for builds that precede the release, like
	// v0.2.2-alpha1.
	Prerelease bool
}

// Provides reports whether a build of this version has everything the
// release has. A prerelease does not provide the release it precedes.
func (v Version) Provides(release Release) bool {
	if order := v.Release.Compare(release); order != 0 {
		return order > 0
	}
	return !v.Prerelease
}

var (
	versionPattern = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)(-[0-9A-Za-z.-]+)?$`)
	// describeSuffix is what git describe appends for a build that is
	// not of a tagged commit: the number of commits since the tag and
	// the commit, and a mark for uncommitted changes.
	describeSuffix = regexp.MustCompile(`(-\d+-g[0-9a-f]+)?(-dirty)?$`)
)

// unknownVersion is what garm reports when it was built without a version.
const unknownVersion = "v0.0.0-unknown"

// ParseVersion parses the version garm reports in the controller info,
// which is the output of git describe for the commit it was built from.
func ParseVersion(version string) (Version, error) {
	switch version {
	case "":
		return Version{}, errors.New("garm does not report a version")
	case unknownVersion:
		return Version{}, errors.New("garm was built without a version")
	}
	match := versionPattern.FindStringSubmatch(version)
	if match == nil {
		return Version{}, fmt.Errorf("%q is not a version", version)
	}
	var numbers [3]uint
	for i := range numbers {
		n, err := strconv.ParseUint(match[i+1], 10, 0)
		if err != nil {
			return Version{}, fmt.Errorf("%q is not a version", version)
		}
		numbers[i] = uint(n)
	}
	return Version{
		Release:    Release{Major: numbers[0], Minor: numbers[1], Patch: numbers[2]},
		Prerelease: describeSuffix.ReplaceAllString(match[4], "") != "",
	}, nil
}
