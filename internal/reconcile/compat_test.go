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

package reconcile_test

import (
	"context"
	"strings"
	"testing"

	"github.com/katexochen/garm-reconcile/internal/garm/garmtest"
)

func TestReleasesThatAreReconciled(t *testing.T) {
	for _, version := range []string{
		"v0.2.1",
		"v0.2.1-12-gabc1234",
		"v0.2.2",
		"v0.2.3-alpha1",
		"v0.3.0",
		// Builds that do not tell their release.
		"",
		"v0.0.0-unknown",
		"73e23fd3",
	} {
		srv := garmtest.NewServer(t)
		srv.State(func(st *garmtest.State) { st.Controller.Version = version })
		cfg := desiredState()
		if changes := (run{srv: srv, cfg: cfg}).ensure(t); len(changes) == 0 {
			t.Errorf("garm %q was not reconciled", version)
		}
		assertEqual(t, "changes of the second run with garm "+version, run{srv: srv, cfg: cfg}.prune(t), nil)
		if _, err := export(t, srv, cfg.Admin); err != nil {
			t.Errorf("Export() from garm %q: %v", version, err)
		}
	}
}

func TestReleaseThatIsNotSupported(t *testing.T) {
	const wantErr = "is not supported, the supported releases are v0.2.1 and v0.2.2"
	for _, version := range []string{"v0.2.0", "v0.2.1-alpha1", "v0.1.5-3-gabc1234", "0.2.0"} {
		cfg := desiredState()
		srv := initialized(t, cfg)
		srv.State(func(st *garmtest.State) { st.Controller.Version = version })

		// What is declared differs from what garm has.
		cfg.Controller.WebhookURL = "http://garm/moved"
		delete(cfg.GitHub.Enterprises, "corp")
		for _, dryRun := range []bool{true, false} {
			rec, changes := run{srv: srv, cfg: cfg, dryRun: dryRun}.reconciler(t)
			err := rec.Ensure(context.Background())
			if err == nil || !strings.Contains(err.Error(), "garm "+version+" "+wantErr) {
				t.Errorf("Ensure() with garm %s = %v, want it to refuse the release", version, err)
			}
			assertEqual(t, "changes", *changes, nil)
		}
		assertEqual(t, "mutations", takeMutations(srv), nil)

		_, err := export(t, srv, cfg.Admin)
		if err == nil || !strings.Contains(err.Error(), wantErr) {
			t.Errorf("Export() from garm %s = %v, want it to refuse the release", version, err)
		}
	}
}

// Garm only tells its version to its admin user, who has to exist for it.
func TestReleaseThatIsNotSupportedOnNewController(t *testing.T) {
	srv := garmtest.NewServer(t)
	srv.State(func(st *garmtest.State) { st.Controller.Version = "v0.2.0" })

	rec, _ := run{srv: srv, cfg: desiredState()}.reconciler(t)
	err := rec.Ensure(context.Background())
	if err == nil || !strings.Contains(err.Error(), "garm v0.2.0 is not supported") {
		t.Errorf("Ensure() = %v, want it to refuse the release", err)
	}
	assertEqual(t, "mutations", takeMutations(srv), []string{"POST /api/v1/first-run"})
}
