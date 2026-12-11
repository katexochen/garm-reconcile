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
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync/atomic"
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
	// The token of the credentials may not read webhooks, for which GitHub
	// answers 404 or 403 depending on the kind of token. Garm v0.2.1 fails
	// on a 403.
	for _, tt := range []struct {
		version   string
		forge     int
		wantErr   string
		readsFail bool
	}{
		{version: "v0.2.1", forge: http.StatusNotFound, wantErr: "garm: Bad Request"},
		{version: "v0.2.2", forge: http.StatusNotFound, wantErr: "garm: Bad Request"},
		{version: "v0.2.1", forge: http.StatusForbidden, wantErr: "garm: Server error", readsFail: true},
		{version: "v0.2.2", forge: http.StatusForbidden, wantErr: "the credentials main lack the permission to manage webhooks: garm: Forbidden"},
	} {
		srv := garmtest.NewServer(t)
		srv.State(func(st *garmtest.State) {
			st.Controller.Version = tt.version
			st.ManageWebhooks, st.UnreadableWebhooks = true, tt.forge
		})
		cfg := desiredState()
		ensureErr := func(cfg *config.Config) error {
			rec, _ := run{srv: srv, cfg: cfg}.reconciler(t)
			return rec.Ensure(context.Background())
		}
		if err := ensureErr(cfg); tt.readsFail {
			if err == nil || !strings.Contains(err.Error(), "reading the github webhook of owner/repo: "+tt.wantErr) {
				t.Errorf("Ensure() with garm %s and a forge answering %d = %v, want it to fail reading the webhook", tt.version, tt.forge, err)
			}
			continue
		} else if err != nil {
			t.Fatalf("Ensure() with garm %s and a forge answering %d: %v", tt.version, tt.forge, err)
		}
		assertEqual(t, "changes of the second run", run{srv: srv, cfg: cfg}.ensure(t), nil)
		if _, err := export(t, srv, cfg.Admin); err != nil {
			t.Errorf("Export() with garm %s and a forge answering %d: %v", tt.version, tt.forge, err)
		}

		// garm's webhooks are released before the URL changes, which
		// cannot find any.
		cfg.Controller.WebhookURL = "https://new.example.com/webhooks"
		assertEqual(t, "changes with a new webhook URL", run{srv: srv, cfg: cfg}.ensure(t), []string{"update controller (webhook_url)"})

		err := ensureErr(withWebhook())
		if err == nil || !strings.Contains(err.Error(), "reading the github webhook of my-org: "+tt.wantErr) {
			t.Errorf("Ensure() with garm %s and a forge answering %d = %v, want it to fail reading the declared webhook with %q",
				tt.version, tt.forge, err, tt.wantErr)
		}
	}
}

// Garm v0.2.2 refuses the credentials access to webhooks while they are
// rate-limited like it does without the permission. That is no reason to
// leave out or remove a webhook.
func TestRateLimitedWebhooks(t *testing.T) {
	srv := garmtest.NewServer(t)
	srv.State(func(st *garmtest.State) { st.ManageWebhooks = true })
	cfg := withWebhook()
	repo := cfg.GitHub.Repositories["owner/repo"]
	repo.InstallWebhook = true
	cfg.GitHub.Repositories["owner/repo"] = repo
	run{srv: srv, cfg: cfg}.ensure(t)
	srv.State(func(st *garmtest.State) { st.RateLimitedWebhooks = true })

	const wantErr = "reading the github webhook of owner/repo: the forge rate-limits the credentials main: garm: Forbidden: "
	for _, cfg := range []*config.Config{cfg, desiredState()} {
		rec, _ := run{srv: srv, cfg: cfg}.reconciler(t)
		err := rec.Ensure(context.Background())
		if err == nil || !strings.Contains(err.Error(), wantErr) {
			t.Errorf("Ensure() with install_webhook %t = %v, want an error with %q",
				cfg.GitHub.Repositories["owner/repo"].InstallWebhook, err, wantErr)
		}
	}
	if _, err := export(t, srv, cfg.Admin); err == nil || !strings.Contains(err.Error(), wantErr) {
		t.Errorf("Export() = %v, want an error with %q", err, wantErr)
	}

	// The webhooks stay where garm finds them.
	moved := *cfg
	moved.Controller.WebhookURL = "https://new.example.com/webhooks"
	rec, _ := run{srv: srv, cfg: &moved}.reconciler(t)
	if err := rec.Ensure(context.Background()); err == nil || !strings.Contains(err.Error(), wantErr) {
		t.Errorf("Ensure() with a new webhook URL = %v, want an error with %q", err, wantErr)
	}
	srv.State(func(st *garmtest.State) {
		assertEqual(t, "webhook URL", st.Controller.WebhookURL, cfg.Controller.WebhookURL)
		st.RateLimitedWebhooks = false
	})
	assertEqual(t, "changes once the limit is lifted", run{srv: srv, cfg: &moved}.ensure(t), []string{
		"delete github webhook owner/repo",
		"delete github webhook my-org",
		"update controller (webhook_url)",
		"create github webhook owner/repo",
		"create github webhook my-org",
	})
}

