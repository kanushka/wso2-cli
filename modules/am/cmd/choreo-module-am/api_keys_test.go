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
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/wso2/wso2-cli/sdk/problem"
	"github.com/wso2/wso2-cli/sdk/testkit"
)

// mintedAPIKey is the key the stub mints. No output may carry it.
const mintedAPIKey = "amp-lasting-key-do-not-print"

const agentKeys = agentAPI + "/environments/development/api-keys"

// existingKeys is the agent's one lasting key, as Agent Manager lists it.
const existingKeys = `[{"uuid":"u-1","name":"ticket-intake","displayName":"ticket-intake",` +
	`"maskedApiKey":"amp_****abcd","status":"active","purpose":1,"createdAt":"2026-12-08T10:00:00Z"}]`

func apiKeyRoutes(keys string) map[string]stubRoute {
	return map[string]stubRoute{
		agentAPI: {status: http.StatusOK, body: supportAgent},
		"/orgs/acme/projects/demo/deployment-pipeline": {status: http.StatusOK, body: demoPipeline},
		"GET " + agentKeys: {status: http.StatusOK, body: keys},
		"POST " + agentKeys: {status: http.StatusCreated, body: `{"status":"success","message":"created",` +
			`"keyId":"k-2","apiKey":"` + mintedAPIKey + `","gatewayConnected":true}`},
		"DELETE " + agentKeys + "/ticket-intake": {status: http.StatusNoContent},
	}
}

// assertMintedKeyNotShown fails the test if any field, row or refusal carries
// the minted key.
func assertMintedKeyNotShown(t *testing.T, outcome testkit.Outcome) {
	t.Helper()
	encoded, _ := json.Marshal(outcome.Result)
	if strings.Contains(string(encoded), mintedAPIKey) {
		t.Errorf("the result shows the API key: %s", encoded)
	}
	if outcome.Problem != nil && strings.Contains(outcome.Problem.Message+outcome.Problem.Recovery, mintedAPIKey) {
		t.Errorf("the refusal shows the API key: %+v", outcome.Problem)
	}
}

func minted(stub *productStub) bool {
	return slices.ContainsFunc(stub.requests(), func(call string) bool { return strings.HasPrefix(call, "POST ") })
}

func TestAPIKeyListShowsTheMaskedKeysWhereThePipelineStarts(t *testing.T) {
	stub := newProductStub(t, apiKeyRoutes(existingKeys))

	outcome := run(stub.inProject().running("agent", "api-key", "list").with("support-agent"))

	mustSucceed(t, outcome)
	if env, _ := field(outcome, "environment"); env != "development" {
		t.Errorf("environment = %q, want development", env)
	}
	if len(outcome.Result.Rows) != 1 || outcome.Result.Rows[0].Values[0] != "ticket-intake" ||
		outcome.Result.Rows[0].Values[1] != "amp_****abcd" {
		t.Errorf("rows = %v, want the one masked key", outcome.Result.Rows)
	}
	assertBearer(t, stub)
}

func TestAPIKeyCreateWritesTheKeyOnlyToTheFile(t *testing.T) {
	stub := newProductStub(t, apiKeyRoutes(`[]`))
	keyFile := filepath.Join(t.TempDir(), "agent-key")

	outcome := run(stub.inProject().running("agent", "api-key", "create").with("support-agent",
		"--name", "caller", "--key-file", keyFile))

	mustSucceed(t, outcome)
	assertMintedKeyNotShown(t, outcome)
	written, err := os.ReadFile(keyFile)
	if err != nil || string(written) != mintedAPIKey {
		t.Fatalf("the key file holds %q (%v), want the minted key", written, err)
	}
	if runtime.GOOS != "windows" {
		if info, _ := os.Stat(keyFile); info.Mode().Perm() != keyFileMode {
			t.Errorf("the key file's mode is %v, want %v", info.Mode().Perm(), os.FileMode(keyFileMode))
		}
	}
	if path, _ := field(outcome, "keyFile"); path != keyFile {
		t.Errorf("keyFile = %q, want %q", path, keyFile)
	}
	if sent := stub.sent("POST " + agentKeys); len(sent) != 1 || !strings.Contains(sent[0], `"name":"caller"`) {
		t.Errorf("sent %v, want one create naming the key caller", sent)
	}
}

