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
	"slices"
	"strings"
	"testing"

	"github.com/cloudbase/garm/params"

	"github.com/katexochen/garm-reconcile/internal/config"
	"github.com/katexochen/garm-reconcile/internal/garm/garmtest"
)

// withProxy returns a desired state with a proxy that a pool and a scale
// set use.
func withProxy() *config.Config {
	cfg := withScaleSet()
	cfg.Proxies = map[string]config.Proxy{
		"egress": {
			Description: "the way out",
			HTTPProxy:   "http://proxy.example.com:3128",
			NoProxy:     "localhost,10.0.0.0/8",
			Username:    "garm",
			Password:    "hunter2",
		},
	}
	setProxy(cfg, "egress")
	return cfg
}

// setProxy declares the proxy of the pool and the scale set of cfg.
func setProxy(cfg *config.Config, name string) {
	org := cfg.GitHub.Organizations["my-org"]
	declaredPool, declaredSet := org.Pools["coco"], org.ScaleSets["coco-set"]
	declaredPool.Proxy, declaredSet.Proxy = name, name
	org.Pools["coco"], org.ScaleSets["coco-set"] = declaredPool, declaredSet
}

// proxyUpdates returns the requests among mutations that update a proxy.
func proxyUpdates(mutations []string) []string {
	return slices.DeleteFunc(mutations, func(m string) bool { return !strings.HasPrefix(m, "PUT /api/v1/proxies/") })
}

func TestProxies(t *testing.T) {
	cfg := withProxy()
	srv := garmtest.NewServer(t)

	changes := run{srv: srv, cfg: cfg}.ensure(t)
	assertEqual(t, "changes", changes[2:], []string{
		"create proxy egress",
		"create github credentials main",
		"create github repository owner/repo",
		"create github organization my-org",
		"create github pool my-org/coco",
		"create github scale set my-org/coco-set",
		"create github enterprise corp",
	})
	var id uint
	srv.State(func(st *garmtest.State) {
		id = st.Proxies[0].ID
		assertEqual(t, "proxy", *st.Proxies[0], params.Proxy{
			ID: id, Name: "egress", Description: "the way out", HTTPProxy: "http://proxy.example.com:3128",
			NoProxy: "localhost,10.0.0.0/8", Username: "garm", Password: "hunter2",
		})
		assertEqual(t, "proxy of the pool", st.Pools[0].ProxyID, id)
		assertEqual(t, "proxy of the scale set", st.ScaleSets[0].ProxyID, id)
	})
	takeMutations(srv)
	assertEqual(t, "changes of the second run", run{srv: srv, cfg: cfg}.prune(t), nil)

	// Garm does not tell whether the password changed.
	egress := cfg.Proxies["egress"]
	egress.Password = "rotated"
	cfg.Proxies["egress"] = egress
	assertEqual(t, "changes with another password", run{srv: srv, cfg: cfg}.ensure(t), nil)
	srv.State(func(st *garmtest.State) { assertEqual(t, "password", st.Proxies[0].Password, "rotated") })

	cfg.Proxies["egress"] = config.Proxy{HTTPSProxy: "socks5://proxy.example.com:1080", Username: "other"}
	want := []string{"update proxy egress (description, http_proxy, https_proxy, no_proxy, username)"}
	assertEqual(t, "changes to plan", run{srv: srv, cfg: cfg, dryRun: true}.ensure(t), want)
	assertEqual(t, "changes", run{srv: srv, cfg: cfg}.ensure(t), want)
	srv.State(func(st *garmtest.State) {
		assertEqual(t, "proxy", *st.Proxies[0], params.Proxy{
			ID: id, Name: "egress", HTTPSProxy: "socks5://proxy.example.com:1080", Username: "other",
		})
	})

	// Without a username, garm has no password that could have changed.
	cfg.Proxies["egress"] = config.Proxy{HTTPSProxy: "socks5://proxy.example.com:1080"}
	assertEqual(t, "changes", run{srv: srv, cfg: cfg}.ensure(t), []string{"update proxy egress (username)"})
	takeMutations(srv)
	assertEqual(t, "changes without credentials", run{srv: srv, cfg: cfg}.ensure(t), nil)
	assertEqual(t, "updates without credentials", len(proxyUpdates(takeMutations(srv))), 0)
}

