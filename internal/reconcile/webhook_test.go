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
	"time"

	"github.com/cloudbase/garm/params"

	"github.com/katexochen/garm-reconcile/internal/config"
	"github.com/katexochen/garm-reconcile/internal/garm"
	"github.com/katexochen/garm-reconcile/internal/garm/garmtest"
	"github.com/katexochen/garm-reconcile/internal/reconcile"
)

func withWebhook() *config.Config {
	cfg := desiredState()
	org := cfg.GitHub.Organizations["my-org"]
	org.InstallWebhook = true
	cfg.GitHub.Organizations["my-org"] = org
	return cfg
}

func TestWebhooks(t *testing.T) {
	cfg := withWebhook()
	srv := garmtest.NewServer(t)
	srv.State(func(st *garmtest.State) { st.ManageWebhooks = true })

	plan := run{srv: srv, cfg: cfg, dryRun: true}
	changes := run{srv: srv, cfg: cfg}.ensure(t)
	assertEqual(t, "changes", changes[4:7], []string{
		"create github organization my-org",
		"create github webhook my-org",
		"create github pool my-org/coco",
	})
	srv.State(func(st *garmtest.State) {
		hook := st.Entities[garm.Organization][0].Webhook
		if hook == nil || !strings.HasPrefix(hook.URL, cfg.Controller.WebhookURL+"/") {
			t.Errorf("webhook of the organization = %+v, want one for the controller", hook)
		}
		if st.Entities[garm.Repository][0].Webhook != nil {
			t.Error("the repository got a webhook that is not declared")
		}
	})
	assertEqual(t, "changes of the second run", run{srv: srv, cfg: cfg}.ensure(t), nil)

	// A webhook that is not declared is removed, one that is declared for
	// another entity is installed.
	cfg = desiredState()
	repo := cfg.GitHub.Repositories["owner/repo"]
	repo.InstallWebhook = true
	cfg.GitHub.Repositories["owner/repo"] = repo
	want := []string{"create github webhook owner/repo", "delete github webhook my-org"}
	assertEqual(t, "changes to plan", plan.with(cfg).ensure(t), want)
	assertEqual(t, "changes", run{srv: srv, cfg: cfg}.ensure(t), want)
	srv.State(func(st *garmtest.State) {
		if st.Entities[garm.Organization][0].Webhook != nil || st.Entities[garm.Repository][0].Webhook == nil {
			t.Error("the webhooks were not moved from the organization to the repository")
		}
	})
}

func TestDryRunWithNewEntityAndWebhook(t *testing.T) {
	srv := initialized(t, desiredState())
	cfg := desiredState()
	cfg.GitHub.Organizations["new-org"] = config.Entity{CredentialsName: "main", InstallWebhook: true}
	changes := run{srv: srv, cfg: cfg, dryRun: true}.ensure(t)
	assertEqual(t, "changes", changes, []string{"create github organization new-org", "create github webhook new-org"})
}

func TestWebhooksFollowTheWebhookURL(t *testing.T) {
	cfg := withWebhook()
	srv := garmtest.NewServer(t)
	srv.State(func(st *garmtest.State) { st.ManageWebhooks = true })
	run{srv: srv, cfg: cfg}.ensure(t)

	cfg.Controller.WebhookURL = "https://new.example.com/webhooks"
	want := []string{
		"delete github webhook my-org",
		"update controller (webhook_url)",
		"create github webhook my-org",
	}
	assertEqual(t, "changes to plan", run{srv: srv, cfg: cfg, dryRun: true}.ensure(t), want)
	assertEqual(t, "changes", run{srv: srv, cfg: cfg}.ensure(t), want)
	srv.State(func(st *garmtest.State) {
		hook := st.Entities[garm.Organization][0].Webhook
		if hook == nil || !strings.HasPrefix(hook.URL, "https://new.example.com/webhooks/") {
			t.Errorf("webhook of the organization = %+v, want one for the new URL", hook)
		}
	})
	assertEqual(t, "changes of the second run", run{srv: srv, cfg: cfg}.ensure(t), nil)
}

