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
	"errors"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/wso2/wso2-cli/modules/am/internal/agentmanager"
	"github.com/wso2/wso2-cli/sdk/module"
	"github.com/wso2/wso2-cli/sdk/problem"
	"github.com/wso2/wso2-cli/sdk/result"
)

// Schemas of the agent API key results.
const (
	APIKeyListSchema   = "am.agentAPIKeyList/v1"
	APIKeyCreateSchema = "am.agentAPIKeyCreate/v1"
	APIKeyDeleteSchema = "am.agentAPIKeyDelete/v1"
)

// apiKeyName is the shape Agent Manager accepts for a key's name
// (agent_apikey_controller.go, apiKeyNameRegex). It is checked here so a bad
// name is refused before anything is minted.
var apiKeyName = regexp.MustCompile(`^[a-z0-9]+(?:[-_][a-z0-9]+)*$`)

// keyFileMode is the key file's permission: its owner reads and writes it,
// nobody else.
const keyFileMode = 0o600

// apiKeyFlags are the flags every api-key command takes.
type apiKeyFlags struct {
	projectFlag
	env string
}

func (f *apiKeyFlags) bind(command *cobra.Command) {
	f.projectFlag.bind(command)
	command.Flags().StringVar(&f.env, "env", "",
		"The environment the key opens the agent's endpoint in. Defaults to where the project's pipeline starts.")
}

// apiKeyCreateFlags are api-key create's flags.
type apiKeyCreateFlags struct {
	apiKeyFlags
	name    string
	keyFile string
}

func (f *apiKeyCreateFlags) bind(command *cobra.Command) {
	f.apiKeyFlags.bind(command)
	flags := command.Flags()
	flags.StringVar(&f.name, "name", "",
		"The key's name: lowercase letters and digits, words joined by - or _. Required.")
	flags.StringVar(&f.keyFile, "key-file", "",
		"The file to write the key to, readable only by you. It must not exist yet. Required.")
}

// apiKeyDeleteFlags are api-key delete's flags.
type apiKeyDeleteFlags struct {
	apiKeyFlags
	yes bool
}

func (f *apiKeyDeleteFlags) bind(command *cobra.Command) {
	f.apiKeyFlags.bind(command)
	command.Flags().BoolVar(&f.yes, "yes", false, "Revoke without asking first.")
}

// storedKey is one key as Agent Manager lists it: never the key itself, only
// its masked form.
type storedKey struct {
	Name         string `json:"name"`
	MaskedAPIKey string `json:"maskedApiKey"`
	Status       string `json:"status"`
	CreatedAt    string `json:"createdAt"`
	ExpiresAt    string `json:"expiresAt"`
}

// mintedKey is Agent Manager's answer to a create. APIKey is the key, which
// it returns this once.
type mintedKey struct {
	KeyID            string `json:"keyId"`
	APIKey           string `json:"apiKey"`
	GatewayConnected *bool  `json:"gatewayConnected"`
}

// apiKeysPath is the route of an agent's API keys in one environment.
func apiKeysPath(request module.Request, project, agentName, environment string) string {
	return agentPath(request, project, agentName) + "/environments/" + url.PathEscape(environment) + "/api-keys"
}

// apiKeyScope reads the agent, proving it exists in the project, and settles
// the environment: --env, or where the project's pipeline starts.
func apiKeyScope(ctx context.Context, client agentmanager.Client, request module.Request, project, agentName,
	named string) (string, error) {
	if _, err := readAgent(ctx, client, request, project, agentName); err != nil {
		return "", err
	}
	if named != "" {
		return named, nil
	}
	return entryEnvironment(ctx, client, request, project, "")
}

// listAPIKeys reads the agent's lasting API keys. Agent Manager leaves the
// console's short-lived test keys out.
func listAPIKeys(ctx context.Context, client agentmanager.Client, request module.Request, project, agentName,
	environment string) ([]storedKey, error) {
	var keys []storedKey
	if err := client.Get(ctx, apiKeysPath(request, project, agentName, environment), &keys); err != nil {
		return nil, callFailed(err, "list the API keys of the agent "+agentName+" in "+environment,
			request.Context.Endpoint, agentListRecovery(project))
	}
	return keys, nil
}

