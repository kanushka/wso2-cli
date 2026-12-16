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
	"strings"
	"time"

	"github.com/wso2/wso2-cli/modules/am/internal/agentmanager"
	"github.com/wso2/wso2-cli/sdk/problem"
)

// githubURL is where GitHub serves repositories. Tests point it at a stand-in.
var githubURL = "https://github.com"

// githubProbeTimeout bounds the anonymous visibility check, so a slow GitHub
// delays a create by at most this much.
const githubProbeTimeout = 10 * time.Second

// githubConnectRecovery is the recovery of every refusal that a GitHub
// authorization for Choreo fixes.
const githubConnectRecovery = "Run choreo github connect, then run this command again."

// githubAuthRequired is git-app-service's word for a create that could not
// link its private repository because Choreo holds no current GitHub
// authorization for the user.
const githubAuthRequired = "github-auth-required"

// githubRepository is a repository on github.com, named by the https clone URL
// a create takes.
type githubRepository struct {
	owner, name string
}

// parseGitHubRepository reads https://github.com/<owner>/<repository>, with or
// without .git and a trailing slash. Any other URL is not a GitHub repository,
// and is created as it always was.
func parseGitHubRepository(raw string) (githubRepository, bool) {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" || !strings.EqualFold(parsed.Host, "github.com") || parsed.User != nil {
		return githubRepository{}, false
	}
	parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	if len(parts) != 2 || parts[0] == "" {
		return githubRepository{}, false
	}
	name := strings.TrimSuffix(parts[1], ".git")
	if name == "" {
		return githubRepository{}, false
	}
	return githubRepository{owner: parts[0], name: name}, true
}

// isPrivate asks GitHub, with no credentials, whether anyone may clone the
// repository: the request git ls-remote makes first, but without the user's
// git credential helper, which would let a private repository through. GitHub
// answers 401 for a private repository and for one that does not exist; both
// need the Choreo GitHub App. Any other answer, or none, counts as public, so
// a create behaves as it did before private repositories were supported.
func (r githubRepository) isPrivate(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, githubProbeTimeout)
	defer cancel()
	probe := strings.TrimSuffix(githubURL, "/") + "/" + url.PathEscape(r.owner) + "/" + url.PathEscape(r.name) +
		".git/info/refs?service=git-upload-pack"
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, probe, nil)
	if err != nil {
		return false
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return false
	}
	_ = response.Body.Close()
	return response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusNotFound
}

// githubInstallation is one GitHub App installation bound to the organization,
// as git-app-service lists it.
type githubInstallation struct {
	ID      int64  `json:"installationId"`
	Account string `json:"githubAccount"`
}

// githubAppSource is the private-repository binding a create sends as
// githubApp. The platform fills the branch, path and URL from the workflow
// repository.
func githubAppSource(repository githubRepository, installation int64) map[string]any {
	return map[string]any{"installationId": installation, "owner": repository.owner, "repo": repository.name}
}

// githubInstallationFor finds the installation of the Choreo GitHub App on the
// repository's owner, among those bound to the organization. With none, the
// user must install the App on the owner on GitHub, then connect GitHub.
func githubInstallationFor(ctx context.Context, client agentmanager.Client, repository githubRepository,
	endpoint string) (int64, error) {
	var listing struct {
		Items []githubInstallation `json:"items"`
	}
	if err := client.Get(ctx, "/git/github/installations", &listing); err != nil {
		return 0, callFailed(err, "list the GitHub App installations of this organization, to reach the private "+
			"repository "+repository.owner+"/"+repository.name, endpoint, githubConnectRecovery)
	}
	for _, installation := range listing.Items {
		if strings.EqualFold(installation.Account, repository.owner) {
			return installation.ID, nil
		}
	}
	return 0, problem.New(problem.CategoryAuthPolicy, "am.github_not_connected",
		"the repository "+repository.owner+"/"+repository.name+" is private or does not exist, and the Choreo "+
			"GitHub App is not connected to this organization for "+repository.owner).
		WithRecovery("Check the repository URL. If it is right, install the Choreo Cloud app on " +
			repository.owner + " on GitHub, then run choreo github connect, then run this command again.")
}