// Garm v0.2.2 refuses the update of the controller if it cannot fetch a new
// URL for the releases of garm-agent. The webhooks must not be gone then.
func TestWebhooksStayIfGarmRefusesTheReleasesURL(t *testing.T) {
	cfg := withWebhook()
	srv := garmtest.NewServer(t)
	srv.State(func(st *garmtest.State) { st.ManageWebhooks = true })
	run{srv: srv, cfg: cfg}.ensure(t)
	var installed params.HookInfo
	srv.State(func(st *garmtest.State) {
		installed = *st.Entities[garm.Organization][0].Webhook
		st.UnreachableReleasesURL = true
	})
	takeMutations(srv)

	cfg.Controller.WebhookURL = "https://new.example.com/webhooks"
	cfg.Controller.GARMAgentReleasesURL = "https://down.example.com/releases"
	assertEqual(t, "changes to plan", run{srv: srv, cfg: cfg, dryRun: true}.ensure(t), []string{
		"update controller (garm_agent_releases_url)",
		"delete github webhook my-org",
		"update controller (webhook_url)",
		"create github webhook my-org",
	})
	rec, changes := run{srv: srv, cfg: cfg}.reconciler(t)
	err := rec.Ensure(context.Background())
	if err == nil || !strings.Contains(err.Error(), "update controller (garm_agent_releases_url): ") {
		t.Errorf("Ensure() = %v, want garm to refuse the releases URL", err)
	}
	assertEqual(t, "changes", *changes, []string{"update controller (garm_agent_releases_url)"})
	assertEqual(t, "mutations", takeMutations(srv), nil)
	srv.State(func(st *garmtest.State) {
		hook := st.Entities[garm.Organization][0].Webhook
		if hook == nil || hook.URL != installed.URL {
			t.Errorf("webhook of the organization = %+v, want the one that was installed for %s", hook, installed.URL)
		}
		assertEqual(t, "webhook URL", st.Controller.WebhookURL, "http://garm/webhooks")
	})
}

func TestManualWebhookIsLeftAlone(t *testing.T) {
	cfg := desiredState()
	srv := garmtest.NewServer(t)
	srv.State(func(st *garmtest.State) { st.ManageWebhooks = true })
	run{srv: srv, cfg: cfg}.ensure(t)
	srv.State(func(st *garmtest.State) {
		st.Entities[garm.Organization][0].Webhook = &params.HookInfo{ID: 1, URL: cfg.Controller.WebhookURL}
	})

	// Garm refuses to remove it, and it serves where a webhook is declared.
	assertEqual(t, "changes without a declared webhook", run{srv: srv, cfg: cfg}.ensure(t), nil)
	assertEqual(t, "changes with a declared webhook", run{srv: srv, cfg: withWebhook()}.ensure(t), nil)

	cfg.Controller.WebhookURL = "https://new.example.com/webhooks"
	assertEqual(t, "changes", run{srv: srv, cfg: cfg}.ensure(t), []string{"update controller (webhook_url)"})
}

func TestWebhooksOutOfReach(t *testing.T) {
	// The token of the credentials may not read webhooks.
	srv := garmtest.NewServer(t)
	srv.State(func(st *garmtest.State) { st.ManageWebhooks, st.UnreadableWebhooks = true, true })
	cfg := desiredState()
	run{srv: srv, cfg: cfg}.ensure(t)
	assertEqual(t, "changes of the second run", run{srv: srv, cfg: cfg}.ensure(t), nil)

	rec, _ := run{srv: srv, cfg: withWebhook()}.reconciler(t)
	err := rec.Ensure(context.Background())
	if err == nil || !strings.Contains(err.Error(), "reading the github webhook of my-org: garm: Bad Request") {
		t.Errorf("Ensure() = %v, want it to fail reading the declared webhook", err)
	}
}