// A dry run does not know the ID of a proxy it would create.
func TestDryRunWithNewProxy(t *testing.T) {
	srv := initialized(t, withScaleSet())
	cfg := withProxy()
	cfg.GitHub.Organizations["my-org"].Pools["new"] = cfg.GitHub.Organizations["my-org"].Pools["coco"]

	changes := run{srv: srv, cfg: cfg, dryRun: true}.ensure(t)
	assertEqual(t, "changes", changes, []string{
		"create proxy egress",
		"update github pool my-org/coco (proxy_id)",
		"create github pool my-org/new",
		"update github scale set my-org/coco-set (proxy_id)",
	})
}

func TestProxyCredentialsAreSentOnEveryRun(t *testing.T) {
	cfg := withProxy()
	srv := initialized(t, cfg)
	srv.State(func(st *garmtest.State) { st.Proxies[0].Password = "changed by hand" })

	assertEqual(t, "changes to plan", run{srv: srv, cfg: cfg, dryRun: true}.ensure(t), nil)
	assertEqual(t, "requests of the plan", takeMutations(srv), nil)
	assertEqual(t, "changes", run{srv: srv, cfg: cfg}.ensure(t), nil)
	assertEqual(t, "updates", len(proxyUpdates(takeMutations(srv))), 1)
	srv.State(func(st *garmtest.State) { assertEqual(t, "password", st.Proxies[0].Password, "hunter2") })

	// Garm only removes a username along with the password.
	egress := cfg.Proxies["egress"]
	egress.Username, egress.Password = "", ""
	cfg.Proxies["egress"] = egress
	assertEqual(t, "changes", run{srv: srv, cfg: cfg}.ensure(t), []string{"update proxy egress (username)"})
	srv.State(func(st *garmtest.State) {
		assertEqual(t, "username", st.Proxies[0].Username, "")
		assertEqual(t, "password", st.Proxies[0].Password, "")
	})
}

func TestProxyIsMatchedWithoutCase(t *testing.T) {
	cfg := withProxy()
	srv := initialized(t, cfg)
	srv.State(func(st *garmtest.State) { st.Proxies[0].Name = "Egress" })

	assertEqual(t, "changes", run{srv: srv, cfg: cfg}.prune(t), nil)
	exported := exportedState(t, srv, cfg.Admin)
	assertEqual(t, "exported proxy of the pool", exported.GitHub.Organizations["my-org"].Pools["coco"].Proxy, "Egress")
	assertEqual(t, "changes with the exported state", run{srv: srv, cfg: exported, dryRun: true}.prune(t), nil)
}

func TestProxyOfPoolAndScaleSetChanges(t *testing.T) {
	cfg := withProxy()
	srv := initialized(t, cfg)

	cfg.Proxies["other"] = config.Proxy{HTTPSProxy: "http://other.example.com:3128"}
	setProxy(cfg, "other")
	want := []string{
		"create proxy other",
		"update github pool my-org/coco (proxy_id)",
		"update github scale set my-org/coco-set (proxy_id)",
	}
	assertEqual(t, "changes to plan", run{srv: srv, cfg: cfg, dryRun: true}.ensure(t), want)
	assertEqual(t, "changes", run{srv: srv, cfg: cfg}.ensure(t), want)
	srv.State(func(st *garmtest.State) {
		assertEqual(t, "proxy of the pool", st.Pools[0].ProxyName, "other")
		assertEqual(t, "proxy of the scale set", st.ScaleSets[0].ProxyName, "other")
	})
	assertEqual(t, "changes of the second run", run{srv: srv, cfg: cfg}.ensure(t), nil)

	// A proxy is only deleted once nothing uses it.
	cfg.Proxies = nil
	setProxy(cfg, "")
	r := run{srv: srv, cfg: cfg}
	want = []string{"update github pool my-org/coco (proxy_id)", "update github scale set my-org/coco-set (proxy_id)"}
	assertEqual(t, "changes to plan", run{srv: srv, cfg: cfg, dryRun: true}.ensure(t), want)
	assertEqual(t, "changes to prune in the plan", run{srv: srv, cfg: cfg, dryRun: true}.prune(t), []string{"delete proxy egress", "delete proxy other"})
	assertEqual(t, "changes to ensure", r.ensure(t), want)
	assertEqual(t, "changes to prune", r.prune(t), []string{"delete proxy egress", "delete proxy other"})
	srv.State(func(st *garmtest.State) {
		assertEqual(t, "proxies", len(st.Proxies), 0)
		assertEqual(t, "proxy of the pool", st.Pools[0].ProxyID, 0)
		assertEqual(t, "proxy of the scale set", st.ScaleSets[0].ProxyID, 0)
	})
	assertEqual(t, "changes of the second run", r.prune(t), nil)
}

