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
	"strings"
	"testing"
)

func TestParseVersion(t *testing.T) {
	for version, want := range map[string]Version{
		"v0.2.2":                     {Release: Release{0, 2, 2}},
		"0.2.2":                      {Release: Release{0, 2, 2}},
		"v1.10.0":                    {Release: Release{1, 10, 0}},
		"v0.2.2-5-gabc1234":          {Release: Release{0, 2, 2}},
		"v0.2.2-dirty":               {Release: Release{0, 2, 2}},
		"v0.2.2-5-gabc1234-dirty":    {Release: Release{0, 2, 2}},
		"v0.2.3-alpha1":              {Release: Release{0, 2, 3}, Prerelease: true},
		"v0.2.3-alpha1-4-g73e23fd3":  {Release: Release{0, 2, 3}, Prerelease: true},
		"v0.2.3-beta.1-dirty":        {Release: Release{0, 2, 3}, Prerelease: true},
		"v0.2.3-rc1-2-gabc123-dirty": {Release: Release{0, 2, 3}, Prerelease: true},
	} {
		got, err := ParseVersion(version)
		if err != nil || got != want {
			t.Errorf("ParseVersion(%q) = %+v, %v, want %+v", version, got, err, want)
		}
	}

	for version, wantErr := range map[string]string{
		"":                             "garm does not report a version",
		"v0.0.0-unknown":               "garm was built without a version",
		"73e23fd3":                     `"73e23fd3" is not a version`,
		"v0.2":                         `"v0.2" is not a version`,
		"v0.2.2+build.1":               `"v0.2.2+build.1" is not a version`,
		"v0.2.2.1":                     `"v0.2.2.1" is not a version`,
		"release-0.2.2":                `"release-0.2.2" is not a version`,
		"v0.2.99999999999999999999999": "is not a version",
	} {
		_, err := ParseVersion(version)
		if err == nil || !strings.Contains(err.Error(), wantErr) {
			t.Errorf("ParseVersion(%q) = %v, want an error with %q", version, err, wantErr)
		}
	}
}

func TestVersionProvides(t *testing.T) {
	release := Release{0, 2, 2}
	for version, want := range map[string]bool{
		"v0.2.2":            true,
		"v0.2.2-5-gabc1234": true,
		"v0.2.3-alpha1":     true,
		"v0.3.0":            true,
		"v1.0.0":            true,
		"v0.2.2-rc1":        false,
		"v0.2.1":            false,
		"v0.2.1-9-gabc1234": false,
		"v0.1.9":            false,
	} {
		parsed, err := ParseVersion(version)
		if err != nil {
			t.Fatal(err)
		}
		if got := parsed.Provides(release); got != want {
			t.Errorf("%s provides %s = %t, want %t", version, release, got, want)
		}
	}
	if got := release.String(); got != "v0.2.2" {
		t.Errorf("String() = %q, want v0.2.2", got)
	}
}
