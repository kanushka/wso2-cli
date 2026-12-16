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

package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/wso2/wso2-cli/internal/auth/oauthflow"
	"github.com/wso2/wso2-cli/internal/output"
	"github.com/wso2/wso2-cli/sdk/cobratree"
	"github.com/wso2/wso2-cli/sdk/problem"
	"github.com/wso2/wso2-cli/sdk/result"
)

const (
	githubConnectSchema = "shell.github-connect/v1"

	// scopeRepositoryConnect lets a role bind GitHub App installations to the
	// organization. Choreo Cloud gives it to Admin and Platform Engineer.
	scopeRepositoryConnect = "ipaas:repository:connect"

	// githubInstallationsPath is where the Integration service relays GitHub
	// App installations to Choreo Cloud's git service.
	githubInstallationsPath = "/git/github/installations"

	githubRecovery = "Run choreo github connect to connect GitHub to the organization."
	githubRoleHint = "Ask an Admin or Platform Engineer of the organization to run choreo github connect, " +
		"or for a role that carries " + scopeRepositoryConnect + ", then run choreo login and retry."
)

func (s Shell) githubCommand() *cobra.Command {
	command := &cobra.Command{
		Use:                   "github <subcommand>",
		Short:                 "Connect GitHub to the Choreo Cloud organization.",
		Long:                  githubRecovery,
		DisableFlagsInUseLine: true,
		RunE: func(command *cobra.Command, args []string) error {
			if len(args) == 0 {
				return helpForBareFamily(command)
			}
			return problem.New(problem.CategoryUsage, "shell.unknown_command",
				fmt.Sprintf("%q is not a choreo github subcommand", args[0])).
				WithRecovery(githubRecovery)
		},
	}
	command.AddCommand(s.githubConnectCommand())
	return command
}

func (s Shell) githubConnectCommand() *cobra.Command {
	command := &cobra.Command{
		Use:   "connect",
		Short: "Connect GitHub to the organization, so components build from private repositories.",
		Long: "Connect GitHub to the organization, so components build from private repositories.\n\n" +
			"It opens the browser at the Choreo Cloud console, which sends you on to GitHub to authorize the " +
			"Choreo Cloud app, and binds the GitHub users and organizations the app is installed on to the " +
			"Choreo Cloud organization. When the app is installed on none, it sends the browser tab on to " +
			"GitHub's install page and stops: install the app on the GitHub user or organization that owns " +
			"your repositories, then run choreo github connect again. Public repositories need no connect.\n\n" +
			"Connecting needs the " + scopeRepositoryConnect + " permission, which Admin and Platform " +
			"Engineer hold. Choreo Cloud keeps the GitHub authorization for some hours; run it again when " +
			"a create says GitHub needs authorizing.",
		Args: noArguments("Run choreo github connect."),
		RunE: func(command *cobra.Command, _ []string) error {
			mode, err := s.shellOutputMode(command)
			if err != nil {
				return err
			}
			if control := s.nonInteractiveControl(false); control != "" {
				return problem.New(problem.CategoryAuthPolicy, "auth.non_interactive",
					"connecting GitHub needs a browser, and cannot run in non-interactive mode, which "+
						control+" asked for").
					WithRecovery("Run choreo github connect where you can use a browser.")
			}
			installations, err := s.connectGitHub()
			if err != nil {
				return err
			}
			report := result.New(githubConnectSchema).
				With("count", "Connected GitHub owners", strconv.Itoa(len(installations))).
				WithColumn("owner", "GitHub owner").WithColumn("installationId", "Installation")
			for _, installation := range installations {
				report = report.WithRow(installation.Owner, strconv.FormatInt(installation.ID, 10))
			}
			return output.Result(s.Streams.Out, mode, report)
		},
	}
	cobratree.ResultFields(command, "count", "rows")
	return command
}

// githubInstallation is one GitHub user or organization the app is installed
// on, bound to the Choreo Cloud organization.
type githubInstallation struct {
	ID    int64  `json:"installationId"`
	Owner string `json:"githubAccount"`
}

