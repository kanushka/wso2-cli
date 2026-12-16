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
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/wso2/wso2-cli/sdk/problem"
	"github.com/wso2/wso2-cli/sdk/testkit"
)

// fakeGitHub stands in for github.com in every test, so no test reaches the
// network. Every repository is public unless a test marks it private.
var fakeGitHub = struct {
	sync.Mutex
	private  map[string]bool
	probes   []string
	presents []string
}{private: map[string]bool{}}

func TestMain(m *testing.M) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fakeGitHub.Lock()
		defer fakeGitHub.Unlock()
		fakeGitHub.probes = append(fakeGitHub.probes, r.URL.Path+"?"+r.URL.RawQuery)
		fakeGitHub.presents = append(fakeGitHub.presents, r.Header.Get("Authorization"))
		repository := strings.TrimSuffix(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/"), "/info/refs"), ".git")
		if fakeGitHub.private[repository] {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	githubURL = server.URL
	code := m.Run()
	server.Close()
	os.Exit(code)
}

// markPrivate makes owner/name private on the fake GitHub for one test.
func markPrivate(t *testing.T, repository string) {
	t.Helper()
	fakeGitHub.Lock()
	fakeGitHub.private[repository] = true
	fakeGitHub.probes, fakeGitHub.presents = nil, nil
	fakeGitHub.Unlock()
	t.Cleanup(func() {
		fakeGitHub.Lock()
		delete(fakeGitHub.private, repository)
		fakeGitHub.Unlock()
	})
}

func TestParseGitHubRepositoryReadsOnlyGitHubCloneURLs(t *testing.T) {
	for raw, want := range map[string]githubRepository{
		"https://github.com/acme/orders":       {"acme", "orders"},
		"https://github.com/acme/orders.git":   {"acme", "orders"},
		"https://github.com/acme/orders/":      {"acme", "orders"},
		"https://GitHub.com/Acme/Orders.git":   {"Acme", "Orders"},
		"https://github.com/acme/orders.git/x": {},
		"https://gitlab.com/acme/orders":       {},
		"http://github.com/acme/orders":        {},
		"https://user@github.com/acme/orders":  {},
		"https://github.com/acme":              {},
		"https://github.com/acme/.git":         {},
	} {
		got, ok := parseGitHubRepository(raw)
		if ok != (want != githubRepository{}) || got != want {
			t.Errorf("parseGitHubRepository(%q) = %+v, %v; want %+v", raw, got, ok, want)
		}
	}
}

// A public repository is created as before: no installation lookup and no
// githubApp in the body.
func TestIntegrationCreateFromAPublicRepositorySendsNoGitHubApp(t *testing.T) {
	stub := newPlatformStub(t, map[string]stubRoute{"POST /projects/orders/components": {status: http.StatusCreated, body: `{"id":"order-api"}`}})

	outcome := run([]string{"integration", "create"}, createArguments(), stub.endpoint(), &testkit.Access{Token: "t"})

	if outcome.Err != nil || outcome.Problem != nil {
		t.Fatalf("integration create failed: %v %v", outcome.Err, outcome.Problem)
	}
	if _, sent := decodeBody(t, stub.body)["githubApp"]; sent {
		t.Error("a public repository's create sent githubApp")
	}
	if len(stub.paths) != 1 {
		t.Errorf("calls = %v, want the create alone", stub.paths)
	}
}

// A private repository is bound to the installation on its owner, found
// case-insensitively, and the probe carries no credentials.
func TestIntegrationCreateFromAPrivateRepositorySendsTheOwnersInstallation(t *testing.T) {
	markPrivate(t, "acme/orders-integrations")
	stub := newPlatformStub(t, map[string]stubRoute{
		"GET /git/github/installations":    {status: http.StatusOK, body: `{"items":[{"installationId":7,"githubAccount":"someone"},{"installationId":42,"githubAccount":"ACME"}]}`},
		"POST /projects/orders/components": {status: http.StatusCreated, body: `{"id":"order-api","projectId":"orders"}`},
	})

	outcome := run([]string{"integration", "create"}, createArguments(), stub.endpoint(), &testkit.Access{Token: "t"})

	if outcome.Err != nil || outcome.Problem != nil {
		t.Fatalf("integration create failed: %v %v", outcome.Err, outcome.Problem)
	}
	app, _ := decodeBody(t, stub.body)["githubApp"].(map[string]any)
	if app["installationId"] != float64(42) || app["owner"] != "acme" || app["repo"] != "orders-integrations" {
		t.Errorf("githubApp = %v, want installation 42 for acme/orders-integrations", app)
	}
	fakeGitHub.Lock()
	defer fakeGitHub.Unlock()
	if len(fakeGitHub.probes) != 1 || fakeGitHub.probes[0] != "/acme/orders-integrations.git/info/refs?service=git-upload-pack" {
		t.Errorf("GitHub was asked %v, want one anonymous info/refs", fakeGitHub.probes)
	}
	if fakeGitHub.presents[0] != "" {
		t.Error("the visibility probe presented credentials")
	}
}

// With no installation on the owner nothing is created, and the user is sent
// to choreo github connect.
func TestIntegrationCreateFromAPrivateRepositoryWithoutAnInstallationCreatesNothing(t *testing.T) {
	markPrivate(t, "acme/orders-integrations")
	stub := newPlatformStub(t, map[string]stubRoute{
		"GET /git/github/installations": {status: http.StatusOK, body: `{"items":[{"installationId":7,"githubAccount":"someone"}]}`},
	})

	outcome := run([]string{"integration", "create"}, createArguments(), stub.endpoint(), &testkit.Access{Token: "t"})

	assertProblem(t, outcome, "intg.github_not_connected", problem.CategoryAuthPolicy)
	// The App is installed first: once a user is connected, choreo github
	// connect alone never asks to install it on another owner.
	if want := "install the Choreo Cloud app on acme on GitHub, then run choreo github connect"; !strings.Contains(outcome.Problem.Recovery, want) {
		t.Errorf("recovery = %q, want it to say %q", outcome.Problem.Recovery, want)
	}
	for _, call := range stub.paths {
		if strings.HasPrefix(call, "POST") {
			t.Errorf("a create was attempted: %v", stub.paths)
		}
	}
}

// Without a current GitHub authorization the platform creates the integration
// unlinked; it is deleted again, and the user is sent to choreo github connect.
func TestIntegrationCreateWithoutGitHubAuthorizationDeletesTheUnlinkedIntegration(t *testing.T) {
	markPrivate(t, "acme/orders-integrations")
	stub := newPlatformStub(t, map[string]stubRoute{
		"GET /git/github/installations": {status: http.StatusOK, body: `{"items":[{"installationId":42,"githubAccount":"acme"}]}`},
		"POST /projects/orders/components": {status: http.StatusCreated, body: `{"id":"order-api-x7k2","projectId":"orders",
			"warning":"component created, but the GitHub repository could not be linked","sourceBindingError":"github-auth-required"}`},
		"DELETE /components/order-api-x7k2": {status: http.StatusAccepted, body: `{}`},
	})

	outcome := run([]string{"integration", "create"}, createArguments(), stub.endpoint(), &testkit.Access{Token: "t"})

	assertProblem(t, outcome, "intg.github_auth_required", problem.CategoryAuthPolicy)
	if outcome.Problem.Recovery != githubConnectRecovery {
		t.Errorf("recovery = %q, want %q", outcome.Problem.Recovery, githubConnectRecovery)
	}
	if stub.write != "DELETE "+basePath+"/components/order-api-x7k2?projectName=orders" {
		t.Errorf("last write = %q, want the created integration deleted in its project", stub.write)
	}
}

// When the delete fails too, the recovery names the integration left behind.
func TestIntegrationCreateWithoutGitHubAuthorizationNamesAnIntegrationItCouldNotDelete(t *testing.T) {
	markPrivate(t, "acme/orders-integrations")
	stub := newPlatformStub(t, map[string]stubRoute{
		"GET /git/github/installations":    {status: http.StatusOK, body: `{"items":[{"installationId":42,"githubAccount":"acme"}]}`},
		"POST /projects/orders/components": {status: http.StatusCreated, body: `{"id":"order-api","projectId":"orders","sourceBindingError":"github-auth-required"}`},
		"DELETE /components/order-api":     {status: http.StatusForbidden, body: `{"error":"Forbidden","message":"no"}`},
	})

	outcome := run([]string{"integration", "create"}, createArguments(), stub.endpoint(), &testkit.Access{Token: "t"})

	assertProblem(t, outcome, "intg.github_auth_required", problem.CategoryAuthPolicy)
	if !strings.Contains(outcome.Problem.Recovery, "choreo intg integration delete order-api --project orders") {
		t.Errorf("recovery = %q, want the delete of the integration left behind", outcome.Problem.Recovery)
	}
}
