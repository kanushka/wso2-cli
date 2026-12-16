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

// Package fakeghapp is a test stand-in for the Choreo Cloud console's /ghapp
// page and GitHub behind it: a loopback editor's authorize start is answered
// at once with GitHub's return, as the console relays it to 127.0.0.1. An
// install start ends on GitHub's install page, which returns nowhere: GitHub
// sends its return to the App's first registered callback, which need not be
// this console.
package fakeghapp

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"sync"
	"testing"
)

// InstallPage is the text of the fake's GitHub install page.
const InstallPage = "Install the Choreo Cloud app"

var (
	nonce     = regexp.MustCompile(`^[0-9a-f]{32}$`)
	challenge = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)
)

// Console is the fake console.
type Console struct {
	URL string
	// Deny answers authorize starts with GitHub's access_denied.
	Deny bool

	mutex      sync.Mutex
	starts     []url.Values
	challenges map[string]string
}

// New starts a console for the test.
func New(t *testing.T) *Console {
	t.Helper()
	console := &Console{challenges: map[string]string{}}
	server := httptest.NewServer(http.HandlerFunc(console.serve))
	t.Cleanup(server.Close)
	console.URL = server.URL
	return console
}

func (c *Console) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/installations/new" {
		_, _ = fmt.Fprint(w, InstallPage)
		return
	}
	query := r.URL.Query()
	port, err := strconv.Atoi(query.Get("port"))
	leg := query.Get("start")
	if r.URL.Path != "/ghapp" || query.Get("editor") != "loopback" || err != nil || port < 1024 ||
		!nonce.MatchString(query.Get("nonce")) ||
		(leg != "install" && !challenge.MatchString(query.Get("challenge"))) {
		http.Error(w, "not a loopback start", http.StatusBadRequest)
		return
	}
	c.mutex.Lock()
	c.starts = append(c.starts, query)
	code := fmt.Sprintf("code-%d", len(c.starts))
	c.challenges[code] = query.Get("challenge")
	deny := c.Deny
	c.mutex.Unlock()
	if leg == "install" {
		http.Redirect(w, r, "/installations/new", http.StatusFound)
		return
	}
	back := url.Values{"state": {query.Get("nonce")}}
	switch {
	case deny:
		back.Set("error", "access_denied")
	default:
		back.Set("code", code)
	}
	http.Redirect(w, r, fmt.Sprintf("http://127.0.0.1:%d/ghapp?%s", port, back.Encode()), http.StatusFound)
}

// Starts are the starts the console was opened with, in order.
func (c *Console) Starts() []url.Values {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	return append([]url.Values(nil), c.starts...)
}

// Binds reports whether code was issued for verifier's S256 challenge, as
// GitHub checks when the code is exchanged.
func (c *Console) Binds(code, verifier string) bool {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	issued, found := c.challenges[code]
	digest := sha256.Sum256([]byte(verifier))
	return found && issued != "" && issued == base64.RawURLEncoding.EncodeToString(digest[:])
}