// apiKeyList answers "choreo am agent api-key list <agent>".
func apiKeyList(command *cobra.Command, flags *apiKeyFlags) module.Handler {
	return func(ctx context.Context, request module.Request) (result.Result, error) {
		agentName, err := exactlyOneArgument(command.Flags().Args(), "name the agent whose API keys to list",
			"choreo am agent list", "Run choreo am agent api-key list <agent>.")
		if err != nil {
			return result.Result{}, err
		}
		project, err := flags.resolve(request)
		if err != nil {
			return result.Result{}, err
		}
		client, err := clientFor(ctx, request)
		if err != nil {
			return result.Result{}, err
		}
		environment, err := apiKeyScope(ctx, client, request, project, agentName, flags.env)
		if err != nil {
			return result.Result{}, err
		}
		keys, err := listAPIKeys(ctx, client, request, project, agentName, environment)
		if err != nil {
			return result.Result{}, err
		}
		report := result.New(APIKeyListSchema).
			With("agent", "Agent", agentName).
			With("environment", "Environment", environment).
			With("count", "API keys", strconv.Itoa(len(keys))).
			WithColumn("name", "Name").
			WithColumn("key", "Key").
			WithColumn("status", "Status").
			WithColumn("created", "Created").
			WithColumn("expires", "Expires")
		for _, k := range keys {
			report = report.WithRow(k.Name, orDash(k.MaskedAPIKey), orDash(k.Status), orDash(k.CreatedAt),
				orDash(k.ExpiresAt))
		}
		scope := " --project " + project + " --env " + environment
		next := "Run choreo am agent api-key delete " + agentName + " <name>" + scope + " to revoke one."
		if len(keys) == 0 {
			next = "The agent has no API keys. Run choreo am agent api-key create " + agentName + scope +
				" --name <name> --key-file <path>."
		}
		return report.With(NextField, "Next", next), nil
	}
}

// apiKeyCreate answers "choreo am agent api-key create <agent>".
//
// The key is written to --key-file and nowhere else: no field, row or
// refusal carries it, so a coding agent that runs the command never sees it.
// The file is checked before the key is minted, so a bad path wastes no key;
// if the write still fails, the key is revoked again.
func apiKeyCreate(command *cobra.Command, flags *apiKeyCreateFlags) module.Handler {
	return func(ctx context.Context, request module.Request) (result.Result, error) {
		agentName, err := exactlyOneArgument(command.Flags().Args(), "name the agent to create an API key for",
			"choreo am agent list", "Run choreo am agent api-key create <agent> --name <name> --key-file <path>.")
		if err != nil {
			return result.Result{}, err
		}
		if !apiKeyName.MatchString(flags.name) {
			return result.Result{}, usageProblem("--name "+flags.name+" is not a key name AI & Agent Management "+
				"accepts", "Give --name lowercase letters and digits, words joined by - or _, such as ticket-intake.")
		}
		keyFile, err := freshKeyFile(flags.keyFile)
		if err != nil {
			return result.Result{}, err
		}
		project, err := flags.resolve(request)
		if err != nil {
			return result.Result{}, err
		}
		client, err := clientFor(ctx, request)
		if err != nil {
			return result.Result{}, err
		}
		environment, err := apiKeyScope(ctx, client, request, project, agentName, flags.env)
		if err != nil {
			return result.Result{}, err
		}
		scope := " --project " + project + " --env " + environment
		keys, err := listAPIKeys(ctx, client, request, project, agentName, environment)
		if err != nil {
			return result.Result{}, err
		}
		for _, k := range keys {
			if k.Name == flags.name {
				return result.Result{}, problem.New(problem.CategoryUsage, "am.api_key_exists",
					"the agent "+agentName+" already has an API key named "+flags.name).
					WithRecovery("Pick another --name, or run choreo am agent api-key delete " + agentName + " " +
						flags.name + scope + " first.")
			}
		}
		path := apiKeysPath(request, project, agentName, environment)
		var minted mintedKey
		if err := client.Post(ctx, path, map[string]string{"name": flags.name, "displayName": flags.name},
			&minted); err != nil {
			return result.Result{}, callFailed(err, "create an API key for the agent "+agentName+" in "+environment,
				request.Context.Endpoint, agentListRecovery(project))
		}
		if minted.APIKey == "" {
			return result.Result{}, problem.New(problem.CategoryProductService, "am.product_failed",
				"AI & Agent Management created the API key "+flags.name+" but returned no key").
				WithRecovery("Run choreo am agent api-key delete " + agentName + " " + flags.name + scope +
					" --yes, then create it again.")
		}
		if err := writeKeyFile(keyFile, minted.APIKey); err != nil {
			revoke := client.Delete(ctx, path+"/"+url.PathEscape(flags.name))
			recovery := "Check that you can write to " + filepath.Dir(keyFile) + ", then run the command again."
			if revoke != nil {
				recovery = "Run choreo am agent api-key delete " + agentName + " " + flags.name + scope +
					" --yes, check that you can write to " + filepath.Dir(keyFile) + ", then run the command again."
			}
			return result.Result{}, problem.New(problem.CategoryUsage, "am.key_file_unwritable",
				"the API key could not be written to "+keyFile+": "+err.Error()).WithRecovery(recovery)
		}
		ready := "yes"
		if minted.GatewayConnected != nil && !*minted.GatewayConnected {
			ready = "no: the gateway takes the key when it reconnects"
		}
		return result.New(APIKeyCreateSchema).
			With("agent", "Agent", agentName).
			With("environment", "Environment", environment).
			With("name", "Name", flags.name).
			With("keyFile", "Key file", keyFile).
			With("gatewayConnected", "Gateway has it", ready).
			With(NextField, "Next", "Send the key in X-API-Key to the agent's endpoint. Hand it on without "+
				"showing it, for example to an integration's secret: CHOREO_INTG_AGENT_API_KEY=\"$(cat "+keyFile+
				")\" choreo intg integration configurable update <integration> --env <environment> "+
				"--configurable <key> --secret-variable CHOREO_INTG_AGENT_API_KEY. Then delete "+keyFile+"."), nil
	}
}

