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
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/katexochen/garm-reconcile/internal/config"
	"github.com/katexochen/garm-reconcile/internal/garm/garmtest"
	"github.com/katexochen/garm-reconcile/internal/reconcile"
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

func withToolsMetadataURL() *config.Config {
	cfg := desiredState()
	cfg.GitHub.Endpoints = map[string]config.Endpoint{
		"ghes": {
			APIBaseURL:       "https://ghes.example.com/api/v3",
			BaseURL:          "https://ghes.example.com",
			UploadBaseURL:    "https://ghes.example.com/api/uploads",
			ToolsMetadataURL: "https://ghes.example.com/releases",
		},
	}
	return cfg
}

func withReserveUsage() *config.Config {
	cfg := desiredState()
	creds := cfg.GitHub.Credentials["main"]
	creds.ReserveUsageEnabled = true
	creds.ReserveUsagePercentage = 20
	cfg.GitHub.Credentials["main"] = creds
	return cfg
}

func withAgentSettings() *config.Config {
	cfg := desiredState()
	cfg.Controller.GARMAgentVersion = "v0.1.1"
	cfg.Controller.AllowInsecureGARMAgent = true
	return cfg
}

// settingsOfV022 are desired states with what garm has since v0.2.2, the
// settings they declare of it, and whether the controller has these.
var settingsOfV022 = []struct {
	cfg      func() *config.Config
	settings []string
	applied  func(*garmtest.State) bool
}{{
	cfg:      withToolsMetadataURL,
	settings: []string{"github.endpoints.ghes.tools_metadata_url"},
	applied: func(st *garmtest.State) bool {
		return st.Endpoints[1].ToolsMetadataURL == "https://ghes.example.com/releases"
	},
}, {
	cfg:      withReserveUsage,
	settings: []string{"github.credentials.main.reserve_usage_enabled", "github.credentials.main.reserve_usage_percentage"},
	applied: func(st *garmtest.State) bool {
		return st.Credentials[0].ReserveUsageEnabled && st.Credentials[0].ReserveUsagePercentage == 20
	},
}, {
	cfg:      withAgentSettings,
	settings: []string{"controller.allow_insecure_garm_agent", "controller.garm_agent_version"},
	applied: func(st *garmtest.State) bool {
		return st.Controller.AllowInsecureGARMAgent && st.Controller.GARMAgentVersion == "v0.1.1"
	},
}}

// releasesWithoutV022 are versions of garm that are not known to be of
// v0.2.2 or later.
var releasesWithoutV022 = []string{"", "v0.0.0-unknown", "73e23fd3", "v0.2.2-rc1", "v0.2.1"}

// A setting that requires a release and is not in settingsOfV022 is not in
// the tests that go through them.
func TestSettingsOfV022AreComplete(t *testing.T) {
	name := regexp.MustCompile(`^(\w+\.\w+)\.[^.]+\.`)
	var tested []string
	for _, tt := range settingsOfV022 {
		for _, setting := range tt.settings {
			tested = append(tested, name.ReplaceAllString(setting, "$1.name."))
		}
	}
	slices.Sort(tested)
	assertEqual(t, "settings that require a release", tested, reconcile.RequirementsOfEverything())
}

func TestSettingOfTheLatestRelease(t *testing.T) {
	for _, version := range []string{"v0.2.2", "v0.2.2-5-gabc1234", "v0.2.3-alpha1", "v0.3.0"} {
		for _, tt := range settingsOfV022 {
			srv := garmtest.NewServer(t)
			srv.State(func(st *garmtest.State) { st.Controller.Version = version })
			cfg := tt.cfg()
			run{srv: srv, cfg: cfg}.ensure(t)
			srv.State(func(st *garmtest.State) {
				assertEqual(t, tt.settings[0]+" applied with garm "+version, tt.applied(st), true)
			})
			assertEqual(t, "changes of the second run with garm "+version, run{srv: srv, cfg: cfg}.prune(t), nil)
		}
	}
}

func TestSettingThatTheReleaseLacks(t *testing.T) {
	for version, problem := range map[string]string{
		"v0.2.1":            "garm is v0.2.1",
		"v0.2.1-3-gabc1234": "garm is v0.2.1-3-gabc1234",
		"v0.2.2-rc1":        "garm is v0.2.2-rc1",
		"":                  "the version of garm could not be determined: garm does not report a version",
		"v0.0.0-unknown":    "the version of garm could not be determined: garm was built without a version",
		"73e23fd3":          `the version of garm could not be determined: "73e23fd3" is not a version`,
	} {
		for _, tt := range settingsOfV022 {
			var wantErrs []string
			for _, setting := range tt.settings {
				wantErrs = append(wantErrs, setting+" requires garm v0.2.2, but "+problem)
			}
			wantErr := strings.Join(wantErrs, "\n")

			cfg := desiredState()
			srv := initialized(t, cfg)
			srv.State(func(st *garmtest.State) { st.Controller.Version = version })

			// The rest of what is declared differs from what garm has too.
			cfg = tt.cfg()
			cfg.Controller.WebhookURL = "http://garm/moved"
			for _, dryRun := range []bool{true, false} {
				rec, changes := run{srv: srv, cfg: cfg, dryRun: dryRun}.reconciler(t)
				err := rec.Ensure(context.Background())
				if err == nil || err.Error() != wantErr {
					t.Errorf("Ensure() with garm %q = %v, want %s", version, err, wantErr)
				}
				assertEqual(t, "changes", *changes, nil)
			}
			assertEqual(t, "mutations", takeMutations(srv), nil)

			// Without the setting, the same controller is reconciled.
			cfg = desiredState()
			cfg.Controller.WebhookURL = "http://garm/moved"
			assertEqual(t, "changes", run{srv: srv, cfg: cfg}.ensure(t), []string{"update controller (webhook_url)"})
		}
	}
}

