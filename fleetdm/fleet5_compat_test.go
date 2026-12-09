package fleetdm

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/turbot/steampipe-plugin-sdk/v6/grpc/proto"
	"github.com/turbot/steampipe-plugin-sdk/v6/plugin"
)

func TestParseMajorMinor(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in           string
		major, minor int
		ok           bool
	}{
		{"4.95.0", 4, 95, true},
		{"5.0.0", 5, 0, true},
		{"v5.0.0-rc1", 5, 0, true},
		{" 5.1 ", 5, 1, true},
		{"dev", 0, 0, false},
		{"", 0, 0, false},
		{"5", 0, 0, false},
		{"0.0.0", 0, 0, false},
	}
	for _, tc := range tests {
		major, minor, ok := parseMajorMinor(tc.in)
		if major != tc.major || minor != tc.minor || ok != tc.ok {
			t.Errorf("parseMajorMinor(%q) = %d, %d, %v; want %d, %d, %v", tc.in, major, minor, ok, tc.major, tc.minor, tc.ok)
		}
	}
	for version, want := range map[string]string{"5.0.0": "fleet_id", "v5.0.0": "fleet_id", "4.95.0": "fleet_id", "": "team_id"} {
		if got := fleetIDParamForVersion(version); got != want {
			t.Errorf("fleetIDParamForVersion(%q) = %q, want %q", version, got, want)
		}
	}
}

// fakeFleet serves GET /version with version (status when non-zero) and
// records every other request path with its query.
type fakeFleet struct {
	version  string
	status   int
	routes   map[string]string // path -> JSON body; others 404
	mu       sync.Mutex
	requests []string
	lookups  atomic.Int32
}

func (f *fakeFleet) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/api/v1/fleet/")
		if path == "version" {
			f.lookups.Add(1)
			if f.status != 0 {
				w.WriteHeader(f.status)
				return
			}
			_, _ = fmt.Fprintf(w, `{"version":%q}`, f.version)
			return
		}
		f.mu.Lock()
		f.requests = append(f.requests, path+"?"+r.URL.RawQuery)
		f.mu.Unlock()
		body, ok := f.routes[path]
		if !ok {
			// Fleet 5 answers removed paths with 410.
			w.WriteHeader(http.StatusGone)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (f *fakeFleet) sent() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.requests...)
}

func TestServerVersionCaching(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		fleet       *fakeFleet
		wantFleet5  bool
		wantLookups int32
	}{
		{"fleet 5", &fakeFleet{version: "5.0.0"}, true, 1},
		{"fleet 5 with v prefix", &fakeFleet{version: "v5.0.0"}, true, 1},
		{"fleet 4.95", &fakeFleet{version: "4.95.0"}, false, 1},
		{"unusable version", &fakeFleet{version: "dev"}, false, 1},
		{"refused", &fakeFleet{status: http.StatusForbidden}, false, 1},
		// Remembered for versionLookupRetry, so not asked again right away.
		{"server error", &fakeFleet{status: http.StatusBadGateway}, false, 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := tc.fleet.server(t)
			d := lookupQueryData(t, srv.URL, nil)
			c := newTestClient(srv)
			for range 3 {
				if got := c.isFleet5(testCtx(t), d); got != tc.wantFleet5 {
					t.Fatalf("isFleet5 = %v, want %v", got, tc.wantFleet5)
				}
			}
			if got := tc.fleet.lookups.Load(); got != tc.wantLookups {
				t.Errorf("GET /version calls = %d, want %d", got, tc.wantLookups)
			}
		})
	}
}

func TestGetPoliciesPageByVersion(t *testing.T) {
	t.Parallel()
	const list = `{"policies":[{"id":1,"name":"p"}]}`
	team := int64(3)
	tests := []struct {
		name    string
		version string
		teamID  *int64
		routes  map[string]string
		want    string
	}{
		{"fleet 4 global", "4.95.0", nil, map[string]string{"global/policies": list}, "global/policies?page=0"},
		{"fleet 4 team", "4.95.0", &team, map[string]string{"fleets/3/policies": list}, "fleets/3/policies?page=0"},
		{"unknown version is fleet 4", "", &team, map[string]string{"fleets/3/policies": list}, "fleets/3/policies?page=0"},
		{"fleet 5 global", "5.0.0", nil, map[string]string{"policies": list}, "policies?page=0"},
		{"fleet 5 team", "5.0.0", &team, map[string]string{"policies": list}, "policies?fleet_id=3&page=0"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := &fakeFleet{version: tc.version, routes: tc.routes}
			if tc.version == "" {
				f.status = http.StatusForbidden
			}
			srv := f.server(t)
			d := lookupQueryData(t, srv.URL, nil)
			policies, err := getPoliciesPage(testCtx(t), d, newTestClient(srv), tc.teamID, url.Values{"page": {"0"}})
			if err != nil {
				t.Fatalf("getPoliciesPage: %v (sent %v)", err, f.sent())
			}
			if len(policies) != 1 {
				t.Errorf("got %d policies, want 1", len(policies))
			}
			if got := f.sent(); len(got) != 1 || got[0] != tc.want {
				t.Errorf("requests = %v, want [%s]", got, tc.want)
			}
		})
	}
}

