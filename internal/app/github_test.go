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

package app_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wso2/wso2-cli/internal/app"
	"github.com/wso2/wso2-cli/internal/auth/fakeghapp"
	"github.com/wso2/wso2-cli/internal/auth/fakeissuer"
	"github.com/wso2/wso2-cli/internal/exit"
)

// fakeGitService is the Integration service's /git relay to Choreo Cloud's
// git service: it binds a code only with the verifier the console's
// challenge was made from, and answers in turn with statuses.
type fakeGitService struct {
	mutex    sync.Mutex
	console  *fakeghapp.Console
	statuses []int
	binds    []map[string]string
}

func newFakeGitService(t *testing.T, console *fakeghapp.Console, statuses ...int) (*fakeGitService, string) {
	t.Helper()
	service := &fakeGitService{console: console, statuses: statuses}
	server := httptest.NewServer(http.HandlerFunc(service.serve))
	t.Cleanup(server.Close)
	return service, server.URL
}

func (g *fakeGitService) serve(w http.ResponseWriter, r *http.Request) {
	g.mutex.Lock()
	defer g.mutex.Unlock()
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodPost || r.URL.Path != "/git/github/installations" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	var body map[string]string
	_ = json.NewDecoder(r.Body).Decode(&body)
	g.binds = append(g.binds, body)
	status := http.StatusCreated
	if len(g.statuses) > 0 {
		status, g.statuses = g.statuses[0], g.statuses[1:]
	}
	if status == http.StatusCreated && !g.console.Binds(body["code"], body["codeVerifier"]) {
		status = http.StatusBadGateway
	}
	w.WriteHeader(status)
	if status == http.StatusCreated {
		_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{
			{"installationId": 41, "githubAccount": "acme"}}})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]string{"error": http.StatusText(status)})
}

// newGitHubConnect is a signed-in Choreo Cloud context whose environment
// names console, with its Integration service answering at git.
func newGitHubConnect(t *testing.T, options fakeissuer.Options, statuses ...int) (*cloudLogin,
	*fakeghapp.Console, *fakeGitService) {
	t.Helper()
	login, _ := newSignedInProjectsWith(t, options)
	console := fakeghapp.New(t)
	writeCloudEnvironment(t, login.shell.StateRoot, "dev",
		cloudEnvironmentBody(login.issuer.URL)+"console: "+console.URL+"\n")
	git, endpoint := newFakeGitService(t, console, statuses...)
	login.shell.IntegrationURL = endpoint
	login.out.Reset()
	return login, console, git
}

func TestGitHubConnectBindsTheCodeWithItsVerifier(t *testing.T) {
	login, console, git := newGitHubConnect(t, fakeissuer.Options{})

	login.run(t, "github", "connect", "-o", "json")

	var connected struct {
		Count string              `json:"count"`
		Rows  []map[string]string `json:"rows"`
	}
	if err := json.Unmarshal(login.out.Bytes(), &connected); err != nil {
		t.Fatalf("not one JSON document: %v\n%s", err, login.out)
	}
	if connected.Count != "1" || len(connected.Rows) != 1 || connected.Rows[0]["owner"] != "acme" {
		t.Errorf("result = %+v, want the acme installation", connected)
	}
	if len(git.binds) != 1 || git.binds[0]["code"] != "code-1" {
		t.Errorf("binds = %v, want code-1 once", git.binds)
	}
	if starts := console.Starts(); len(starts) != 1 || starts[0].Get("start") != "authorize" {
		t.Errorf("console starts = %v, want one authorize", starts)
	}
}