// addProxy gives the controller a proxy the way it is done by hand.
func addProxy(st *garmtest.State, name string) *params.Proxy {
	id := uint(1000 + len(st.Proxies))
	proxy := &params.Proxy{ID: id, Name: name, HTTPProxy: "http://" + name + ".example.com:3128"}
	st.Proxies = append(st.Proxies, proxy)
	return proxy
}

// A pool or scale set that declares no proxy has none.
func TestProxySetByHandIsRemoved(t *testing.T) {
	cfg := withScaleSet()
	srv := initialized(t, cfg)
	srv.State(func(st *garmtest.State) {
		proxy := addProxy(st, "by-hand")
		st.Pools[0].ProxyID, st.Pools[0].ProxyName = proxy.ID, proxy.Name
		st.ScaleSets[0].ProxyID, st.ScaleSets[0].ProxyName = proxy.ID, proxy.Name
	})

	r := run{srv: srv, cfg: cfg}
	assertEqual(t, "changes to ensure", r.ensure(t), []string{
		"update github pool my-org/coco (proxy_id)",
		"update github scale set my-org/coco-set (proxy_id)",
	})
	assertEqual(t, "changes to prune", r.prune(t), []string{"delete proxy by-hand"})
	srv.State(func(st *garmtest.State) {
		assertEqual(t, "proxy of the pool", st.Pools[0].ProxyID, 0)
		assertEqual(t, "proxy of the scale set", st.ScaleSets[0].ProxyID, 0)
	})
}

func TestPruneDeletesProxyAfterThePoolThatUsesIt(t *testing.T) {
	cfg := withProxy()
	srv := initialized(t, cfg)

	cfg = desiredState()
	delete(cfg.GitHub.Organizations["my-org"].Pools, "coco")
	want := []string{"delete github pool my-org/coco", "delete github scale set my-org/coco-set", "delete proxy egress"}
	assertEqual(t, "changes to plan", run{srv: srv, cfg: cfg, dryRun: true}.prune(t), want)
	assertEqual(t, "changes", run{srv: srv, cfg: cfg}.prune(t), want)
	srv.State(func(st *garmtest.State) { assertEqual(t, "proxies", len(st.Proxies), 0) })
}

// Pools of forge instances are not managed, so the proxy of one cannot be
// taken from it and garm refuses to delete it.
func TestPruneKeepsProxyOfUnmanagedPool(t *testing.T) {
	cfg := desiredState()
	srv := initialized(t, cfg)
	srv.State(func(st *garmtest.State) {
		shared := addProxy(st, "shared")
		addProxy(st, "unused")
		st.Pools = append(st.Pools, &params.Pool{ID: "pool-of-instance", ForgeInstanceID: "instance", ProxyID: shared.ID, ProxyName: shared.Name})
	})

	for _, dryRun := range []bool{true, false, false} {
		var notices []string
		r := run{srv: srv, cfg: cfg, dryRun: dryRun, notice: func(msg string) { notices = append(notices, msg) }}
		changes := r.prune(t)
		if dryRun || len(changes) > 0 {
			assertEqual(t, "changes", changes, []string{"delete proxy unused"})
		}
		assertEqual(t, "notices", notices, []string{
			"keeping proxy shared, which is not declared but used by a pool that garm-reconcile does not manage",
		})
	}
	srv.State(func(st *garmtest.State) {
		assertEqual(t, "proxies", len(st.Proxies), 1)
		assertEqual(t, "pools", len(st.Pools), 2)
		assertEqual(t, "proxy of the pool", st.Pools[1].ProxyName, "shared")
	})

	// The proxy can be declared, and is exported.
	exported := exportedState(t, srv, cfg.Admin)
	assertEqual(t, "exported proxies", exported.Proxies, map[string]config.Proxy{"shared": {HTTPProxy: "http://shared.example.com:3128"}})
	var notices []string
	r := run{srv: srv, cfg: exported, dryRun: true, notice: func(msg string) { notices = append(notices, msg) }}
	assertEqual(t, "changes with the exported state", r.prune(t), nil)
	assertEqual(t, "notices with the exported state", notices, nil)
}