func TestGetPolicyByVersion(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, version, path, body string
		wantRow                   bool
	}{
		{"fleet 4 global", "4.95.0", "global/policies/7", `{"policy":{"id":7,"team_id":null,"fleet_id":null}}`, true},
		{"fleet 4 team policy dropped", "4.95.0", "global/policies/7", `{"policy":{"id":7,"team_id":2,"fleet_id":2}}`, false},
		{"fleet 5 global", "5.0.0", "policies/7", `{"policy":{"id":7,"fleet_id":null}}`, true},
		{"fleet 5 team policy dropped", "5.0.0", "policies/7", `{"policy":{"id":7,"fleet_id":2}}`, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := &fakeFleet{version: tc.version, routes: map[string]string{tc.path: tc.body}}
			srv := f.server(t)
			d := lookupQueryData(t, srv.URL, plugin.KeyColumnEqualsQualMap{
				"id": &proto.QualValue{Value: &proto.QualValue_Int64Value{Int64Value: 7}},
			})
			row, err := getPolicy(testCtx(t), d, nil)
			if err != nil {
				t.Fatalf("getPolicy: %v (sent %v)", err, f.sent())
			}
			if (row != nil) != tc.wantRow {
				t.Errorf("row = %v, want row: %v", row, tc.wantRow)
			}
		})
	}
}

func TestPolicyAutomationFlags(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name                string
		body                string
		calendar, condition bool
	}{
		{"fleet 4 flags", `{"calendar_events_enabled":true,"conditional_access_enabled":false}`, true, false},
		{"fleet 5 calendar", `{"automation_type":"calendar"}`, true, false},
		{"fleet 5 conditional access", `{"automation_type":"conditional_access"}`, false, true},
		{"fleet 5 other automation", `{"automation_type":"script"}`, false, false},
		{"fleet 5 none", `{"automation_type":null}`, false, false},
	}
	for _, tc := range tests {
		var p Policy
		if err := json.Unmarshal([]byte(tc.body), &p); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if p.CalendarEventsEnabled != tc.calendar || p.ConditionalAccessEnabled != tc.condition {
			t.Errorf("%s: calendar=%v conditional_access=%v, want %v %v", tc.name, p.CalendarEventsEnabled, p.ConditionalAccessEnabled, tc.calendar, tc.condition)
		}
	}
	var p Policy
	if err := json.Unmarshal([]byte(`{"id":4,"name":"n","fleet_id":2,"critical":true}`), &p); err != nil {
		t.Fatal(err)
	}
	if p.ID != 4 || p.Name != "n" || p.FleetID == nil || *p.FleetID != 2 || !p.Critical {
		t.Errorf("other fields not decoded: %+v", p)
	}
}

func TestPacksSkippedOnFleet5(t *testing.T) {
	t.Parallel()
	f := &fakeFleet{version: "5.0.0"}
	srv := f.server(t)
	d := lookupQueryData(t, srv.URL, plugin.KeyColumnEqualsQualMap{
		"id": &proto.QualValue{Value: &proto.QualValue_Int64Value{Int64Value: 1}},
	})
	if _, err := listPacks(testCtx(t), d, nil); err != nil {
		t.Fatalf("listPacks: %v", err)
	}
	row, err := getPack(testCtx(t), d, nil)
	if err != nil || row != nil {
		t.Fatalf("getPack = %v, %v; want no row", row, err)
	}
	if got := f.sent(); len(got) != 0 {
		t.Errorf("requests = %v, want none", got)
	}
}

