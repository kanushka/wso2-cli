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
	"encoding/base64"
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/wso2/wso2-cli/modules/intg/internal/platform"
	"github.com/wso2/wso2-cli/sdk/module"
	"github.com/wso2/wso2-cli/sdk/problem"
	"github.com/wso2/wso2-cli/sdk/result"
)

// A configurable is a value a Ballerina integration declares with
// "configurable" and reads at start-up. Its key is dotted,
// <org>.<module>.<name>, the form link create's --configurable takes. Values
// are per environment. A plain value reaches the integration in its mounted
// Config.toml; a secret one is kept in the platform's secret store and reaches
// it as a BAL_CONFIG_VAR_* secret reference, and is never read back.

// ConfigurablesSchema identifies what configurable list reports.
const ConfigurablesSchema = "intg.configurables/v1"

// ConfigurableSchema identifies what configurable update reports.
const ConfigurableSchema = "intg.configurable/v1"

// secretVariablePrefix is what the variable --secret-variable names must
// start with: the shell passes a module only its own namespace's variables.
const secretVariablePrefix = "CHOREO_INTG_"

// libraryOrgs are the Ballerina organizations whose configurables are the
// runtime's settings rather than the integration's own, as the console
// counts them.
var libraryOrgs = []string{"ballerina", "ballerinax", "ballerinai"}

// configSchemaAnswer is the part of the config-schema route's answer these
// commands read.
type configSchemaAnswer struct {
	// JSONSchema is the build's Ballerina config schema, base64-encoded; empty
	// for an integration that declares no configurables.
	JSONSchema     string       `json:"jsonSchema"`
	Configurations []configItem `json:"configurations"`
}

// configItem is one stored value. A secret one is answered with an empty
// value.
type configItem struct {
	Key    string `json:"key"`
	Values []struct {
		Value string `json:"value"`
	} `json:"values"`
	IsSensitive bool `json:"isSensitive"`
	IsSet       bool `json:"isSet"`
	IsManaged   bool `json:"isManaged"`
}

func (c configItem) value() string {
	if len(c.Values) == 0 {
		return ""
	}
	return c.Values[0].Value
}

// schemaNode is one node of a Ballerina config schema.
type schemaNode struct {
	Type          string                `json:"type"`
	Description   *string               `json:"description"`
	Name          *string               `json:"name"`
	Properties    map[string]schemaNode `json:"properties"`
	Required      []string              `json:"required"`
	RequiredLevel int                   `json:"requiredLevel"`
}

// isModule reports whether a node is a module's rather than a configurable's:
// it has neither the description every configurable gets nor the name a
// record type gets.
func (n schemaNode) isModule() bool {
	return n.Type == "object" && len(n.Properties) > 0 && n.Description == nil && n.Name == nil
}

// declared is one configurable a build declares.
type declared struct {
	key      string
	kind     string
	required bool
	library  bool
}

// declaredConfigurables reads the configurables encoded, the config-schema
// route's jsonSchema, declares, sorted by key. The schema nests the
// configurables requiredLevel deep, under <org> and <module>; a submodule's
// sit one level further down, which this follows as the console does.
func declaredConfigurables(encoded string) ([]declared, error) {
	if encoded == "" {
		return nil, nil
	}
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, err
	}
	var root schemaNode
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, err
	}
	var found []declared
	for _, at := range nodesAtLevel(root, max(root.RequiredLevel, 1), 1, "") {
		for name, child := range at.node.Properties {
			key := name
			if at.path != "" {
				key = at.path + "." + name
			}
			org, _, _ := strings.Cut(key, ".")
			found = append(found, declared{key: key, kind: child.Type,
				required: slices.Contains(at.node.Required, name), library: slices.Contains(libraryOrgs, org)})
		}
	}
	slices.SortFunc(found, func(a, b declared) int { return strings.Compare(a.key, b.key) })
	return found, nil
}

type nodeAt struct {
	node schemaNode
	path string
}

func nodesAtLevel(node schemaNode, target, level int, path string) []nodeAt {
	if level == target {
		return splitModules(node, path)
	}
	var found []nodeAt
	for _, name := range slices.Sorted(maps.Keys(node.Properties)) {
		next := name
		if path != "" {
			next = path + "." + name
		}
		found = append(found, nodesAtLevel(node.Properties[name], target, level+1, next)...)
	}
	return found
}

