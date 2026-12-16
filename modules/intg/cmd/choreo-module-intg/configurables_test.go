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
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/wso2/wso2-cli/sdk/problem"
	"github.com/wso2/wso2-cli/sdk/testkit"
)

// orderAPISchema is order-api's Ballerina config schema as the route answers
// it: its own module declares apiKey (required) and units, a submodule
// declares retries, and the runtime's log module declares level.
var orderAPISchema = base64.StdEncoding.EncodeToString([]byte(`{"type":"object","requiredLevel":3,"properties":{
  "wso2":{"type":"object","properties":{
    "order_api":{"type":"object","required":["apiKey"],"properties":{
      "apiKey":{"type":"string","description":""},
      "units":{"type":"string","description":""},
      "util":{"type":"object","properties":{"retries":{"type":"integer","description":""}}}}}}},
  "ballerina":{"type":"object","properties":{
    "log":{"type":"object","properties":{"level":{"type":"string","description":""}}}}}}}`))

const configSchemaRoute = "/components/order-api/environments/development/config-schema"

// configRoutes is order-api deployed in development, with units stored as
// metric and a secret stored for a key its build no longer declares.
func configRoutes(extra map[string]stubRoute) map[string]stubRoute {
	routes := map[string]stubRoute{
		"GET " + configSchemaRoute: {status: http.StatusOK, body: `{"jsonSchema":"` + orderAPISchema + `",
		  "configurations":[{"key":"wso2.order_api.units","values":[{"value":"metric"}],"isSet":true},
		                    {"key":"wso2.order_api.oldToken","values":[{"value":""}],"isSet":true,"isSensitive":true}]}`},
		"POST " + configSchemaRoute: {status: http.StatusOK, body: `{"configurations":[
		  {"key":"wso2.order_api.apiKey","values":[{"value":""}],"isSet":true,"isSensitive":true}]}`},
	}
	for path, route := range extra {
		routes[path] = route
	}
	return deploymentRoutes(routes)
}

func runConfigurable(action string, arguments ...string) func(endpoint string) testkit.Outcome {
	return func(endpoint string) testkit.Outcome {
		return run([]string{"integration", "configurable", action}, append(arguments, "--project", "orders"),
			endpoint, &testkit.Access{Token: "t"})
	}
}

// --- configurable list ------------------------------------------------------

func TestConfigurableListReportsTheIntegrationsOwnConfigurablesAndTheirValues(t *testing.T) {
	stub := newPlatformStub(t, configRoutes(nil))

	outcome := runConfigurable("list", "order-api", "--env", "development")(stub.endpoint())

	if outcome.Err != nil || outcome.Problem != nil {
		t.Fatalf("configurable list failed: %v %v", outcome.Err, outcome.Problem)
	}
	if outcome.Result.Schema != ConfigurablesSchema {
		t.Errorf("schema = %q, want %q", outcome.Result.Schema, ConfigurablesSchema)
	}
	assertColumns(t, outcome, "configurable", "type", "required", "secret", "value")
	// The runtime's log level has no value, so it is left out; the secret
	// stored for a key no longer declared still shows, without its value.
	if len(outcome.Result.Rows) != 4 {
		t.Fatalf("rows = %v, want 4", outcome.Result.Rows)
	}
	assertRow(t, outcome, 0, "wso2.order_api.apiKey|string|yes|no|-")
	assertRow(t, outcome, 1, "wso2.order_api.units|string|no|no|metric")
	assertRow(t, outcome, 2, "wso2.order_api.util.retries|integer|no|no|-")
	assertRow(t, outcome, 3, "wso2.order_api.oldToken|not declared|-|yes|(secret, set)")
	if next := field(outcome, NextField); !strings.Contains(next,
		"configurable update order-api --env development --configurable wso2.order_api.apiKey") {
		t.Errorf("next = %q, want it to name the required configurable with no value", next)
	}
	if stub.query != "projectName=orders" {
		t.Errorf("query = %q, want projectName=orders", stub.query)
	}
}

