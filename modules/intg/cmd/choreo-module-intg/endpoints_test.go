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
	"net/http"
	"strings"
	"testing"

	"github.com/wso2/wso2-cli/sdk/problem"
	"github.com/wso2/wso2-cli/sdk/testkit"
)

// orderAPIEndpoints is what the API answers for order-api's endpoints in
// development: api is public and its gateway exposure is enabled, metrics
// is visible to the project alone.
const orderAPIEndpoints = `{"endpoints":[
  {"name":"api","type":"HTTP","port":9090,"basePath":"/orders","visibility":["project","public"],
   "visibilityStatus":{"public":{"status":"ENABLED","url":"https://gw.example/orders-org/order-api/v1"},
     "organization":{"status":"DISABLED"}},
   "exposure":"public",
   "urls":{"internal":{"scheme":"http","host":"order-api-api.dp-orders.svc.cluster.local","port":9090,"path":"/orders"}},
   "resources":[]},
  {"name":"metrics","type":"HTTP","port":9797,"visibility":["project"],
   "visibilityStatus":{"public":{"status":"DISABLED"},"organization":{"status":"DISABLED"}},
   "exposure":"none",
   "urls":{"internal":{"scheme":"http","host":"order-api-metrics.dp-orders.svc.cluster.local","port":9797}},
   "resources":[]}]}`

func runEndpointList(t *testing.T, extra map[string]stubRoute, arguments ...string) (*platformStub, testkit.Outcome) {
	t.Helper()
	stub := newPlatformStub(t, deploymentRoutes(extra))
	return stub, run([]string{"integration", "endpoint", "list"}, arguments, stub.endpoint(), &testkit.Access{Token: "t"})
}

func TestEndpointListReportsEachEndpointsURLs(t *testing.T) {
	stub, outcome := runEndpointList(t, map[string]stubRoute{
		"GET /components/order-api/environments/development/endpoints?projectName=orders": {status: http.StatusOK, body: orderAPIEndpoints},
	}, "order-api", "--env", "Development")

	if outcome.Err != nil || outcome.Problem != nil {
		t.Fatalf("endpoint list failed: %v %v", outcome.Err, outcome.Problem)
	}
	if stub.path != basePath+"/components/order-api/environments/development/endpoints" || stub.query != "projectName=orders" {
		t.Errorf("last call = %s?%s, want the environment's ID and the integration's project", stub.path, stub.query)
	}
	if outcome.Result.Schema != EndpointsSchema || field(outcome, "integration") != "order-api" ||
		field(outcome, "environment") != "development" || field(outcome, "count") != "2" {
		t.Errorf("result = %+v", outcome.Result.Fields)
	}
	assertRow(t, outcome, 0, "api|HTTP|project, public|ENABLED|"+
		"http://order-api-api.dp-orders.svc.cluster.local:9090/orders|-|https://gw.example/orders-org/order-api/v1")
	assertRow(t, outcome, 1, "metrics|HTTP|project|-|http://order-api-metrics.dp-orders.svc.cluster.local:9797|-|-")
	next := field(outcome, NextField)
	if !strings.Contains(next, "https://gw.example/orders-org/order-api/v1") ||
		!strings.Contains(next, "--endpoint order-api/api") {
		t.Errorf("next = %q, want the public URL and how to link to api", next)
	}
}

// An exposure the gateway has not finished has no URL yet, so the next step
// is to read again, not to call it.
func TestEndpointListWhileTheGatewayExposesItSaysToReadAgain(t *testing.T) {
	_, outcome := runEndpointList(t, map[string]stubRoute{
		"/components/order-api/environments/development/endpoints": {status: http.StatusOK, body: `{"endpoints":[
		  {"name":"api","type":"HTTP","visibility":["project"],"exposure":"organization",
		   "visibilityStatus":{"public":{"status":"DISABLED"},"organization":{"status":"ENABLING"}},
		   "urls":{"internal":{"scheme":"http","host":"order-api-api.svc","port":80}}}]}`},
	}, "order-api", "--env", "development")

	assertRow(t, outcome, 0, "api|HTTP|project|ENABLING|http://order-api-api.svc|-|-")
	if next := field(outcome, NextField); !strings.Contains(next, "organization exposure of api is enabling") ||
		!strings.Contains(next, "choreo intg integration endpoint list order-api --env development") {
		t.Errorf("next = %q, want it to say the exposure is under way and to read again", next)
	}
}

func TestEndpointListWhereNothingIsDeployedNamesHowToGetItThere(t *testing.T) {
	_, outcome := runEndpointList(t, map[string]stubRoute{
		"/components/order-api/environments/production/endpoints": {status: http.StatusNotFound,
			body: `{"message":"no deployment found for this component in the given environment"}`},
	}, "order-api", "--env", "production")

	if outcome.Err != nil || outcome.Problem != nil {
		t.Fatalf("endpoint list failed: %v %v", outcome.Err, outcome.Problem)
	}
	if field(outcome, "count") != "0" || len(outcome.Result.Rows) != 0 {
		t.Errorf("result = %+v, want no endpoints", outcome.Result)
	}
	if next := field(outcome, NextField); !strings.Contains(next, "choreo intg integration promote order-api") {
		t.Errorf("next = %q, want it to name integration promote", next)
	}
}

func TestEndpointListReportsARefusedRead(t *testing.T) {
	_, outcome := runEndpointList(t, map[string]stubRoute{
		"/components/order-api/environments/development/endpoints": {status: http.StatusForbidden,
			body: `{"message":"insufficient scope"}`},
	}, "order-api", "--env", "development")

	assertProblem(t, outcome, "intg.not_authorized", problem.CategoryAuthPolicy)
}

func TestEndpointURLLeavesOutTheSchemesDefaultPort(t *testing.T) {
	cases := map[string]*endpointURL{
		"https://gw.example/v1": {Scheme: "https", Host: "gw.example", Port: 443, Path: "/v1"},
		"http://svc:8080":       {Scheme: "http", Host: "svc", Port: 8080},
		"http://svc/p":          {Host: "svc", Path: "/p"},
		"":                      {Scheme: "http", Port: 80},
	}
	for want, u := range cases {
		if got := u.String(); got != want {
			t.Errorf("%+v = %q, want %q", *u, got, want)
		}
	}
	var none *endpointURL
	if none.String() != "" {
		t.Errorf("a missing URL = %q, want empty", none.String())
	}
}
