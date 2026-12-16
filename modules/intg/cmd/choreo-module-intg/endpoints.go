// Copyright (c) 2026, WSO2 LLC. (https://www.wso2.com).
//
// WSO2 LLC. licenses this file to you under the Apache License,
// Version 2.0 (the "License"); you may not use this file except
// in compliance with the License.
// You may obtain a copy of the License at
//
// http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing,
// software distributed under the License is distributed on an
// "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY
// KIND, either express or implied.  See the License for the
// specific language governing permissions and limitations
// under the License.

package main

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/wso2/wso2-cli/sdk/module"
	"github.com/wso2/wso2-cli/sdk/result"
)

// EndpointsSchema identifies an integration's endpoints in one environment.
const EndpointsSchema = "intg.endpoints/v1"

// Endpoint visibilities, as the API names them. Every endpoint is visible to
// its own project; organization and public add a gateway URL, and exclude
// each other.
const (
	visibilityProject      = "project"
	visibilityOrganization = "organization"
	visibilityPublic       = "public"
)

// exposureEnabled is the gateway's state for an exposure whose URL answers.
const exposureEnabled = "ENABLED"

// endpointURL is a URL the API reports in parts.
type endpointURL struct {
	Scheme string `json:"scheme"`
	Host   string `json:"host"`
	Port   int    `json:"port"`
	Path   string `json:"path"`
}

// String joins u's parts into a URL, empty when it has no host.
func (u *endpointURL) String() string {
	if u == nil || u.Host == "" {
		return ""
	}
	scheme := u.Scheme
	if scheme == "" {
		scheme = "http"
	}
	host := u.Host
	if u.Port != 0 && !(scheme == "http" && u.Port == 80) && !(scheme == "https" && u.Port == 443) {
		host += ":" + strconv.Itoa(u.Port)
	}
	return scheme + "://" + host + u.Path
}

// exposureState is the gateway's state of one exposure of an endpoint, with
// its URL once it has one.
type exposureState struct {
	Status string `json:"status"`
	URL    string `json:"url"`
}

// workloadEndpoint is the part of the API's EndpointResources this module
// reports: one endpoint of the release running in an environment.
type workloadEndpoint struct {
	Name             string   `json:"name"`
	Type             string   `json:"type"`
	Visibility       []string `json:"visibility"`
	Exposure         string   `json:"exposure"`
	VisibilityStatus *struct {
		Public       exposureState `json:"public"`
		Organization exposureState `json:"organization"`
	} `json:"visibilityStatus"`
	URLs *struct {
		Internal *endpointURL `json:"internal"`
		External *endpointURL `json:"external"`
	} `json:"urls"`
}

// projectURL is the in-cluster address another component of the project
// reaches the endpoint at.
func (e workloadEndpoint) projectURL() string {
	if e.URLs == nil {
		return ""
	}
	return e.URLs.Internal.String()
}

// organizationURL is the gateway address the organization's other projects
// reach the endpoint at, once that exposure is enabled.
func (e workloadEndpoint) organizationURL() string {
	if e.VisibilityStatus == nil {
		return ""
	}
	return e.VisibilityStatus.Organization.URL
}

// publicURL is the gateway address anyone reaches the endpoint at, once that
// exposure is enabled.
func (e workloadEndpoint) publicURL() string {
	if e.VisibilityStatus != nil && e.VisibilityStatus.Public.URL != "" {
		return e.VisibilityStatus.Public.URL
	}
	if e.URLs == nil {
		return ""
	}
	return e.URLs.External.String()
}

// exposure is the gateway exposure the endpoint asks for, organization or
// public, and that exposure's state; both are empty for an endpoint visible
// to its project alone.
func (e workloadEndpoint) exposure() (scope, status string) {
	if e.VisibilityStatus == nil {
		return "", ""
	}
	switch {
	case e.Exposure == visibilityPublic:
		return visibilityPublic, e.VisibilityStatus.Public.Status
	case e.Exposure == visibilityOrganization:
		return visibilityOrganization, e.VisibilityStatus.Organization.Status
	case e.Exposure == "" && enabledOrPending(e.VisibilityStatus.Public.Status):
		return visibilityPublic, e.VisibilityStatus.Public.Status
	case e.Exposure == "" && enabledOrPending(e.VisibilityStatus.Organization.Status):
		return visibilityOrganization, e.VisibilityStatus.Organization.Status
	}
	return "", ""
}

// enabledOrPending reports whether a gateway exposure state is anything but
// off: a state the API could not read counts as off.
func enabledOrPending(status string) bool {
	return status != "" && status != "DISABLED" && status != "UNKNOWN" && status != "UNAVAILABLE"
}

