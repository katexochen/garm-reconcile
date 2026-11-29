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

import "github.com/cloudbase/garm/params"

// EntityKind distinguishes the kinds of forge entities garm provides
// runners for. Their APIs only differ in the path.
type EntityKind string

const (
	Repository   EntityKind = "repository"
	Organization EntityKind = "organization"
	Enterprise   EntityKind = "enterprise"
	// ForgeInstance is a whole Gitea instance, which garm has since
	// v0.2.2. It has no name and is identified by its endpoint, of which
	// it is the only one.
	ForgeInstance EntityKind = "forge instance"
)

func (k EntityKind) collection() string {
	switch k {
	case Repository:
		return "repositories"
	case Organization:
		return "organizations"
	case Enterprise:
		return "enterprises"
	case ForgeInstance:
		return "forge-instances"
	}
	panic("unknown entity kind " + string(k))
}

// Entity is the part of a repository, organization, enterprise or forge
// instance that all kinds have in common.
type Entity struct {
	ID string `json:"id"`
	// Owner is only set for repositories. Forge instances have neither an
	// owner nor a name.
	Owner            string                  `json:"owner"`
	Name             string                  `json:"name"`
	CredentialsName  string                  `json:"credentials_name"`
	PoolBalancerType params.PoolBalancerType `json:"pool_balancing_type"`
	AgentMode        bool                    `json:"agent_mode"`
	Endpoint         params.ForgeEndpoint    `json:"endpoint"`
}

// FullName returns the name that identifies the entity on its endpoint,
// which is owner/name for repositories and the name of the endpoint for
// forge instances.
func (e Entity) FullName() string {
	switch {
	case e.Owner != "":
		return e.Owner + "/" + e.Name
	case e.Name == "":
		return e.Endpoint.Name
	}
	return e.Name
}

// CreateEntityParams is the request to create an entity of any kind.
type CreateEntityParams struct {
	// Owner must only be set for repositories.
	Owner            string                  `json:"owner,omitempty"`
	Name             string                  `json:"name"`
	CredentialsName  string                  `json:"credentials_name"`
	WebhookSecret    string                  `json:"webhook_secret"`
	PoolBalancerType params.PoolBalancerType `json:"pool_balancer_type,omitempty"`
	ForgeType        params.EndpointType     `json:"forge_type,omitempty"`
	AgentMode        bool                    `json:"agent_mode,omitempty"`
	// EndpointName must only be set for forge instances, in place of a
	// name.
	EndpointName string `json:"endpoint_name,omitempty"`
}