// connectGitHub authorizes in the browser and binds the installations the
// authorization reaches. When it reaches none, it sends the tab on to GitHub's
// install page and returns shell.github_not_installed without waiting: the
// install page does not return to this run, and a later connect binds the new
// installation.
func (s Shell) connectGitHub() ([]githubInstallation, error) {
	root, err := s.stateRoot()
	if err != nil {
		return nil, err
	}
	// The token is acquired before the browser opens, so a role that may not
	// connect is told so before anyone authorizes anything.
	client, selected, err := s.platform("connect GitHub to the organization", scopeRepositoryConnect)
	if err != nil {
		var refused problem.Problem
		if errors.As(err, &refused) && refused.Code == "auth.platform_forbidden" {
			return nil, refused.WithRecovery(githubRoleHint)
		}
		return nil, err
	}
	console := s.cloudConsoleOf(root, selected)
	if console == "" {
		return nil, problem.New(problem.CategoryUsage, "shell.cloud_console_unknown",
			fmt.Sprintf("the %q context's Choreo Cloud environment names no cloud console, which relays "+
				"GitHub's authorization", selected.Context.Name)).
			WithRecovery("Add console: <the cloud console's origin> to the environment file, then retry.")
	}
	endpoint, err := s.integrationEndpoint(root, selected.Context.CloudEnvironment)
	if err != nil {
		return nil, err
	}
	git := platformClient{endpoint: endpoint, token: client.token, client: client.client}

	tab := &oauthflow.GitHubTab{Console: console, OpenBrowser: s.OpenBrowser, Out: s.Streams.Err}
	connected := false
	defer func() { tab.Close(connected) }()
	ctx, cancel := context.WithTimeout(context.Background(), loginDeadline)
	defer cancel()
	authorized, err := tab.Authorize(ctx)
	if err != nil {
		return nil, err
	}
	installations, err := git.bindGitHub(authorized)
	var missing githubNotInstalled
	if errors.As(err, &missing) {
		if err := tab.Install(); err != nil {
			return nil, err
		}
		return nil, problem.New(problem.CategoryConflict, "shell.github_not_installed",
			"the Choreo Cloud app is not installed for any GitHub user or organization you can reach").
			WithRecovery("Install the app on the GitHub user or organization that owns your repositories, " +
				"in the browser tab just opened, then run choreo github connect again.")
	}
	if err != nil {
		return nil, err
	}
	connected = true
	return installations, nil
}

// integrationEndpoint is where the environment serves Choreo Cloud's
// Integration service.
func (s Shell) integrationEndpoint(root, env string) (string, error) {
	if s.IntegrationURL != "" {
		return strings.TrimSuffix(s.IntegrationURL, "/"), nil
	}
	environment, err := readCloudEnvironment(root, env)
	if err != nil {
		return "", err
	}
	known := cloudProducts["intg"]
	return known.host(environment) + known.path, nil
}

// githubNotInstalled is the bind's answer when the person authorized the app
// but it is installed on no account they can reach.
type githubNotInstalled struct{}

func (githubNotInstalled) Error() string { return "the GitHub app is not installed" }

// bindGitHub binds the installations the authorization reaches to the
// organization.
func (c platformClient) bindGitHub(authorized oauthflow.GitHubReturn) ([]githubInstallation, error) {
	var bound struct {
		Items []githubInstallation `json:"items"`
	}
	err := c.call(http.MethodPost, githubInstallationsPath,
		map[string]string{"code": authorized.Code, "codeVerifier": authorized.Verifier}, &bound,
		"connect GitHub to the organization")
	var refused problem.Problem
	switch {
	case err == nil:
		return bound.Items, nil
	case errors.As(err, &refused) && refused.Code == "shell.project_conflict":
		// 409: authorized, and installed nowhere.
		return nil, githubNotInstalled{}
	case errors.As(err, &refused) && refused.Code == "auth.platform_forbidden":
		return nil, refused.WithRecovery(githubRoleHint)
	case errors.As(err, &refused) && refused.Code == "shell.project_not_found":
		return nil, problem.New(problem.CategoryProductService, "shell.github_unavailable",
			"this Choreo Cloud environment does not connect GitHub").
			WithRecovery("Use public repositories, or ask the environment's operators to enable the git " +
				"integration.")
	}
	return nil, err
}
