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
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/cloudbase/garm/params"

	"github.com/katexochen/garm-reconcile/internal/config"
	"github.com/katexochen/garm-reconcile/internal/garm"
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

func withArchitectures() *config.Config {
	cfg := desiredState()
	repo := cfg.GitHub.Repositories["owner/repo"]
	mainframe := pool()
	mainframe.OSArch = "s390x"
	repo.Pools = map[string]config.Pool{"mainframe": mainframe}
	cfg.GitHub.Repositories["owner/repo"] = repo

	org := cfg.GitHub.Organizations["my-org"]
	riscv := pool()
	riscv.OSArch = "riscv64"
	org.Pools["riscv"] = riscv
	power := scaleSet()
	power.OSArch = "ppc64le"
	org.ScaleSets = map[string]config.ScaleSet{"power": power}
	cfg.GitHub.Organizations["my-org"] = org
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
}, {
	cfg: withArchitectures,
	settings: []string{
		"github.repositories.owner/repo.pools.mainframe.os_arch s390x",
		"github.organizations.my-org.pools.riscv.os_arch riscv64",
		"github.organizations.my-org.scale_sets.power.os_arch ppc64le",
	},
	applied: func(st *garmtest.State) bool {
		archs := map[string]string{}
		for _, pool := range st.Pools {
			archs[pool.Prefix] = string(pool.OSArch)
		}
		for _, set := range st.ScaleSets {
			archs[set.Name] = string(set.OSArch)
		}
		return archs["mainframe"] == "s390x" && archs["riscv"] == "riscv64" && archs["power"] == "ppc64le"
	},
}, {
	cfg:      withForgeInstance,
	settings: []string{"gitea.forge_instances.local"},
	applied: func(st *garmtest.State) bool {
		instances := st.Entities[garm.ForgeInstance]
		return len(instances) == 1 && slices.ContainsFunc(st.Pools, func(p *params.Pool) bool { return p.ForgeInstanceID == instances[0].ID })
	},
}, {
	cfg:      withProxy,
	settings: []string{"proxies.egress", "github.organizations.my-org.pools.coco.proxy", "github.organizations.my-org.scale_sets.coco-set.proxy"},
	applied: func(st *garmtest.State) bool {
		return len(st.Proxies) == 1 && st.Proxies[0].Name == "egress" &&
			st.Pools[0].ProxyID == st.Proxies[0].ID && st.ScaleSets[0].ProxyID == st.Proxies[0].ID
	},
}}

// releasesWithoutV022 are versions of garm that are not known to be of
// v0.2.2 or later.
var releasesWithoutV022 = []string{"", "v0.0.0-unknown", "73e23fd3", "v0.2.2-rc1", "v0.2.1"}

// whyNotV022 tells for versions of garm why a setting of v0.2.2 is refused.
var whyNotV022 = map[string]string{
	"v0.2.1":            "garm is v0.2.1",
	"v0.2.1-3-gabc1234": "garm is v0.2.1-3-gabc1234",
	"v0.2.2-rc1":        "garm is v0.2.2-rc1",
	"":                  "the version of garm could not be determined: garm does not report a version",
	"v0.0.0-unknown":    "the version of garm could not be determined: garm was built without a version",
	"73e23fd3":          `the version of garm could not be determined: "73e23fd3" is not a version`,
}

// settingKinds returns settings without the names in their paths, sorted
// and each once. Pools and scale sets require a release alike for every
// entity, and an architecture does whichever of the new ones it is.
func settingKinds(settings []string) []string {
	entity := regexp.MustCompile(`^\w+\.(repositories|organizations|enterprises|forge_instances)\.[^.]+\.`)
	name := regexp.MustCompile(`\b(proxies|endpoints|credentials|forge_instances|pools|scale_sets)\.[^.]+`)
	arch := regexp.MustCompile(`\.os_arch .*$`)
	var kinds []string
	for _, setting := range settings {
		setting = entity.ReplaceAllString(setting, "<entity>.")
		setting = name.ReplaceAllString(setting, "$1.<name>")
		kinds = append(kinds, arch.ReplaceAllString(setting, ".os_arch"))
	}
	slices.Sort(kinds)
	return slices.Compact(kinds)
}