// visibilities are the endpoint's effective visibilities, project first.
func (e workloadEndpoint) visibilities() string {
	seen := []string{visibilityProject}
	for _, v := range e.Visibility {
		if v != visibilityProject {
			seen = append(seen, v)
		}
	}
	return strings.Join(seen, ", ")
}

// endpointList answers "choreo intg integration endpoint list <integration> --env <environment>":
// each endpoint of what the integration runs there, with the URL it answers at
// for its project, its organization and the public.
func endpointList(command *cobra.Command, flags *integrationEnvironmentFlags) module.Handler {
	return func(ctx context.Context, request module.Request) (result.Result, error) {
		recovery := "Run choreo intg integration endpoint list <integration> --env <environment>."
		ref, err := exactlyOneArgument(command.Flags().Args(), "name the integration whose endpoints to list",
			"choreo intg integration list", recovery)
		if err != nil {
			return result.Result{}, err
		}
		if err := requireFlag(flags.env, "--env", recovery); err != nil {
			return result.Result{}, err
		}
		client, err := clientFor(ctx, request)
		if err != nil {
			return result.Result{}, err
		}
		endpoint := request.Context.Endpoint
		environments, err := listEnvironments(ctx, client, endpoint)
		if err != nil {
			return result.Result{}, err
		}
		env, err := resolveEnvironment(environments, flags.env, "--env")
		if err != nil {
			return result.Result{}, err
		}
		resolved, err := resolveIntegration(ctx, client, ref, projectOf(flags.project, request), endpoint)
		if err != nil {
			return result.Result{}, err
		}
		integrationID := resolved.ID
		named := integrationRef(resolved, request)

		var listing struct {
			Endpoints []workloadEndpoint `json:"endpoints"`
		}
		path := withProject(integrationPath(integrationID)+"/environments/"+url.PathEscape(env.ID)+"/endpoints",
			resolved.Project)
		nothingDeployed := false
		if err := client.Get(ctx, path, &listing); err != nil {
			// The route answers 404 when nothing is deployed in the
			// environment; the integration itself was just found.
			if _, ok := refusal(err, http.StatusNotFound); !ok {
				return result.Result{}, callFailedNaming(err, "read the endpoints of "+integrationID+" in "+env.ID,
					endpoint, integrationListRecovery(resolved.Project))
			}
			nothingDeployed = true
		}

		report := result.New(EndpointsSchema).
			With("integration", "Integration", integrationID).
			With("environment", "Environment", env.ID).
			With("count", "Endpoints", strconv.Itoa(len(listing.Endpoints))).
			WithColumn("name", "Name").
			WithColumn("type", "Type").
			WithColumn("visibility", "Visibility").
			WithColumn("status", "Gateway").
			WithColumn("projectUrl", "Project URL").
			WithColumn("organizationUrl", "Organization URL").
			WithColumn("publicUrl", "Public URL")
		for _, e := range listing.Endpoints {
			_, status := e.exposure()
			report = report.WithRow(e.Name, orDash(e.Type), e.visibilities(), orDash(status), orDash(e.projectURL()),
				orDash(e.organizationURL()), orDash(e.publicURL()))
		}
		return report.With(NextField, "Next", endpointNext(listing.Endpoints, nothingDeployed, integrationID, named, env.ID)), nil
	}
}

// endpointNext names what to do with the endpoints just listed: call the
// first one with a gateway URL, wait for an exposure still under way, or get
// something deployed.
func endpointNext(endpoints []workloadEndpoint, nothingDeployed bool, id, named, env string) string {
	if nothingDeployed {
		return "Nothing is deployed there. Run choreo intg integration deploy " + named + " --env " + env +
			" if the project's pipeline starts there, or choreo intg integration promote " + named +
			" --from <environment> --to " + env + "."
	}
	if len(endpoints) == 0 {
		return "The release running there declares no endpoints. Declare them in the integration's source, " +
			"then run choreo intg integration build run " + named + " --wait."
	}
	for _, e := range endpoints {
		scope, status := e.exposure()
		if scope != "" && status != exposureEnabled {
			return "The gateway's " + scope + " exposure of " + e.Name + " is " + strings.ToLower(orDash(status)) +
				". Run choreo intg integration endpoint list " + named + " --env " + env + " again in a minute."
		}
	}
	for _, e := range endpoints {
		if u := e.publicURL(); u != "" {
			return "Call " + e.Name + " at " + u + " from outside the project; another integration of the " +
				"project can reach it with choreo intg integration link create <integration> --configurable <key> " +
				"--endpoint " + id + "/" + e.Name + "."
		}
	}
	return "Another integration of the project can reach " + endpoints[0].Name + " with choreo intg integration " +
		"link create <integration> --configurable <key> --endpoint " + id + "/" + endpoints[0].Name + "."
}