func TestGitHubConnectOpensTheInstallPageAndStopsWhenTheAppIsInstalledNowhere(t *testing.T) {
	login, console, git := newGitHubConnect(t, fakeissuer.Options{}, http.StatusConflict)

	login.runFailing(t, exit.Conflict, "github", "connect")

	// The browser follows the tab's redirect to the install leg after the
	// command returns.
	var legs []string
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		legs = legs[:0]
		for _, start := range console.Starts() {
			legs = append(legs, start.Get("start"))
		}
		if len(legs) >= 2 || time.Now().After(deadline) {
			break
		}
	}
	if strings.Join(legs, ",") != "authorize,install" {
		t.Errorf("legs = %v, want authorize, install", legs)
	}
	if len(git.binds) != 1 {
		t.Errorf("binds = %v, want one", git.binds)
	}
	for _, want := range []string{"shell.github_not_installed", "github connect` again"} {
		if !strings.Contains(login.errOut.String(), want) {
			t.Errorf("stderr does not name %q:\n%s", want, login.errOut)
		}
	}
}

func TestGitHubConnectRefusedByTheServiceNamesWhoCanConnect(t *testing.T) {
	login, _, _ := newGitHubConnect(t, fakeissuer.Options{}, http.StatusForbidden)

	login.runFailing(t, exit.AuthPolicy, "github", "connect")

	if !strings.Contains(login.errOut.String(), "Admin or Platform Engineer") {
		t.Errorf("the refusal does not say who can connect:\n%s", login.errOut)
	}
}

func TestGitHubConnectWithoutTheRoleIsRefusedBeforeTheBrowserOpens(t *testing.T) {
	login, console, git := newGitHubConnect(t,
		fakeissuer.Options{WithheldScopes: []string{"ipaas:repository:connect"}})

	login.runFailing(t, exit.AuthPolicy, "github", "connect")

	if !strings.Contains(login.errOut.String(), "auth.platform_forbidden") ||
		!strings.Contains(login.errOut.String(), "Admin or Platform Engineer") {
		t.Errorf("the refusal does not say who can connect:\n%s", login.errOut)
	}
	if len(console.Starts()) != 0 || len(git.binds) != 0 {
		t.Errorf("the connect went ahead without the role: starts %v, binds %v", console.Starts(), git.binds)
	}
}

func TestGitHubConnectRefusesNonInteractiveMode(t *testing.T) {
	login, console, _ := newGitHubConnect(t, fakeissuer.Options{})
	t.Setenv(app.NoInputEnvVar, "1")

	login.runFailing(t, exit.AuthPolicy, "github", "connect")

	if !strings.Contains(login.errOut.String(), "auth.non_interactive") {
		t.Errorf("stderr does not name auth.non_interactive:\n%s", login.errOut)
	}
	if len(console.Starts()) != 0 {
		t.Error("the browser opened in non-interactive mode")
	}
}

func TestGitHubConnectNeedsTheEnvironmentsConsole(t *testing.T) {
	login, console, _ := newGitHubConnect(t, fakeissuer.Options{})
	writeCloudEnvironment(t, login.shell.StateRoot, "dev", cloudEnvironmentBody(login.issuer.URL))

	login.runFailing(t, exit.Usage, "github", "connect")

	if !strings.Contains(login.errOut.String(), "shell.cloud_console_unknown") {
		t.Errorf("stderr does not name shell.cloud_console_unknown:\n%s", login.errOut)
	}
	if len(console.Starts()) != 0 {
		t.Error("the browser opened with no console to relay GitHub")
	}
}

// The live failure: a platform session stored before choreo github connect
// added ipaas:repository:connect to the platform record.
func TestGitHubConnectAuthorizesAPlatformSessionStoredForAnOlderScopeSetAgain(t *testing.T) {
	login, _, git := newGitHubConnect(t, fakeissuer.Options{})
	login.run(t, "project", "list")
	storeOldPlatformScopes(t, login)

	login.run(t, "github", "connect")

	if strings.Contains(login.errOut.String(), "--only cloud") {
		t.Errorf("stderr names a login that cannot authorize the platform:\n%s", login.errOut)
	}
	if len(git.binds) != 1 {
		t.Errorf("binds = %v, want one", git.binds)
	}
}