// GitHub refuses garm access to webhooks without the permission, so garm
// cannot remove the webhook it installed before.
func TestOwnWebhookOutOfReachIsLeftInPlace(t *testing.T) {
	srv := garmtest.NewServer(t)
	srv.State(func(st *garmtest.State) { st.ManageWebhooks = true })
	run{srv: srv, cfg: withWebhook()}.ensure(t)
	srv.State(func(st *garmtest.State) { st.UnreadableWebhooks = http.StatusForbidden })

	assertEqual(t, "changes without a declared webhook", run{srv: srv, cfg: desiredState()}.ensure(t), nil)
	srv.State(func(st *garmtest.State) {
		if st.Entities[garm.Organization][0].Webhook == nil {
			t.Error("the webhook of the organization is gone")
		}
	})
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
	// The forge cannot be reached, or rejects the token garm still uses
	// after it was replaced, which garm v0.2.2 passes on.
	for _, tt := range []struct {
		version string
		forge   int
		wantErr string
	}{
		{version: "v0.2.1", wantErr: "garm: Server error"},
		{version: "v0.2.2", wantErr: "garm: Server error"},
		{version: "v0.2.1", forge: http.StatusUnauthorized, wantErr: "garm: Server error"},
		{version: "v0.2.2", forge: http.StatusUnauthorized, wantErr: "the forge rejects the credentials main: garm: Not Authorized (HTTP 401)"},
	} {
		cfg := withWebhook()
		srv := garmtest.NewServer(t)
		srv.State(func(st *garmtest.State) {
			st.Controller.Version = tt.version
			st.ManageWebhooks, st.WebhookReadFailure = true, tt.forge
		})
		run{srv: srv, cfg: cfg}.ensure(t)

		srv.State(func(st *garmtest.State) { st.FailingWebhookReads = 3 })
		assertEqual(t, "changes", run{srv: srv, cfg: cfg}.ensure(t), nil)

		srv.State(func(st *garmtest.State) { st.FailingWebhookReads = 100 })
		rec, _ := run{srv: srv, cfg: cfg}.reconciler(t)
		err := rec.Ensure(context.Background())
		if err == nil || !strings.Contains(err.Error(), "reading the github webhook of owner/repo: "+tt.wantErr) {
			t.Errorf("Ensure() with garm %s and a forge answering %d = %v, want it to give up reading the webhook with %q",
				tt.version, tt.forge, err, tt.wantErr)
		}
	}
}

// A token that garm itself rejects does not become valid by waiting.
func TestWebhookReadWithRejectedTokenIsNotRetried(t *testing.T) {
	srv := garmtest.NewServer(t)
	srv.State(func(st *garmtest.State) { st.ManageWebhooks = true })
	run{srv: srv, cfg: withWebhook()}.ensure(t)
	target, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	var reads atomic.Int32
	rejecting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/webhook") {
			proxy.ServeHTTP(w, r)
			return
		}
		reads.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error": "Authentication failed", "details": ""}`))
	}))
	t.Cleanup(rejecting.Close)

	client, err := garm.NewClient(rejecting.URL)
	if err != nil {
		t.Fatal(err)
	}
	rec := reconcile.New(client, withWebhook(), reconcile.Options{RetryInterval: time.Millisecond})
	err = rec.Ensure(context.Background())
	if want := "reading the github webhook of owner/repo: garm: Authentication failed (HTTP 401)"; err == nil || !strings.HasSuffix(err.Error(), want) {
		t.Errorf("Ensure() = %v, want an error ending with %q", err, want)
	}
	assertEqual(t, "webhook reads", reads.Load(), 1)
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
