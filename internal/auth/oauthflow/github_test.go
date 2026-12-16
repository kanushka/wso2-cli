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

package oauthflow_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wso2/wso2-cli/internal/auth/fakeghapp"
	"github.com/wso2/wso2-cli/internal/auth/oauthflow"
	"github.com/wso2/wso2-cli/sdk/problem"
)

// githubBrowser follows every redirect from the URL it is opened at, as a
// browser does, and hands the page it ends on to pages.
type githubBrowser struct {
	opened atomic.Int32
	pages  chan string
}

func newGitHubBrowser() *githubBrowser { return &githubBrowser{pages: make(chan string, 4)} }

func (b *githubBrowser) open(target string) error {
	b.opened.Add(1)
	go func() {
		response, err := http.Get(target)
		if err != nil {
			b.pages <- "error: " + err.Error()
			return
		}
		defer func() { _ = response.Body.Close() }()
		body, _ := io.ReadAll(response.Body)
		b.pages <- string(body)
	}()
	return nil
}

func (b *githubBrowser) page(t *testing.T) string {
	t.Helper()
	select {
	case page := <-b.pages:
		return page
	case <-time.After(5 * time.Second):
		t.Fatal("the tab never ended on a page")
		return ""
	}
}

func TestGitHubTabAuthorizesThroughTheConsoleWithAChallengeAndANonce(t *testing.T) {
	console := fakeghapp.New(t)
	browser := newGitHubBrowser()
	out := &strings.Builder{}
	tab := &oauthflow.GitHubTab{Console: console.URL, OpenBrowser: browser.open, Out: out}

	got, err := tab.Authorize(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	tab.Close(true)

	if got.Code != "code-1" || !console.Binds(got.Code, got.Verifier) {
		t.Errorf("return = %+v; want code-1 bound by its verifier's challenge", got)
	}
	starts := console.Starts()
	if len(starts) != 1 || starts[0].Get("start") != "authorize" {
		t.Fatalf("starts = %v, want one authorize", starts)
	}
	if !strings.Contains(browser.page(t), "GitHub is connected") {
		t.Error("the tab did not end on the connected page")
	}
	if !strings.Contains(out.String(), console.URL+"/ghapp?") {
		t.Errorf("the console URL was not printed:\n%s", out)
	}
}

func TestGitHubTabInstallLeavesTheTabOnGitHubWithoutWaiting(t *testing.T) {
	console := fakeghapp.New(t)
	browser := newGitHubBrowser()
	var port string
	tab := &oauthflow.GitHubTab{Console: console.URL, Out: io.Discard,
		OpenBrowser: func(target string) error {
			parsed, _ := url.Parse(target)
			port = parsed.Query().Get("port")
			return browser.open(target)
		}}

	if _, err := tab.Authorize(context.Background()); err != nil {
		t.Fatal(err)
	}
	installed := make(chan error, 1)
	go func() { installed <- tab.Install() }()
	select {
	case err := <-installed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the install leg waited for a return")
	}
	tab.Close(false)

	if page := browser.page(t); page != fakeghapp.InstallPage {
		t.Errorf("the tab ended on %q, want GitHub's install page", page)
	}
	starts := console.Starts()
	if len(starts) != 2 || starts[1].Get("start") != "install" || starts[1].Get("challenge") != "" {
		t.Errorf("starts = %v, want authorize, then install with no challenge", starts)
	}
	if browser.opened.Load() != 1 {
		t.Errorf("the browser opened %d times, want once", browser.opened.Load())
	}
	if connection, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", port), 200*time.Millisecond); err == nil {
		_ = connection.Close()
		t.Error("the listener still answers after the install leg")
	}
}