func TestAPIKeyCreateRefusesAnExistingFileBeforeMinting(t *testing.T) {
	stub := newProductStub(t, apiKeyRoutes(`[]`))
	keyFile := filepath.Join(t.TempDir(), "agent-key")
	if err := os.WriteFile(keyFile, []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}

	outcome := run(stub.inProject().running("agent", "api-key", "create").with("support-agent",
		"--name", "caller", "--key-file", keyFile))

	mustRefuse(t, outcome, "am.key_file_exists", problem.CategoryUsage)
	if minted(stub) {
		t.Error("a key was minted although the file exists")
	}
	if kept, _ := os.ReadFile(keyFile); string(kept) != "keep me" {
		t.Errorf("the existing file was overwritten: %q", kept)
	}
}

func TestAPIKeyCreateRefusesAFolderThatDoesNotExist(t *testing.T) {
	stub := newProductStub(t, apiKeyRoutes(`[]`))

	outcome := run(stub.inProject().running("agent", "api-key", "create").with("support-agent",
		"--name", "caller", "--key-file", filepath.Join(t.TempDir(), "missing", "agent-key")))

	mustRefuse(t, outcome, "am.invalid_argument", problem.CategoryUsage)
	if minted(stub) {
		t.Error("a key was minted for a path that cannot be written")
	}
}

func TestAPIKeyCreateRefusesATakenName(t *testing.T) {
	stub := newProductStub(t, apiKeyRoutes(existingKeys))

	outcome := run(stub.inProject().running("agent", "api-key", "create").with("support-agent",
		"--name", "ticket-intake", "--key-file", filepath.Join(t.TempDir(), "agent-key")))

	refusal := mustRefuse(t, outcome, "am.api_key_exists", problem.CategoryUsage)
	if !strings.Contains(refusal.Recovery, "api-key delete support-agent ticket-intake") {
		t.Errorf("recovery = %q, want the delete command", refusal.Recovery)
	}
	if minted(stub) {
		t.Error("a key was minted under a taken name")
	}
}

func TestAPIKeyCreateRefusesANameAgentManagerWouldRefuse(t *testing.T) {
	stub := newProductStub(t, apiKeyRoutes(`[]`))

	outcome := run(stub.inProject().running("agent", "api-key", "create").with("support-agent",
		"--name", "Ticket Intake", "--key-file", filepath.Join(t.TempDir(), "agent-key")))

	mustRefuse(t, outcome, "am.invalid_argument", problem.CategoryUsage)
	if len(stub.requests()) != 0 {
		t.Errorf("called %v, want nothing", stub.requests())
	}
}

func TestAPIKeyDeleteRevokesWithYes(t *testing.T) {
	stub := newProductStub(t, apiKeyRoutes(existingKeys))

	outcome := run(stub.inProject().running("agent", "api-key", "delete").with("support-agent", "ticket-intake",
		"--yes"))

	mustSucceed(t, outcome)
	if !slices.Contains(stub.requests(), "DELETE "+basePath+agentKeys+"/ticket-intake") {
		t.Errorf("called %v, want the revoke", stub.requests())
	}
}

func TestAPIKeyDeleteAsksFirst(t *testing.T) {
	stub := newProductStub(t, apiKeyRoutes(existingKeys))

	outcome := run(stub.inProject().running("agent", "api-key", "delete").with("support-agent", "ticket-intake"))

	if outcome.Problem == nil || len(outcome.Confirmations) != 1 {
		t.Fatalf("answered %+v with %v, want an unanswered question", outcome.Problem, outcome.Confirmations)
	}
	if slices.ContainsFunc(stub.requests(), func(call string) bool { return strings.HasPrefix(call, "DELETE ") }) {
		t.Error("the key was revoked without an answer")
	}
}

func TestAPIKeyDeleteRefusesAnUnknownName(t *testing.T) {
	stub := newProductStub(t, apiKeyRoutes(existingKeys))

	outcome := run(stub.inProject().running("agent", "api-key", "delete").with("support-agent", "nobody", "--yes"))

	mustRefuse(t, outcome, "am.api_key_not_found", problem.CategoryUsage)
	if slices.ContainsFunc(stub.requests(), func(call string) bool { return strings.HasPrefix(call, "DELETE ") }) {
		t.Error("an unknown key was revoked")
	}
}