func TestPruneReportsProxyThatGarmKeeps(t *testing.T) {
	cfg := desiredState()
	srv := initialized(t, cfg)
	// A scale set that is not listed with any entity.
	srv.State(func(st *garmtest.State) {
		proxy := addProxy(st, "in-use")
		st.ScaleSets = append(st.ScaleSets, &params.ScaleSet{ID: 2000, Name: "orphan", ProxyID: proxy.ID})
	})

	rec, _ := run{srv: srv, cfg: cfg}.reconciler(t)
	if err := rec.Ensure(context.Background()); err != nil {
		t.Fatal(err)
	}
	err := rec.Prune(context.Background())
	want := "delete proxy in-use: garm: Bad Request: cannot delete proxy while in use by pools or scale sets (HTTP 400)"
	if err == nil || err.Error() != want {
		t.Errorf("Prune() = %v, want %s", err, want)
	}
}

func TestProxiesOfUnknownReleaseAreLeftAlone(t *testing.T) {
	for _, version := range releasesWithoutV022 {
		srv := initialized(t, withProxy())
		// A release without proxies does not answer requests for them.
		srv.State(func(st *garmtest.State) {
			addProxy(st, "unused")
			st.Controller.Version = version
		})
		cfg := withScaleSet()
		org := cfg.GitHub.Organizations["my-org"]
		changedPool, changedSet := org.Pools["coco"], org.ScaleSets["coco-set"]
		changedPool.MaxRunners++
		changedSet.MaxRunners++
		org.Pools["coco"], org.ScaleSets["coco-set"] = changedPool, changedSet

		r := run{srv: srv, cfg: cfg}
		assertEqual(t, "changes with garm "+version, r.ensure(t), []string{
			"update github pool my-org/coco (max_runners)",
			"update github scale set my-org/coco-set (max_runners)",
		})
		assertEqual(t, "changes to prune with garm "+version, r.prune(t), nil)
		srv.State(func(st *garmtest.State) {
			assertEqual(t, "proxies with garm "+version, len(st.Proxies), 2)
			assertEqual(t, "proxy of the pool with garm "+version, st.Pools[0].ProxyName, "egress")
			assertEqual(t, "proxy of the scale set with garm "+version, st.ScaleSets[0].ProxyName, "egress")
		})

		// A pool that is created gets none.
		org.Pools["new"] = pool()
		assertEqual(t, "changes with garm "+version, r.ensure(t), []string{"create github pool my-org/new"})

		// The exported state does not declare what plan would refuse.
		exported := exportedState(t, srv, cfg.Admin)
		assertEqual(t, "exported proxies with garm "+version, exported.Proxies, nil)
		assertEqual(t, "exported pool with garm "+version, exported.GitHub.Organizations["my-org"].Pools["coco"].Proxy, "")
		assertEqual(t, "exported scale set with garm "+version, exported.GitHub.Organizations["my-org"].ScaleSets["coco-set"].Proxy, "")
		assertEqual(t, "changes with the exported state and garm "+version, run{srv: srv, cfg: exported, dryRun: true}.prune(t), nil)
	}
}

func TestExportProxies(t *testing.T) {
	cfg := withProxy()
	cfg.Proxies["plain"] = config.Proxy{HTTPSProxy: "http://plain.example.com:3128"}
	srv := initialized(t, cfg)

	exported, err := export(t, srv, cfg.Admin)
	if err != nil {
		t.Fatalf("Export(): %v", err)
	}
	data, err := config.Marshal(exported)
	if err != nil {
		t.Fatalf("Marshal(): %v", err)
	}
	// Garm does not tell whether a proxy with a username has a password.
	want := `
proxies:
  egress:
    description: the way out
    http_proxy: http://proxy.example.com:3128
    no_proxy: localhost,10.0.0.0/8
    password:
      _secret: proxy-egress-password
    username: garm
  plain:
    https_proxy: http://plain.example.com:3128
`
	if !strings.HasSuffix(string(data), want) {
		t.Errorf("state file:\n%s\nwant it to end with:%s", data, want)
	}
	if strings.Contains(string(data), "hunter2") {
		t.Errorf("the state file has the password of the proxy:\n%s", data)
	}

	state := exportedState(t, srv, cfg.Admin)
	egress := cfg.Proxies["egress"]
	egress.Password = "secret of proxy-egress-password"
	assertEqual(t, "exported proxies", state.Proxies, map[string]config.Proxy{"egress": egress, "plain": cfg.Proxies["plain"]})
	org := state.GitHub.Organizations["my-org"]
	assertEqual(t, "exported proxy of the pool", org.Pools["coco"].Proxy, "egress")
	assertEqual(t, "exported proxy of the scale set", org.ScaleSets["coco-set"].Proxy, "egress")
	r := run{srv: srv, cfg: state, dryRun: true}
	assertEqual(t, "changes with the exported state", r.prune(t), nil)
	assertEqual(t, "requests that change the controller", takeMutations(srv), nil)
}