// freshKeyFile is --key-file as an absolute path, refused when it is not
// given, already exists, or names a folder that does not exist.
func freshKeyFile(given string) (string, error) {
	if given == "" {
		return "", usageProblem("--key-file names no file",
			"Give --key-file a path that does not exist yet, outside the repository, such as /tmp/agent-key.")
	}
	path, err := filepath.Abs(given)
	if err != nil {
		return "", usageProblem("--key-file "+given+" is not a path", "Give --key-file a path such as /tmp/agent-key.")
	}
	if _, err := os.Lstat(path); err == nil {
		return "", problem.New(problem.CategoryUsage, "am.key_file_exists",
			"--key-file "+path+" already exists, and a key is never written over a file").
			WithRecovery("Give --key-file a path that does not exist yet, or delete " + path + " first.")
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", usageProblem("--key-file "+path+" cannot be checked: "+err.Error(),
			"Give --key-file a path in a folder you can write to.")
	}
	if info, err := os.Stat(filepath.Dir(path)); err != nil || !info.IsDir() {
		return "", usageProblem("--key-file "+path+" is in a folder that does not exist",
			"Create "+filepath.Dir(path)+" first, or give --key-file a path in a folder that exists.")
	}
	return path, nil
}

// writeKeyFile creates the file, refusing one that appeared since it was
// checked, and writes the key to it.
func writeKeyFile(path, key string) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, keyFileMode)
	if err != nil {
		return err
	}
	if _, err := file.WriteString(key); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return err
	}
	return file.Close()
}

// apiKeyDelete answers "choreo am agent api-key delete <agent> <name>",
// asking first unless --yes is given. Agent Manager accepts a revoke of a
// name the agent has no key by, so the name is found in the listing first.
func apiKeyDelete(command *cobra.Command, flags *apiKeyDeleteFlags) module.Handler {
	return func(ctx context.Context, request module.Request) (result.Result, error) {
		arguments := command.Flags().Args()
		if len(arguments) != 2 {
			return result.Result{}, usageProblem("name the agent and the API key to revoke",
				"Run choreo am agent api-key list <agent> to see the names, then choreo am agent api-key delete "+
					"<agent> <name>.")
		}
		agentName, name := arguments[0], arguments[1]
		project, err := flags.resolve(request)
		if err != nil {
			return result.Result{}, err
		}
		client, err := clientFor(ctx, request)
		if err != nil {
			return result.Result{}, err
		}
		environment, err := apiKeyScope(ctx, client, request, project, agentName, flags.env)
		if err != nil {
			return result.Result{}, err
		}
		scope := " --project " + project + " --env " + environment
		keys, err := listAPIKeys(ctx, client, request, project, agentName, environment)
		if err != nil {
			return result.Result{}, err
		}
		found := false
		for _, k := range keys {
			found = found || k.Name == name
		}
		if !found {
			return result.Result{}, problem.New(problem.CategoryUsage, "am.api_key_not_found",
				"the agent "+agentName+" has no API key named "+name).
				WithRecovery("Run choreo am agent api-key list " + agentName + scope + " to see its keys.")
		}
		if !flags.yes {
			if err := request.Prompt.Confirm(ctx, module.ConfirmRequest{Question: "Revoke the API key " + name +
				" of the agent " + agentName + " in " + environment + "? Callers using it are refused from then on."}); err != nil {
				return result.Result{}, err
			}
		}
		if err := client.Delete(ctx, apiKeysPath(request, project, agentName, environment)+"/"+
			url.PathEscape(name)); err != nil {
			return result.Result{}, callFailed(err, "revoke the API key "+name+" of the agent "+agentName,
				request.Context.Endpoint, agentListRecovery(project))
		}
		return result.New(APIKeyDeleteSchema).
			With("agent", "Agent", agentName).
			With("environment", "Environment", environment).
			With("name", "Name", name).
			With("revoked", "Revoked", "yes").
			With(NextField, "Next", "Run choreo am agent api-key list "+agentName+scope+" to see the keys left."), nil
	}
}