func TestWebhookWithoutWebhookManagement(t *testing.T) {
	// Without webhooks declared, it does not matter that garm does not
	// manage them.
	srv := initialized(t, desiredState())

	rec, _ := run{srv: srv, cfg: withWebhook()}.reconciler(t)
	err := rec.Ensure(context.Background())
	if err == nil || !strings.Contains(err.Error(), "github webhook of my-org: garm is not configured to manage webhooks") {
		t.Errorf("Ensure() = %v, want it to report that garm does not manage webhooks", err)
	}
}

func TestWebhookReadIsRetried(t *testing.T) {
	cfg := withWebhook()
	srv := garmtest.NewServer(t)
	srv.State(func(st *garmtest.State) { st.ManageWebhooks = true })
	run{srv: srv, cfg: cfg}.ensure(t)

	// GARM fails to reach the forge until it uses the new credentials.
	srv.State(func(st *garmtest.State) { st.FailingWebhookReads = 3 })
	assertEqual(t, "changes", run{srv: srv, cfg: cfg}.ensure(t), nil)

	srv.State(func(st *garmtest.State) { st.FailingWebhookReads = 100 })
	rec, _ := run{srv: srv, cfg: cfg}.reconciler(t)
	err := rec.Ensure(context.Background())
	if err == nil || !strings.Contains(err.Error(), "reading the github webhook of owner/repo: garm: Server error") {
		t.Errorf("Ensure() = %v, want it to give up reading the webhook", err)
	}
}

func TestWebhookInstallThatGarmMisreports(t *testing.T) {
	cfg := withWebhook()
	srv := garmtest.NewServer(t)
	srv.State(func(st *garmtest.State) { st.ManageWebhooks, st.MisreportedWebhookInstalls = true, true })

	run{srv: srv, cfg: cfg}.ensure(t)
	srv.State(func(st *garmtest.State) {
		if st.Entities[garm.Organization][0].Webhook == nil {
			t.Error("the organization has no webhook")
		}
	})
	assertEqual(t, "changes of the second run", run{srv: srv, cfg: cfg}.ensure(t), nil)
}

// The forge is out of reach for the install and for the read after it.
func TestWebhookInstallFailsAndWebhookCannotBeRead(t *testing.T) {
	srv := garmtest.NewServer(t)
	srv.State(func(st *garmtest.State) { st.ManageWebhooks, st.FailingWebhookInstalls = true, true })
	client, err := garm.NewClient(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	rec := reconcile.New(client, withWebhook(), reconcile.Options{
		RetryInterval: time.Millisecond,
		Report: func(change reconcile.Change) {
			// The webhook was read before the change is reported.
			if change.String() == "create github webhook my-org" {
				srv.State(func(st *garmtest.State) { st.FailingWebhookReads = 100 })
			}
		},
	})

	err = rec.Ensure(context.Background())
	if err == nil || !strings.Contains(err.Error(), "create github webhook my-org: garm: Server error") {
		t.Errorf("Ensure() = %v, want it to report that the webhook was not installed", err)
	}
	srv.State(func(st *garmtest.State) {
		if st.FailingWebhookReads > 98 {
			t.Error("reading the webhook after the failed install was not retried")
		}
	})
}

func TestWebhookInstallFails(t *testing.T) {
	srv := garmtest.NewServer(t)
	srv.State(func(st *garmtest.State) { st.ManageWebhooks, st.FailingWebhookInstalls = true, true })

	rec, _ := run{srv: srv, cfg: withWebhook()}.reconciler(t)
	err := rec.Ensure(context.Background())
	if err == nil || !strings.Contains(err.Error(), "create github webhook my-org: garm: Server error") {
		t.Errorf("Ensure() = %v, want it to report that the webhook was not installed", err)
	}
}
