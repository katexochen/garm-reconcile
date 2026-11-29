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
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/cloudbase/garm/params"

	"github.com/katexochen/garm-reconcile/internal/config"
)

// managesProxies reports whether proxies and the proxy of pools and scale
// sets are reconciled. Garm has them since v0.2.2. On a controller that is
// not known to be of that release, they cannot be declared, garm is not
// asked for them and the proxy of a pool or scale set is left as it is.
func (r *Reconciler) managesProxies() bool {
	return r.release.provides(releaseV022)
}

// ensureProxies creates and updates the declared proxies and records their
// IDs, by which pools and scale sets refer to them. Without declared
// proxies there is nothing to ask garm: no proxy has the ID 0.
func (r *Reconciler) ensureProxies(ctx context.Context) error {
	if !r.managesProxies() || len(r.cfg.Proxies) == 0 {
		return nil
	}
	existing, err := r.client.ListProxies(ctx)
	if err != nil {
		return fmt.Errorf("listing proxies: %w", err)
	}
	// A dry run gives the proxies it would create IDs that no pool or
	// scale set refers to. 0 is the ID of no proxy.
	unused := uint(1)
	for _, have := range existing {
		unused = max(unused, have.ID+1)
	}
	r.proxyIDs = map[string]uint{}

	for _, name := range sortedKeys(r.cfg.Proxies) {
		want := r.cfg.Proxies[name]
		idx := slices.IndexFunc(existing, func(have params.Proxy) bool {
			return strings.EqualFold(have.Name, name)
		})
		if idx < 0 {
			r.proxyIDs[name], unused = unused, unused+1
			err = r.createProxy(ctx, name, want)
		} else {
			r.proxyIDs[name] = existing[idx].ID
			err = r.updateProxy(ctx, name, want, existing[idx])
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (r *Reconciler) createProxy(ctx context.Context, name string, want config.Proxy) error {
	create := params.CreateProxyParams{
		Name:        name,
		Description: want.Description,
		HTTPProxy:   want.HTTPProxy,
		HTTPSProxy:  want.HTTPSProxy,
		NoProxy:     want.NoProxy,
		Username:    want.Username,
		Password:    want.Password,
	}
	return r.apply(Change{Action: Create, Kind: KindProxy, Name: name}, func() error {
		proxy, err := r.client.CreateProxy(ctx, create)
		r.proxyIDs[name] = proxy.ID
		return err
	})
}

func (r *Reconciler) updateProxy(ctx context.Context, name string, want config.Proxy, have params.Proxy) error {
	var fields []string
	if want.Description != have.Description {
		fields = append(fields, "description")
	}
	if want.HTTPProxy != have.HTTPProxy {
		fields = append(fields, "http_proxy")
	}
	if want.HTTPSProxy != have.HTTPSProxy {
		fields = append(fields, "https_proxy")
	}
	if want.NoProxy != have.NoProxy {
		fields = append(fields, "no_proxy")
	}
	if want.Username != have.Username {
		fields = append(fields, "username")
	}
	if len(fields) > 0 {
		r.opts.Report(Change{Action: Update, Kind: KindProxy, Name: name, Fields: fields})
	}
	// Garm does not reveal whether the password changed, so it is always
	// sent. Only a proxy without a username is known to have none.
	if r.opts.DryRun || (len(fields) == 0 && want.Username == "") {
		return nil
	}
	update := params.UpdateProxyParams{
		Description: &want.Description,
		HTTPProxy:   &want.HTTPProxy,
		HTTPSProxy:  &want.HTTPSProxy,
		NoProxy:     &want.NoProxy,
		// Garm refuses to remove the username from a proxy that keeps
		// its password, which is why the password is sent when empty.
		Username: &want.Username,
		Password: &want.Password,
	}
	if err := r.client.UpdateProxy(ctx, have.ID, update); err != nil {
		return fmt.Errorf("update proxy %s: %w", name, err)
	}
	return nil
}

// pruneProxies deletes the proxies that are not declared. It runs after the
// pools and scale sets that are not declared are gone, as garm does not
// delete a proxy that is in use. A proxy that a pool of a forge instance
// uses is kept: these pools are not managed, so the proxy could never be
// deleted.
func (r *Reconciler) pruneProxies(ctx context.Context) error {
	if !r.managesProxies() {
		return nil
	}
	existing, err := r.client.ListProxies(ctx)
	if err != nil {
		return fmt.Errorf("listing proxies: %w", err)
	}
	stale := slices.DeleteFunc(existing, func(have params.Proxy) bool { return declares(r.cfg.Proxies, have.Name) })
	if len(stale) == 0 {
		return nil
	}
	pools, err := r.client.ListPools(ctx)
	if err != nil {
		return fmt.Errorf("listing pools: %w", err)
	}
	for _, have := range stale {
		inUse := slices.ContainsFunc(pools, func(pool params.Pool) bool {
			return pool.ProxyID == have.ID && !isManagedPool(pool)
		})
		if inUse {
			r.opts.Notice(fmt.Sprintf("keeping proxy %s, which is not declared but used by a pool that garm-reconcile does not manage", have.Name))
			continue
		}
		err := r.apply(Change{Action: Delete, Kind: KindProxy, Name: have.Name}, func() error {
			return r.client.DeleteProxy(ctx, have.ID)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// isManagedPool reports whether a pool belongs to an entity of a kind that
// is reconciled, which the forge instances of garm v0.2.2 are not.
func isManagedPool(pool params.Pool) bool {
	return pool.RepoID != "" || pool.OrgID != "" || pool.EnterpriseID != ""
}

// proxyID returns the ID garm takes for the proxy a pool or scale set
// names, which is 0 for no proxy. It is nil where proxies are not managed,
// which leaves the proxy as it is.
func (r *Reconciler) proxyID(name string) (*uint, error) {
	if !r.managesProxies() {
		return nil, nil
	}
	id, declared := r.proxyIDs[name]
	if name != "" && !declared {
		return nil, fmt.Errorf("proxy %s is not declared", name)
	}
	return &id, nil
}

// proxyName returns the name by which a pool or scale set declares the
// proxy with the given ID, which is empty for no proxy.
func proxyName(proxies []params.Proxy, id uint) string {
	for _, proxy := range proxies {
		if proxy.ID == id {
			return proxy.Name
		}
	}
	return ""
}