// splitModules separates a package's root module's configurables from its
// submodules', each of which becomes a node of its own one dot further down.
func splitModules(node schemaNode, path string) []nodeAt {
	own := schemaNode{Required: node.Required, Properties: map[string]schemaNode{}}
	var submodules []nodeAt
	for _, name := range slices.Sorted(maps.Keys(node.Properties)) {
		child := node.Properties[name]
		if child.isModule() {
			submodules = append(submodules, nodeAt{child, path + "." + name})
			continue
		}
		own.Properties[name] = child
	}
	return append([]nodeAt{{own, path}}, submodules...)
}

func configSchemaPath(integrationID, environmentID, project string) string {
	return withProject(integrationPath(integrationID)+"/environments/"+url.PathEscape(environmentID)+
		"/config-schema", project)
}

// readConfigurables reads what integrationID declares and what is stored for
// it in environmentID.
func readConfigurables(ctx context.Context, client platform.Client, integrationID, named, environmentID, project,
	endpoint string) ([]declared, []configItem, error) {
	// The route reads the build the environment runs, as the links routes do.
	client = linkClient(client)
	var answer configSchemaAnswer
	if err := client.Get(ctx, configSchemaPath(integrationID, environmentID, project), &answer); err != nil {
		if _, ok := refusal(err, http.StatusNotFound); ok {
			return nil, nil, problem.New(problem.CategoryUsage, "intg.configurables_unknown",
				"the integration "+integrationID+" has no succeeded build to read its configurables from").
				WithRecovery("Run choreo intg integration build run " + named + " --wait, then run this command again.")
		}
		return nil, nil, callFailedNaming(err, "read the configurables of "+integrationID+" in "+environmentID,
			endpoint, integrationListRecovery(project))
	}
	found, err := declaredConfigurables(answer.JSONSchema)
	if err != nil {
		return nil, nil, problem.New(problem.CategoryProductService, "intg.call_failed",
			"Choreo Integration answered with a config schema for "+integrationID+" this command cannot read").
			WithRecovery("Report this to the Integration team.")
	}
	return found, answer.Configurations, nil
}