// requirementsOfEverything are the settings that require a release in a
// desired state that declares everything, with every name being "name".
var requirementsOfEverything = []string{
	"controller.allow_insecure_garm_agent",
	"controller.garm_agent_version",
	"gitea.forge_instances.name",
	"gitea.forge_instances.name.pools.name.os_arch riscv64",
	"gitea.forge_instances.name.pools.name.proxy",
	"gitea.forge_instances.name.scale_sets.name.os_arch riscv64",
	"gitea.forge_instances.name.scale_sets.name.proxy",
	"gitea.organizations.name.pools.name.os_arch riscv64",
	"gitea.organizations.name.pools.name.proxy",
	"gitea.organizations.name.scale_sets.name.os_arch riscv64",
	"gitea.organizations.name.scale_sets.name.proxy",
	"gitea.repositories.name.pools.name.os_arch riscv64",
	"gitea.repositories.name.pools.name.proxy",
	"gitea.repositories.name.scale_sets.name.os_arch riscv64",
	"gitea.repositories.name.scale_sets.name.proxy",
	"github.credentials.name.reserve_usage_enabled",
	"github.credentials.name.reserve_usage_percentage",
	"github.endpoints.name.tools_metadata_url",
	"github.enterprises.name.pools.name.os_arch riscv64",
	"github.enterprises.name.pools.name.proxy",
	"github.enterprises.name.scale_sets.name.os_arch riscv64",
	"github.enterprises.name.scale_sets.name.proxy",
	"github.organizations.name.pools.name.os_arch riscv64",
	"github.organizations.name.pools.name.proxy",
	"github.organizations.name.scale_sets.name.os_arch riscv64",
	"github.organizations.name.scale_sets.name.proxy",
	"github.repositories.name.pools.name.os_arch riscv64",
	"github.repositories.name.pools.name.proxy",
	"github.repositories.name.scale_sets.name.os_arch riscv64",
	"github.repositories.name.scale_sets.name.proxy",
	"proxies.name",
}

// A setting that stops requiring its release, wherever it is declared,
// fails here.
func TestRequirementsOfEverything(t *testing.T) {
	assertEqual(t, "settings that require a release", reconcile.RequirementsOfEverything(), requirementsOfEverything)
}

// A kind of setting that requires a release and is not in settingsOfV022 is
// not in the tests that go through them.
func TestSettingsOfV022AreComplete(t *testing.T) {
	var tested []string
	for _, tt := range settingsOfV022 {
		tested = append(tested, tt.settings...)
	}
	assertEqual(t, "settings that require a release", settingKinds(tested), settingKinds(requirementsOfEverything))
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
	for version, problem := range whyNotV022 {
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

// An architecture cannot be left out of the exported state like a setting.
// Export tells that the state is refused, as nothing else would.
func TestArchitectureOfUnknownReleaseIsNotExportable(t *testing.T) {
	exportRefused := func(srv *garmtest.Server, admin config.Admin) error {
		_, refused, err := exportWithRefused(t, srv, admin)
		if err != nil {
			t.Fatal(err)
		}
		return refused
	}
	for version, problem := range whyNotV022 {
		cfg := withArchitectures()
		srv := initialized(t, cfg)
		srv.State(func(st *garmtest.State) { st.Controller.Version = version })

		exported := exportedState(t, srv, cfg.Admin)
		assertEqual(t, "exported architecture with garm "+version, exported.GitHub.Organizations["my-org"].Pools["riscv"].OSArch, "riscv64")
		rec, changes := run{srv: srv, cfg: exported, dryRun: true}.reconciler(t)
		planErr := rec.Ensure(context.Background())
		if !errors.Is(planErr, reconcile.ErrIncompatible) {
			t.Errorf("Ensure() with the exported state and garm %q = %v, want it to be refused", version, planErr)
		}
		assertEqual(t, "changes", *changes, nil)

		refused := exportRefused(srv, cfg.Admin)
		if !errors.Is(refused, reconcile.ErrIncompatible) || planErr == nil || refused.Error() != planErr.Error() {
			t.Errorf("Export() from garm %q reports %v, want what Ensure() refuses the state for: %v", version, refused, planErr)
		}
		if refused != nil && !strings.Contains(refused.Error(), "github.organizations.my-org.pools.riscv.os_arch riscv64 requires garm v0.2.2, but "+problem) {
			t.Errorf("Export() from garm %q reports %v, want it to name the pool", version, refused)
		}

		// The settings of the latest release are left out instead.
		for _, tt := range settingsOfV022 {
			if strings.Contains(tt.settings[0], ".os_arch ") {
				continue
			}
			srv := initialized(t, tt.cfg())
			srv.State(func(st *garmtest.State) { st.Controller.Version = version })
			assertEqual(t, tt.settings[0]+" in the export from garm "+version, exportRefused(srv, cfg.Admin), nil)
		}
	}

	srv := initialized(t, withArchitectures())
	assertEqual(t, "export from the latest release", exportRefused(srv, desiredState().Admin), nil)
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
