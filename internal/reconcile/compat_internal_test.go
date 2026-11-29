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
	"slices"
	"testing"

	"github.com/katexochen/garm-reconcile/internal/config"
)

// TestRequirementsAreOfSupportedReleases fails when a requirement is left
// behind for a release that all supported ones provide.
func TestRequirementsAreOfSupportedReleases(t *testing.T) {
	cfg := &config.Config{GitHub: config.Forge{
		Endpoints: map[string]config.Endpoint{"ghes": {ToolsMetadataURL: "https://ghes.example.com/releases"}},
	}}
	required := requirements(cfg)
	if len(required) == 0 {
		t.Fatal("the state has no requirements")
	}
	for _, req := range required {
		if !slices.Contains(supportedReleases[1:], req.since) {
			t.Errorf("%s requires garm %s, which is not a supported release after %s", req.setting, req.since, supportedReleases[0])
		}
	}
}