// A build of garm that is not known to be of the release that introduced a
// setting may have it nevertheless. What was set by hand is left alone then,
// like everything the oldest supported release does not know.
func TestSettingOfUnknownReleaseIsLeftAlone(t *testing.T) {
	const byHand = "https://ghes.example.com/releases"
	for _, version := range releasesWithoutV022 {
		cfg := withToolsMetadataURL()
		srv := initialized(t, cfg)
		srv.State(func(st *garmtest.State) { st.Controller.Version = version })
		endpoint := cfg.GitHub.Endpoints["ghes"]
		endpoint.ToolsMetadataURL = ""
		endpoint.Description = "changed"
		cfg.GitHub.Endpoints["ghes"] = endpoint

		want := []string{"update github endpoint ghes (description)"}
		assertEqual(t, "changes with garm "+version, run{srv: srv, cfg: cfg}.ensure(t), want)
		srv.State(func(st *garmtest.State) {
			assertEqual(t, "tools metadata URL with garm "+version, st.Endpoints[1].ToolsMetadataURL, byHand)
		})

		// The exported state does not declare what plan would refuse.
		exported := exportedState(t, srv, cfg.Admin)
		assertEqual(t, "exported endpoints with garm "+version, exported.GitHub.Endpoints, cfg.GitHub.Endpoints)
		assertEqual(t, "changes with the exported state and garm "+version, run{srv: srv, cfg: exported, dryRun: true}.prune(t), nil)
	}
}

func TestReserveUsageOfUnknownReleaseIsLeftAlone(t *testing.T) {
	for _, version := range releasesWithoutV022 {
		cfg := withReserveUsage()
		srv := initialized(t, cfg)
		srv.State(func(st *garmtest.State) { st.Controller.Version = version })
		cfg = desiredState()
		creds := cfg.GitHub.Credentials["main"]
		creds.Description = "changed"
		cfg.GitHub.Credentials["main"] = creds

		want := []string{"update github credentials main (description)"}
		assertEqual(t, "changes with garm "+version, run{srv: srv, cfg: cfg}.ensure(t), want)
		srv.State(func(st *garmtest.State) {
			assertEqual(t, "reserve with garm "+version, st.Credentials[0].ReserveUsageEnabled, true)
			assertEqual(t, "reserved percentage with garm "+version, st.Credentials[0].ReserveUsagePercentage, 20)
		})

		exported := exportedState(t, srv, cfg.Admin)
		creds.PAT = exported.GitHub.Credentials["main"].PAT
		assertEqual(t, "exported credentials with garm "+version, exported.GitHub.Credentials["main"], creds)
		assertEqual(t, "changes with the exported state and garm "+version, run{srv: srv, cfg: exported, dryRun: true}.prune(t), nil)
	}
}

func TestAgentSettingsOfUnknownReleaseAreLeftAlone(t *testing.T) {
	for _, version := range releasesWithoutV022 {
		srv := initialized(t, withAgentSettings())
		srv.State(func(st *garmtest.State) { st.Controller.Version = version })
		cfg := desiredState()
		cfg.Controller.WebhookURL = "http://garm/moved"

		want := []string{"update controller (webhook_url)"}
		assertEqual(t, "changes with garm "+version, run{srv: srv, cfg: cfg}.ensure(t), want)
		srv.State(func(st *garmtest.State) {
			assertEqual(t, "agent version with garm "+version, st.Controller.GARMAgentVersion, "v0.1.1")
			assertEqual(t, "insecure agent with garm "+version, st.Controller.AllowInsecureGARMAgent, true)
		})

		exported := exportedState(t, srv, cfg.Admin)
		assertEqual(t, "exported agent version with garm "+version, exported.Controller.GARMAgentVersion, "")
		assertEqual(t, "exported insecure agent with garm "+version, exported.Controller.AllowInsecureGARMAgent, false)
		assertEqual(t, "changes with the exported state and garm "+version, run{srv: srv, cfg: exported, dryRun: true}.prune(t), nil)
	}
}