func TestConfigurableListWithNoBuildNamesTheBuild(t *testing.T) {
	stub := newPlatformStub(t, configRoutes(map[string]stubRoute{
		"GET " + configSchemaRoute: {status: http.StatusNotFound, body: `{"error":"config schema not found"}`},
	}))

	outcome := runConfigurable("list", "order-api", "--env", "development")(stub.endpoint())

	assertProblem(t, outcome, "intg.configurables_unknown", problem.CategoryUsage)
	if !strings.Contains(outcome.Problem.Recovery, "choreo intg integration build run order-api --wait") {
		t.Errorf("recovery = %q, want it to name build run", outcome.Problem.Recovery)
	}
}

// --- configurable update ----------------------------------------------------

// sentConfiguration is the one configuration an update sent.
func sentConfiguration(t *testing.T, stub *platformStub) (key, value string, sensitive bool) {
	t.Helper()
	if stub.write != "POST "+basePath+configSchemaRoute+"?projectName=orders" {
		t.Fatalf("write = %q, want the config-schema save", stub.write)
	}
	var sent struct {
		Configurations []struct {
			Key    string `json:"key"`
			Values []struct {
				Value string `json:"value"`
			} `json:"values"`
			IsSensitive bool `json:"isSensitive"`
		} `json:"configurations"`
	}
	if err := json.Unmarshal(stub.written, &sent); err != nil || len(sent.Configurations) != 1 ||
		len(sent.Configurations[0].Values) != 1 {
		t.Fatalf("sent %s, want one configuration with one value", stub.written)
	}
	c := sent.Configurations[0]
	return c.Key, c.Values[0].Value, c.IsSensitive
}

func TestConfigurableUpdateSendsAPlainValue(t *testing.T) {
	stub := newPlatformStub(t, configRoutes(map[string]stubRoute{
		"POST " + configSchemaRoute: {status: http.StatusOK, body: `{"configurations":[
		  {"key":"wso2.order_api.units","values":[{"value":"imperial"}],"isSet":true}]}`},
	}))

	outcome := runConfigurable("update", "order-api", "--env", "development", "--configurable", "wso2.order_api.units",
		"--value", "imperial")(stub.endpoint())

	if outcome.Err != nil || outcome.Problem != nil {
		t.Fatalf("configurable update failed: %v %v", outcome.Err, outcome.Problem)
	}
	key, value, sensitive := sentConfiguration(t, stub)
	if key != "wso2.order_api.units" || value != "imperial" || sensitive {
		t.Errorf("sent %s=%s sensitive=%v", key, value, sensitive)
	}
	if outcome.Result.Schema != ConfigurableSchema || field(outcome, "secret") != "no" ||
		field(outcome, "status") != "restarting" {
		t.Errorf("result = %+v", outcome.Result.Fields)
	}
	if next := field(outcome, NextField); !strings.Contains(next,
		"choreo intg integration deployment show order-api --env development") {
		t.Errorf("next = %q, want it to name deployment show", next)
	}
}

func TestConfigurableUpdateSendsASecretFromItsVariableAndNeverReportsIt(t *testing.T) {
	t.Setenv("CHOREO_INTG_ORDER_KEY", " s3cr3t-value \n")
	stub := newPlatformStub(t, configRoutes(nil))

	outcome := runConfigurable("update", "order-api", "--env", "development", "--configurable", "wso2.order_api.apiKey",
		"--secret-variable", "CHOREO_INTG_ORDER_KEY")(stub.endpoint())

	if outcome.Err != nil || outcome.Problem != nil {
		t.Fatalf("configurable update failed: %v %v", outcome.Err, outcome.Problem)
	}
	key, value, sensitive := sentConfiguration(t, stub)
	if key != "wso2.order_api.apiKey" || value != "s3cr3t-value" || !sensitive {
		t.Errorf("sent %s sensitive=%v, want the trimmed value as a secret", key, sensitive)
	}
	if field(outcome, "secret") != "yes" {
		t.Errorf("secret = %q, want yes", field(outcome, "secret"))
	}
	encoded, _ := json.Marshal(outcome.Result)
	if strings.Contains(string(encoded), "s3cr3t") {
		t.Errorf("the result carries the secret: %s", encoded)
	}
}

