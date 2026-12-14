/*
Copyright (c) 2026 Dell Inc. or its subsidiaries. All Rights Reserved.

Licensed under the Mozilla Public License Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://mozilla.org/MPL/2.0/


Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package provider

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"terraform-provider-redfish/redfish/models"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/stmcginnis/gofish"
)

const fakeSessionsURI = "/redfish/v1/SessionService/Sessions"

type fakeRedfish struct {
	mu                  sync.Mutex
	tokens              map[string]bool
	sessions            int
	rejectAllAuth       bool
	staleLogoutAttempts int
	dropServiceRoot     int
}

func newFakeRedfish(t *testing.T) (*fakeRedfish, *httptest.Server) {
	t.Helper()
	f := &fakeRedfish{tokens: map[string]bool{}}
	srv := httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakeRedfish) restartWebServices() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tokens = map[string]bool{}
}

func (f *fakeRedfish) sessionCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sessions
}

func (f *fakeRedfish) handle(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	path := strings.TrimSuffix(r.URL.Path, "/")
	switch {
	case path == "/redfish/v1" && f.dropServiceRoot > 0:
		f.dropServiceRoot--
		if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
			_ = conn.Close()
		}
	case path == "/redfish/v1":
		fmt.Fprintf(w, `{"@odata.id":"/redfish/v1/","Systems":{"@odata.id":"/redfish/v1/Systems"},"Managers":{"@odata.id":"/redfish/v1/Managers"},"Links":{"Sessions":{"@odata.id":"%s"}}}`, fakeSessionsURI)
	case path == fakeSessionsURI && r.Method == http.MethodPost:
		f.sessions++
		token := fmt.Sprintf("token-%d", f.sessions)
		if !f.rejectAllAuth {
			f.tokens[token] = true
		}
		w.Header().Set("X-Auth-Token", token)
		w.Header().Set("Location", fmt.Sprintf("%s/%d", fakeSessionsURI, f.sessions))
		w.WriteHeader(http.StatusCreated)
		fmt.Fprint(w, `{}`)
	case strings.HasPrefix(path, fakeSessionsURI) && r.Method == http.MethodDelete:
		if !f.tokens[r.Header.Get("X-Auth-Token")] {
			f.staleLogoutAttempts++
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case !f.tokens[r.Header.Get("X-Auth-Token")]:
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"error":{"code":"Base.1.8.AccessDenied"}}`)
	case path == "/redfish/v1/Managers":
		fmt.Fprint(w, `{"Members":[{"@odata.id":"/redfish/v1/Managers/iDRAC.Embedded.1"}]}`)
	case path == "/redfish/v1/Managers/iDRAC.Embedded.1":
		fmt.Fprint(w, `{"@odata.id":"/redfish/v1/Managers/iDRAC.Embedded.1","Id":"iDRAC.Embedded.1"}`)
	case path == "/redfish/v1/Managers/iDRAC.Embedded.1"+createSSLCertAPI && r.Method == http.MethodPost:
		f.tokens = map[string]bool{}
		fmt.Fprint(w, `{}`)
	case path == "/redfish/v1/Managers/iDRAC.Embedded.1"+resetSSLCertAPI && r.Method == http.MethodPost:
		f.tokens = map[string]bool{}
		f.dropServiceRoot = 1
		fmt.Fprint(w, `{}`)
	case path == "/redfish/v1/Systems":
		fmt.Fprint(w, `{"Members":[{"@odata.id":"/redfish/v1/Systems/System.Embedded.1"}]}`)
	case path == "/redfish/v1/Systems/System.Embedded.1":
		fmt.Fprint(w, `{"@odata.id":"/redfish/v1/Systems/System.Embedded.1","Id":"System.Embedded.1"}`)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func connectFake(srv *httptest.Server) func() (*gofish.APIClient, error) {
	return func() (*gofish.APIClient, error) {
		return gofish.Connect(gofish.ClientConfig{
			Endpoint:   srv.URL,
			Username:   "root",
			Password:   "secret",
			HTTPClient: srv.Client(),
		})
	}
}

func withNoInitialDelay(t *testing.T) {
	t.Helper()
	orig := serverStatusInitialDelay
	serverStatusInitialDelay = 0
	t.Cleanup(func() { serverStatusInitialDelay = orig })
}

func TestServerStatusChecker_ReconnectsAfterSessionInvalidated(t *testing.T) {
	withNoInitialDelay(t)
	fake, srv := newFakeRedfish(t)

	api, err := connectFake(srv)()
	if err != nil {
		t.Fatalf("initial connect failed: %v", err)
	}
	fake.restartWebServices()

	checker := ServerStatusChecker{
		Service:  api.Service,
		Endpoint: srv.URL,
		Interval: 1,
		Timeout:  10,
		Connect:  connectFake(srv),
	}

	start := time.Now()
	if err := checker.Check(context.Background()); err != nil {
		t.Fatalf("expected iDRAC to be reported ready, got error: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("expected readiness on first poll, but Check took %v (waited for timeout)", elapsed)
	}
	if got := fake.sessionCount(); got < 2 {
		t.Fatalf("expected Check to open a fresh session after the restart, sessions created = %d", got)
	}
}

func TestServerStatusChecker_TimeoutReturnsError(t *testing.T) {
	withNoInitialDelay(t)
	fake, srv := newFakeRedfish(t)
	fake.rejectAllAuth = true

	checker := ServerStatusChecker{
		Endpoint: srv.URL,
		Interval: 1,
		Timeout:  2,
		Connect:  connectFake(srv),
	}

	if err := checker.Check(context.Background()); err == nil {
		t.Fatal("expected an error when iDRAC never becomes ready within the timeout, got nil")
	}
}

func TestServerStatusChecker_UnreachableReturnsError(t *testing.T) {
	withNoInitialDelay(t)
	srv := httptest.NewServer(http.NotFoundHandler())
	endpoint := srv.URL
	srv.Close()

	checker := ServerStatusChecker{
		Endpoint: endpoint,
		Interval: 1,
		Timeout:  2,
		Connect: func() (*gofish.APIClient, error) {
			return nil, fmt.Errorf("should not be called while port is closed")
		},
	}

	if err := checker.Check(context.Background()); err == nil {
		t.Fatal("expected an error when the endpoint is unreachable, got nil")
	}
}

func TestServerStatusChecker_StopsOnContextCancel(t *testing.T) {
	withNoInitialDelay(t)
	fake, srv := newFakeRedfish(t)
	fake.rejectAllAuth = true

	checker := ServerStatusChecker{
		Endpoint: srv.URL,
		Interval: 1,
		Timeout:  60,
		Connect:  connectFake(srv),
	}

	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := checker.Check(ctx); err == nil {
		t.Fatal("expected an error when the context is cancelled, got nil")
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("expected Check to stop promptly on context cancel, took %v", elapsed)
	}
}

func TestCertutils_DoesNotRetryLogoutOfSessionDroppedByRestart(t *testing.T) {
	withNoInitialDelay(t)
	fake, srv := newFakeRedfish(t)

	p := &redfishProvider{RetryConfig: RetryConfig{
		MaxRetries:           3,
		RetryInterval:        2 * time.Second,
		RetryableStatusCodes: []int{statusTooManyRequests, statusInternalServerError, statusServiceUnavailable},
	}}
	rserver := []models.RedfishServer{{
		User:     types.StringValue("root"),
		Password: types.StringValue("secret"),
		Endpoint: types.StringValue(srv.URL),
	}}

	start := time.Now()
	ok, summary, details := certutils(CertUtilsParam{
		ctx:     context.Background(),
		pconfig: p,
		rserver: &rserver,
		api:     createSSLCertAPI,
		payload: map[string]string{"CertificateType": "CustomCertificate"},
	})
	if !ok {
		t.Fatalf("expected certificate import to succeed, got %s: %s", summary, details)
	}
	if got := fake.staleLogoutAttempts; got != 0 {
		t.Fatalf("expected no logout of the session invalidated by the webservices restart, got %d attempts (took %v)", got, time.Since(start))
	}
}

func TestCertutils_StatusProbeDoesNotWaitForRetryIntervalWhileWebServicesRestart(t *testing.T) {
	withNoInitialDelay(t)
	_, srv := newFakeRedfish(t)

	p := &redfishProvider{RetryConfig: RetryConfig{
		MaxRetries:           3,
		RetryInterval:        30 * time.Second,
		RetryableStatusCodes: []int{statusTooManyRequests, statusInternalServerError, statusServiceUnavailable},
	}}
	rserver := []models.RedfishServer{{
		User:     types.StringValue("root"),
		Password: types.StringValue("secret"),
		Endpoint: types.StringValue(srv.URL),
	}}

	start := time.Now()
	ok, summary, details := certutils(CertUtilsParam{
		ctx:     context.Background(),
		pconfig: p,
		rserver: &rserver,
		api:     resetSSLCertAPI,
		payload: map[string]string{},
	})
	if !ok {
		t.Fatalf("expected certificate reset to succeed, got %s: %s", summary, details)
	}
	if elapsed := time.Since(start); elapsed > 15*time.Second {
		t.Fatalf("expected the status probe to re-poll at the checker interval after a dropped connection, but certutils took %v (waited for the transport RetryInterval)", elapsed)
	}
}
