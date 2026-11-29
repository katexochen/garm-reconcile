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
	"reflect"
	"slices"
	"testing"

	commonparams "github.com/cloudbase/garm-provider-common/params"

	"github.com/katexochen/garm-reconcile/internal/config"
)

// populate sets v and everything in it to a value that is not zero. Maps
// get one entry called "name". Architectures are one that garm added since
// the oldest supported release, as only these require a release.
func populate(v reflect.Value) {
	if v.Type() == reflect.TypeFor[commonparams.OSArch]() {
		v.SetString(string(commonparams.Riscv64))
		return
	}
	switch v.Kind() {
	case reflect.String:
		v.SetString("x")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int64:
		v.SetInt(1)
	case reflect.Uint, reflect.Uint8:
		v.SetUint(1)
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		populate(v.Elem())
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		populate(v.Index(0))
	case reflect.Map:
		elem := reflect.New(v.Type().Elem()).Elem()
		populate(elem)
		v.Set(reflect.MakeMap(v.Type()))
		v.SetMapIndex(reflect.ValueOf("name"), elem)
	case reflect.Struct:
		for i := range v.NumField() {
			populate(v.Field(i))
		}
	default:
		panic("populate does not know " + v.Kind().String())
	}
}

// everything is a desired state that declares every setting there is.
func everything() *config.Config {
	cfg := &config.Config{}
	populate(reflect.ValueOf(cfg).Elem())
	return cfg
}

// RequirementsOfEverything returns the settings that require a release of
// garm, sorted. It is here for the tests outside of the package.
func RequirementsOfEverything() []string {
	var settings []string
	for _, required := range requirements(everything()) {
		settings = append(settings, required.setting)
	}
	slices.Sort(settings)
	return settings
}

// TestRequirementsAreOfSupportedReleases fails when a requirement is left
// behind for a release that all supported ones provide.
func TestRequirementsAreOfSupportedReleases(t *testing.T) {
	required := requirements(everything())
	if len(required) == 0 {
		t.Fatal("the state has no requirements")
	}
	for _, req := range required {
		if !slices.Contains(supportedReleases[1:], req.since) {
			t.Errorf("%s requires garm %s, which is not a supported release after %s", req.setting, req.since, supportedReleases[0])
		}
	}
}