func TestConfigurableUpdateReportsAKeyThatStaysSecret(t *testing.T) {
	stub := newPlatformStub(t, configRoutes(nil))

	outcome := runConfigurable("update", "order-api", "--env", "development", "--configurable", "wso2.order_api.apiKey",
		"--value", "plain")(stub.endpoint())

	if outcome.Err != nil || outcome.Problem != nil {
		t.Fatalf("configurable update failed: %v %v", outcome.Err, outcome.Problem)
	}
	if _, _, sensitive := sentConfiguration(t, stub); sensitive {
		t.Error("a --value was sent as a secret")
	}
	if field(outcome, "secret") != "yes" {
		t.Errorf("secret = %q, want yes: the platform keeps a secret key secret", field(outcome, "secret"))
	}
}

func TestConfigurableUpdateRefusesASecretVariableItCannotRead(t *testing.T) {
	t.Setenv("ORDER_KEY", "s3cr3t-value")
	t.Setenv("CHOREO_INTG_EMPTY", "  ")
	for variable, code := range map[string]string{
		"ORDER_KEY":           "intg.secret_variable_namespace",
		"CHOREO_INTG_":        "intg.secret_variable_namespace",
		"CHOREO_INTG_EMPTY":   "intg.secret_variable_unset",
		"CHOREO_INTG_MISSING": "intg.secret_variable_unset",
	} {
		stub := newPlatformStub(t, configRoutes(nil))

		outcome := runConfigurable("update", "order-api", "--env", "development", "--configurable", "wso2.order_api.apiKey",
			"--secret-variable", variable)(stub.endpoint())

		assertProblem(t, outcome, code, problem.CategoryUsage)
		if strings.Contains(outcome.Problem.Message+outcome.Problem.Recovery, "s3cr3t") {
			t.Errorf("%s: the refusal carries the value", variable)
		}
		if stub.calls != 0 {
			t.Errorf("%s: a refused command reached the API (%v)", variable, stub.paths)
		}
	}
}

func TestConfigurableUpdateTakesExactlyOneValue(t *testing.T) {
	t.Setenv("CHOREO_INTG_ORDER_KEY", "s3cr3t-value")
	for name, arguments := range map[string][]string{
		"neither":     nil,
		"both":        {"--value", "x", "--secret-variable", "CHOREO_INTG_ORDER_KEY"},
		"empty value": {"--value", ""},
	} {
		stub := newPlatformStub(t, configRoutes(nil))

		outcome := runConfigurable("update", append([]string{"order-api", "--env", "development",
			"--configurable", "wso2.order_api.apiKey"}, arguments...)...)(stub.endpoint())

		assertProblem(t, outcome, "intg.invalid_argument", problem.CategoryUsage)
		if stub.calls != 0 {
			t.Errorf("%s: a refused command reached the API (%v)", name, stub.paths)
		}
	}
}

func TestConfigurableUpdateRefusesAKeyThatIsNotDotted(t *testing.T) {
	stub := newPlatformStub(t, configRoutes(nil))

	outcome := runConfigurable("update", "order-api", "--env", "development", "--configurable", "apiKey",
		"--value", "x")(stub.endpoint())

	assertProblem(t, outcome, "intg.invalid_argument", problem.CategoryUsage)
	if stub.calls != 0 {
		t.Errorf("a refused command reached the API (%v)", stub.paths)
	}
}

func TestConfigurableUpdateRefusesAKeyTheBuildDoesNotDeclare(t *testing.T) {
	stub := newPlatformStub(t, configRoutes(nil))

	outcome := runConfigurable("update", "order-api", "--env", "development", "--configurable", "wso2.order_api.apikey",
		"--value", "x")(stub.endpoint())

	assertProblem(t, outcome, "intg.configurable_not_found", problem.CategoryUsage)
	if !strings.Contains(outcome.Problem.Recovery, "configurable list order-api --env development") {
		t.Errorf("recovery = %q, want it to name configurable list", outcome.Problem.Recovery)
	}
	assertNoWrite(t, stub)
}

func TestConfigurableUpdateWhereNothingIsDeployedNamesTheDeploy(t *testing.T) {
	stub := newPlatformStub(t, configRoutes(nil))

	outcome := runConfigurable("update", "order-api", "--env", "production", "--configurable", "wso2.order_api.units",
		"--value", "metric")(stub.endpoint())

	assertProblem(t, outcome, "intg.not_deployed", problem.CategoryUsage)
	if !strings.Contains(outcome.Problem.Recovery, "choreo intg integration deploy order-api --env production") {
		t.Errorf("recovery = %q, want it to name the deploy", outcome.Problem.Recovery)
	}
	assertNoWrite(t, stub)
}