func TestGitHubTabInstallOpensTheBrowserWhenNoTabIsHeld(t *testing.T) {
	console := fakeghapp.New(t)
	browser := newGitHubBrowser()
	out := &strings.Builder{}
	tab := &oauthflow.GitHubTab{Console: console.URL, OpenBrowser: browser.open, Out: out}

	if err := tab.Install(); err != nil {
		t.Fatal(err)
	}
	tab.Close(false)

	if page := browser.page(t); page != fakeghapp.InstallPage {
		t.Errorf("the tab ended on %q, want GitHub's install page", page)
	}
	if !strings.Contains(out.String(), "install the Choreo Cloud app") {
		t.Errorf("the install URL was not announced:\n%s", out)
	}
}

func TestGitHubTabRefusesAStrayReturnAndKeepsWaiting(t *testing.T) {
	tab := &oauthflow.GitHubTab{Console: "http://127.0.0.1:1", Out: io.Discard,
		OpenBrowser: func(target string) error {
			parsed, _ := url.Parse(target)
			loopback := "http://" + net.JoinHostPort("127.0.0.1", parsed.Query().Get("port")) + "/ghapp"
			go func() {
				stray, err := http.Get(loopback + "?state=" + strings.Repeat("0", 32) + "&code=forged")
				if err == nil {
					body, _ := io.ReadAll(stray.Body)
					_ = stray.Body.Close()
					if stray.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "not part of") {
						t.Errorf("stray return answered %d", stray.StatusCode)
					}
				}
				real, err := http.Get(loopback + "?state=" + parsed.Query().Get("nonce") + "&code=real")
				if err == nil {
					_ = real.Body.Close()
				}
			}()
			return nil
		}}
	got, err := tab.Authorize(context.Background())
	tab.Close(true)
	if err != nil || got.Code != "real" {
		t.Fatalf("got %+v, %v; want the real code only", got, err)
	}
}

func TestGitHubTabReportsADeniedAuthorization(t *testing.T) {
	console := fakeghapp.New(t)
	console.Deny = true
	browser := newGitHubBrowser()
	tab := &oauthflow.GitHubTab{Console: console.URL, OpenBrowser: browser.open, Out: io.Discard}

	_, err := tab.Authorize(context.Background())
	tab.Close(false)

	var refused problem.Problem
	if !errors.As(err, &refused) || refused.Code != "shell.github_not_connected" {
		t.Fatalf("err = %v, want shell.github_not_connected", err)
	}
	if !strings.Contains(browser.page(t), "GitHub was not connected") {
		t.Error("a denied authorization did not end on the not-connected page")
	}
}

func TestGitHubTabGivesUpWhenTheBrowserNeverReturns(t *testing.T) {
	tab := &oauthflow.GitHubTab{Console: "http://127.0.0.1:1", Out: io.Discard,
		OpenBrowser: func(string) error { return nil }}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	_, err := tab.Authorize(ctx)
	tab.Close(false)

	var refused problem.Problem
	if !errors.As(err, &refused) || refused.Code != "shell.github_not_connected" {
		t.Fatalf("err = %v, want shell.github_not_connected", err)
	}
}

func TestGitHubTabListensOnLoopbackOnly(t *testing.T) {
	var port string
	tab := &oauthflow.GitHubTab{Console: "http://127.0.0.1:1", Out: io.Discard,
		OpenBrowser: func(target string) error {
			parsed, _ := url.Parse(target)
			port = parsed.Query().Get("port")
			return errors.New("no browser")
		}}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, _ = tab.Authorize(ctx)
	defer tab.Close(false)

	addresses, err := net.InterfaceAddrs()
	if err != nil {
		t.Skip(err)
	}
	for _, address := range addresses {
		ip, _, _ := net.ParseCIDR(address.String())
		if ip == nil || ip.IsLoopback() || ip.To4() == nil {
			continue
		}
		if connection, err := net.DialTimeout("tcp", net.JoinHostPort(ip.String(), port), 200*time.Millisecond); err == nil {
			_ = connection.Close()
			t.Errorf("the listener answered on %s", ip)
		}
	}
}