// With the version unreadable the plugin asks /packs, and Fleet 5's 410 means
// no rows rather than an error.
func TestPacksGoneWithUnknownVersion(t *testing.T) {
	t.Parallel()
	f := &fakeFleet{status: http.StatusBadGateway}
	srv := f.server(t)
	d := lookupQueryData(t, srv.URL, plugin.KeyColumnEqualsQualMap{
		"id": &proto.QualValue{Value: &proto.QualValue_Int64Value{Int64Value: 1}},
	})
	d.QueryContext = &plugin.QueryContext{} // the list sizes pages from its LIMIT
	if _, err := listPacks(testCtx(t), d, nil); err != nil {
		t.Fatalf("listPacks: %v", err)
	}
	row, err := getPack(testCtx(t), d, nil)
	if err != nil || row != nil {
		t.Fatalf("getPack = %v, %v; want no row", row, err)
	}
	if got := f.sent(); len(got) != 2 {
		t.Errorf("requests = %v, want one list and one get", got)
	}
}

func TestGetPackOnFleet4(t *testing.T) {
	t.Parallel()
	f := &fakeFleet{version: "4.95.0", routes: map[string]string{"packs/1": `{"pack":{"id":1,"name":"p"}}`}}
	srv := f.server(t)
	d := lookupQueryData(t, srv.URL, plugin.KeyColumnEqualsQualMap{
		"id": &proto.QualValue{Value: &proto.QualValue_Int64Value{Int64Value: 1}},
	})
	row, err := getPack(testCtx(t), d, nil)
	if err != nil || row == nil {
		t.Fatalf("getPack = %v, %v; want a row", row, err)
	}
}

func TestHostPolicyTeamID(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"fleet 4.81": `{"id":1,"team_id":2}`,
		"fleet 4.95": `{"id":1,"team_id":2,"fleet_id":2}`,
		"fleet 5":    `{"id":1,"fleet_id":2}`,
	} {
		var p HostPolicy
		if err := json.Unmarshal([]byte(body), &p); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if p.ID != 1 || p.TeamID == nil || *p.TeamID != 2 {
			t.Errorf("%s: %+v, want team_id 2", name, p)
		}
		out, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(out), `"team_id":2`) {
			t.Errorf("%s: column JSON %s lacks team_id", name, out)
		}
	}
}

func TestHostMDMDetailAppleKeys(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"fleet 4": `{"enrollment_status":"On","macos_settings":{"disk_encryption":"verified"},"macos_setup":{"bootstrap_package_status":"installed"}}`,
		"fleet 5": `{"enrollment_status":"On","apple_settings":{"disk_encryption":"verified"},"setup_experience":{"bootstrap_package_status":"installed"}}`,
	} {
		var m HostMDMDetail
		if err := json.Unmarshal([]byte(body), &m); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if m.EnrollmentStatus != "On" || m.MacOSSettings == nil || m.MacOSSetup == nil {
			t.Fatalf("%s: %+v", name, m)
		}
		if !strings.Contains(string(*m.MacOSSettings), "verified") || !strings.Contains(string(*m.MacOSSetup), "installed") {
			t.Errorf("%s: settings %s, setup %s", name, *m.MacOSSettings, *m.MacOSSetup)
		}
	}
}

func TestTeamSecretTeamID(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"fleet 4": `{"secret":"s","team_id":5}`,
		"fleet 5": `{"secret":"s","fleet_id":5}`,
	} {
		var s TeamSecret
		if err := json.Unmarshal([]byte(body), &s); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if s.Secret != "s" || s.TeamID != 5 {
			t.Errorf("%s: %+v, want team_id 5", name, s)
		}
	}
}

func TestHostSummaryRemovedCounts(t *testing.T) {
	t.Parallel()
	const platforms = `"platforms":[{"platform":"darwin","hosts_count":4},{"platform":"ubuntu","hosts_count":2},{"platform":"rhel","hosts_count":1}]`
	tests := []struct {
		name          string
		body          string
		mia, allLinux int
	}{
		// The server's own values win where it sends them.
		{"fleet 4", `{"mia_count":3,"missing_30_days_count":3,"all_linux_count":9,` + platforms + `}`, 3, 9},
		{"fleet 5", `{"missing_30_days_count":3,` + platforms + `}`, 3, 3},
		{"fleet 5 no platforms", `{"missing_30_days_count":0,"platforms":null}`, 0, 0},
	}
	for _, tc := range tests {
		var s HostSummary
		if err := json.Unmarshal([]byte(tc.body), &s); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if s.MIACount != tc.mia || s.AllLinuxCount != tc.allLinux {
			t.Errorf("%s: mia=%d all_linux=%d, want %d %d", tc.name, s.MIACount, s.AllLinuxCount, tc.mia, tc.allLinux)
		}
	}
}
