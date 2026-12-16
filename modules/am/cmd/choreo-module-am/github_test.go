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
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/wso2/wso2-cli/sdk/problem"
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

var privateCreate = append([]string{"support-agent", "--repo", "https://github.com/acme/agents.git"},
	sampleCreate[3:]...)

// A public repository is created as before: no installation lookup and no
// githubApp in the body.
func TestAgentCreateFromAPublicRepositorySendsNoGitHubApp(t *testing.T) {
	stub := newProductStub(t, map[string]stubRoute{
		"POST /orgs/acme/projects/demo/agents": {status: http.StatusAccepted, body: supportAgent},
	})

	mustSucceed(t, run(stub.inProject().running("agent", "create").with(sampleCreate...)))

	if sent := stub.sent("POST /orgs/acme/projects/demo/agents"); len(sent) != 1 || strings.Contains(sent[0], "githubApp") {
		t.Errorf("sent %v, want one create without githubApp", sent)
	}
	if calls := stub.requests(); len(calls) != 1 {
		t.Errorf("calls = %v, want the create alone", calls)
	}
}

// A private repository is bound to the installation on its owner.
func TestAgentCreateFromAPrivateRepositorySendsTheOwnersInstallation(t *testing.T) {
	markPrivate(t, "acme/agents")
	stub := newProductStub(t, map[string]stubRoute{
		"GET /git/github/installations":        {status: http.StatusOK, body: `{"items":[{"installationId":42,"githubAccount":"Acme"}]}`},
		"POST /orgs/acme/projects/demo/agents": {status: http.StatusAccepted, body: supportAgent},
	})

	mustSucceed(t, run(stub.inProject().running("agent", "create").with(privateCreate...)))

	sent := stub.sent("POST /orgs/acme/projects/demo/agents")
	if len(sent) != 1 {
		t.Fatalf("sent %d creates, want 1", len(sent))
	}
	var body struct {
		GitHubApp map[string]any `json:"githubApp"`
	}
	if err := json.Unmarshal([]byte(sent[0]), &body); err != nil {
		t.Fatalf("the create body is not JSON: %v", err)
	}
	if body.GitHubApp["installationId"] != float64(42) || body.GitHubApp["owner"] != "acme" || body.GitHubApp["repo"] != "agents" {
		t.Errorf("githubApp = %v, want installation 42 for acme/agents", body.GitHubApp)
	}
}

// With no installation on the owner nothing is created.
func TestAgentCreateFromAPrivateRepositoryWithoutAnInstallationCreatesNothing(t *testing.T) {
	markPrivate(t, "acme/agents")
	stub := newProductStub(t, map[string]stubRoute{
		"GET /git/github/installations": {status: http.StatusOK, body: `{"items":[]}`},
	})

	refusal := mustRefuse(t, run(stub.inProject().running("agent", "create").with(privateCreate...)),
		"am.github_not_connected", problem.CategoryAuthPolicy)

	// The App is installed first: once a user is connected, choreo github
	// connect alone never asks to install it on another owner.
	if want := "install the Choreo Cloud app on acme on GitHub, then run choreo github connect"; !strings.Contains(refusal.Recovery, want) {
		t.Errorf("recovery = %q, want it to say %q", refusal.Recovery, want)
	}
	if sent := stub.sent("POST /orgs/acme/projects/demo/agents"); len(sent) != 0 {
		t.Errorf("a create was attempted: %v", sent)
	}
}

// Agent Manager's github-auth-required, as a code or in its message, is not a
// taken name.
func TestAgentCreateWithoutGitHubAuthorizationSaysToConnect(t *testing.T) {
	for _, answer := range []string{
		`{"message":"GitHub authorization required","code":"GITHUB_AUTH_REQUIRED"}`,
		`{"message":"failed to persist GitHub App source binding: status 409: github-auth-required","code":"CONFLICT"}`,
	} {
		markPrivate(t, "acme/agents")
		stub := newProductStub(t, map[string]stubRoute{
			"GET /git/github/installations":        {status: http.StatusOK, body: `{"items":[{"installationId":42,"githubAccount":"acme"}]}`},
			"POST /orgs/acme/projects/demo/agents": {status: http.StatusConflict, body: answer},
		})

		refusal := mustRefuse(t, run(stub.inProject().running("agent", "create").with(privateCreate...)),
			"am.github_auth_required", problem.CategoryAuthPolicy)

		if refusal.Recovery != githubConnectRecovery {
			t.Errorf("recovery = %q, want %q", refusal.Recovery, githubConnectRecovery)
		}
	}
}

// Agent Manager on Choreo Cloud answers a lapsed GitHub authorization with a
// bare 500, so a failed private create names it as the likely cause, and a
// public one does not.
func TestAgentCreateFromAPrivateRepositoryThatFailsNamesGitHubConnect(t *testing.T) {
	failure := stubRoute{status: http.StatusInternalServerError,
		body: `{"message":"Failed to create agent","code":"INTERNAL_ERROR"}`}
	markPrivate(t, "acme/agents")
	stub := newProductStub(t, map[string]stubRoute{
		"GET /git/github/installations":        {status: http.StatusOK, body: `{"items":[{"installationId":42,"githubAccount":"acme"}]}`},
		"POST /orgs/acme/projects/demo/agents": failure,
	})

	refusal := mustRefuse(t, run(stub.inProject().running("agent", "create").with(privateCreate...)),
		"am.product_failed", problem.CategoryProductService)
	if !strings.Contains(refusal.Recovery, "choreo github connect") {
		t.Errorf("recovery = %q, want choreo github connect", refusal.Recovery)
	}

	public := newProductStub(t, map[string]stubRoute{"POST /orgs/acme/projects/demo/agents": failure})
	refusal = mustRefuse(t, run(public.inProject().running("agent", "create").with(sampleCreate...)),
		"am.product_failed", problem.CategoryProductService)
	if strings.Contains(refusal.Recovery, "github") {
		t.Errorf("a public create's recovery = %q, want no GitHub advice", refusal.Recovery)
	}
}