// configurableList answers "choreo intg integration configurable list
// <integration> --env <environment>".
//
// It lists the integration's own configurables, not the runtime's settings,
// each with what is stored for it in the environment: a plain value as it is,
// a secret only as set. A stored value the build no longer declares still
// shows.
func configurableList(command *cobra.Command, flags *integrationEnvironmentFlags) module.Handler {
	return func(ctx context.Context, request module.Request) (result.Result, error) {
		resolved, client, env, err := resolvedEnvironmentFor(ctx, command, request, flags,
			"name the integration whose configurables to list",
			"Run choreo intg integration configurable list <integration> --env <environment>.")
		if err != nil {
			return result.Result{}, err
		}
		integrationID, project := resolved.ID, resolved.Project
		named := integrationRef(resolved, request)
		found, stored, err := readConfigurables(ctx, client, integrationID, named, env.ID, project,
			request.Context.Endpoint)
		if err != nil {
			return result.Result{}, err
		}
		values := map[string]configItem{}
		for _, item := range stored {
			if !item.IsManaged {
				values[item.Key] = item
			}
		}

		report := result.New(ConfigurablesSchema).
			WithColumn("configurable", "Configurable").
			WithColumn("type", "Type").
			WithColumn("required", "Required").
			WithColumn("secret", "Secret").
			WithColumn("value", "Value")
		rows := 0
		var unset string
		for _, d := range found {
			item, set := values[d.key]
			delete(values, d.key)
			if d.library && !set {
				continue
			}
			if d.required && !set && unset == "" {
				unset = d.key
			}
			report = report.WithRow(d.key, orDash(d.kind), yesNo(d.required), yesNo(item.IsSensitive), shown(item, set))
			rows++
		}
		for _, key := range slices.Sorted(maps.Keys(values)) {
			item := values[key]
			report = report.WithRow(key, "not declared", "-", yesNo(item.IsSensitive), shown(item, true))
			rows++
		}

		next := "Run choreo intg integration configurable update " + named + " --env " + env.ID +
			" --configurable <key> --value <value> to set one; --secret-variable <variable> instead of --value keeps it secret."
		switch {
		case unset != "":
			next = "The required configurable " + unset + " has no value. Run choreo intg integration configurable " +
				"update " + named + " --env " + env.ID + " --configurable " + unset +
				" --value <value>, or --secret-variable <variable> for a secret."
		case rows == 0:
			next = "It declares no configurables. Run choreo intg integration deployment show " + named + " --env " +
				env.ID + " to see what it runs."
		}
		return report.
			With("integration", "Integration", integrationID).
			With("environment", "Environment", env.ID).
			With("count", "Configurables", strconv.Itoa(rows)).
			With(NextField, "Next", next), nil
	}
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// shown is what a listing reports of a stored value: never a secret's.
func shown(item configItem, set bool) string {
	switch {
	case !set:
		return "-"
	case item.IsSensitive:
		return "(secret, set)"
	default:
		return item.value()
	}
}

// configurableUpdateFlags are the options of "choreo intg integration
// configurable update".
type configurableUpdateFlags struct {
	integrationEnvironmentFlags
	key            string
	value          string
	secretVariable string
	waitFlags
}

func (f *configurableUpdateFlags) bind(command *cobra.Command) {
	flags := command.Flags()
	flags.StringVar(&f.env, "env", "",
		"The environment whose value to change; choreo intg environment list shows the ids.")
	f.projectFlag.bind(command, integrationProjectUsage)
	flags.StringVar(&f.key, "configurable", "",
		"The configurable, by its dotted key, such as wso2.weather_api.apiKey; "+
			"choreo intg integration configurable list shows them.")
	flags.StringVar(&f.value, "value", "", "The value to give it, stored as plain text. Not for secrets.")
	flags.StringVar(&f.secretVariable, "secret-variable", "",
		"The environment variable holding a secret value to give it, stored as a secret. "+
			"Its name starts with "+secretVariablePrefix+".")
	f.waitFlags.bind(command, "the integration is running again with the new value")
}

// secretFrom reads the value --secret-variable names. No refusal carries the
// value.
func secretFrom(variable string) (string, error) {
	if !strings.HasPrefix(variable, secretVariablePrefix) || variable == secretVariablePrefix {
		return "", problem.New(problem.CategoryUsage, "intg.secret_variable_namespace",
			"--secret-variable names "+variable+", and this module can only read variables whose names start "+
				"with "+secretVariablePrefix).
			WithRecovery("Export the value as " + secretVariablePrefix + "<NAME>, such as " +
				secretVariablePrefix + "WEATHER_API_KEY, and pass that name to --secret-variable.")
	}
	value, _ := os.LookupEnv(variable)
	if strings.TrimSpace(value) == "" {
		return "", problem.New(problem.CategoryUsage, "intg.secret_variable_unset",
			"the variable "+variable+" is not set in this shell, so there is no value to give the configurable").
			WithRecovery("Export it in this terminal, export " + variable + "=<value> (on Windows, " +
				"$env:" + variable + " = \"<value>\"), then run this command again.")
	}
	return strings.TrimSpace(value), nil
}

// validKey checks a --configurable is a dotted <org>.<module>.<name>.
func validKey(key string) error {
	parts := strings.Split(key, ".")
	if len(parts) < 3 || slices.Contains(parts, "") {
		return usageProblem("--configurable "+key+" is not a configurable key",
			"Give the configurable's dotted key, <org>.<module>.<name>, such as wso2.weather_api.apiKey; "+
				"choreo intg integration configurable list <integration> --env <environment> shows them.")
	}
	return nil
}

// configurableUpdate answers "choreo intg integration configurable update
// <integration> --env <environment> --configurable <key> (--value <value> |
// --secret-variable <variable>)".
//
// It changes one value and leaves the others as they are. A value from
// --secret-variable is stored as a secret; a key once stored as a secret
// stays one. The platform restarts the integration in that environment to
// apply it, so it is refused where the integration is not deployed: no
// deploy there would pick the value up.
func configurableUpdate(command *cobra.Command, flags *configurableUpdateFlags) module.Handler {
	return func(ctx context.Context, request module.Request) (result.Result, error) {
		recovery := "Run choreo intg integration configurable update <integration> --env <environment> " +
			"--configurable <key> --value <value>, or --secret-variable <variable> instead of --value for a secret."
		if err := flags.validate(); err != nil {
			return result.Result{}, err
		}
		if err := validKey(flags.key); err != nil {
			return result.Result{}, err
		}
		givenValue := command.Flags().Changed("value")
		givenSecret := command.Flags().Changed("secret-variable")
		if givenValue == givenSecret {
			return result.Result{}, usageProblem("give one of --value and --secret-variable", recovery)
		}
		value, secret := flags.value, givenSecret
		if givenValue && strings.TrimSpace(value) == "" {
			return result.Result{}, usageProblem("--value is empty", "Give the value to set. "+
				"An empty value would remove the one stored, which this command does not do.")
		}
		if secret {
			var err error
			if value, err = secretFrom(flags.secretVariable); err != nil {
				return result.Result{}, err
			}
		}

		resolved, client, env, err := resolvedEnvironmentFor(ctx, command, request, &flags.integrationEnvironmentFlags,
			"name the integration whose configurable to update", recovery)
		if err != nil {
			return result.Result{}, err
		}
		integrationID, project := resolved.ID, resolved.Project
		named := integrationRef(resolved, request)
		endpoint := request.Context.Endpoint
		running, err := currentDeployment(ctx, client, integrationID, env.ID, endpoint)
		if err != nil {
			return result.Result{}, err
		}
		if !running.deployed() {
			return result.Result{}, problem.New(problem.CategoryUsage, "intg.not_deployed",
				"the integration "+integrationID+" is not deployed in "+env.ID+", and a value set there before "+
					"its first deploy does not reach it").
				WithRecovery("Run " + deployCommand(ctx, client, integrationID, named, env.ID, endpoint) +
					" --wait, then run this command again.")
		}
		found, stored, err := readConfigurables(ctx, client, integrationID, named, env.ID, project, endpoint)
		if err != nil {
			return result.Result{}, err
		}
		if !slices.ContainsFunc(found, func(d declared) bool { return d.key == flags.key }) {
			return result.Result{}, problem.New(problem.CategoryUsage, "intg.configurable_not_found",
				"the integration "+integrationID+" declares no configurable "+flags.key).
				WithRecovery("Run choreo intg integration configurable list " + named + " --env " + env.ID +
					" to see the keys it declares.")
		}
		for _, item := range stored {
			if item.Key == flags.key && item.IsManaged {
				return result.Result{}, usageProblem("the platform sets "+flags.key+" itself",
					"Leave it as it is.")
			}
		}

		body := map[string]any{"configurations": []map[string]any{{
			"key":         flags.key,
			"values":      []map[string]string{{"value": value}},
			"isSensitive": secret,
		}}}
		var saved configSchemaAnswer
		if err := linkClient(client).Post(ctx, configSchemaPath(integrationID, env.ID, project), body, &saved); err != nil {
			return result.Result{}, callFailedNaming(err, "update the configurable "+flags.key+" of "+integrationID+
				" in "+env.ID, endpoint, integrationListRecovery(project))
		}
		secretNow := secret
		for _, item := range saved.Configurations {
			if item.Key == flags.key {
				secretNow = item.IsSensitive
			}
		}

		status := "restarting"
		next := "Run choreo intg integration deployment show " + named + " --env " + env.ID +
			" to see it running again with the new value."
		if flags.wait {
			after, seen, err := waitForRestart(ctx, client, integrationID, named, env.ID, running.Status == "ACTIVE",
				flags.timeout, endpoint)
			if err != nil {
				return result.Result{}, err
			}
			status = after.Status
			next = "Run choreo intg integration logs " + named + " --env " + env.ID + " to see what it does."
			if !seen {
				next = "It read ACTIVE throughout, and no restart was seen within " + restartGrace.String() +
					"; run choreo intg integration deployment show " + named + " --env " + env.ID + " to check it."
			}
		}
		return result.New(ConfigurableSchema).
			With("integration", "Integration", integrationID).
			With("environment", "Environment", env.ID).
			With("configurable", "Configurable", flags.key).
			With("secret", "Secret", yesNo(secretNow)).
			With("status", "Status", status).
			With(NextField, "Next", next), nil
	}
}
