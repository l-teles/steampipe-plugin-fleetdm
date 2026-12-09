package fleetdm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/turbot/steampipe-plugin-sdk/v6/plugin"
)

// endpointFamily identifies a group of FleetDM API endpoints that were renamed
// upstream (teams -> fleets, queries -> reports). Old servers (<= v4.x) only
// serve the old paths; new servers may drop the old paths entirely, so the
// plugin resolves which generation a server speaks at query time and caches
// the answer per connection.
type endpointFamily string

const (
	famFleets        endpointFamily = "fleets"         // fleets <- teams
	famReports       endpointFamily = "reports"        // reports <- queries
	famFleetPolicies endpointFamily = "fleet_policies" // fleets/%d/policies <- teams/%d/policies; Fleet 4 only
	famFleetSecrets  endpointFamily = "fleet_secrets"  // fleets/%d/secrets <- teams/%d/secrets
	famFleetUsers    endpointFamily = "fleet_users"    // fleets/%d/users <- teams/%d/users
	famFleet         endpointFamily = "fleet"          // fleets/%d <- teams/%d
	famReport        endpointFamily = "report"         // reports/%d <- queries/%d
	famReportResults endpointFamily = "report_results" // reports/%d/report <- queries/%d/report
	famABTokens      endpointFamily = "ab_tokens"      // ab_tokens <- abm_tokens
)

// endpointPaths maps a family to {newPathFormat, oldPathFormat}. The formats
// may contain fmt verbs filled from GetCompat's pathArgs.
var endpointPaths = map[endpointFamily][2]string{
	famFleets:        {"fleets", "teams"},
	famReports:       {"reports", "queries"},
	famFleetPolicies: {"fleets/%d/policies", "teams/%d/policies"},
	famFleetSecrets:  {"fleets/%d/secrets", "teams/%d/secrets"},
	famFleetUsers:    {"fleets/%d/users", "teams/%d/users"},
	famFleet:         {"fleets/%d", "teams/%d"},
	famReport:        {"reports/%d", "queries/%d"},
	famReportResults: {"reports/%d/report", "queries/%d/report"},
	famABTokens:      {"ab_tokens", "abm_tokens"},
}

// is404 reports whether err is a *FleetAPIError with a 404 status.
func is404(err error) bool {
	var apiErr *FleetAPIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound
}

// isGone reports whether err is a *FleetAPIError with a 410 status, which
// Fleet 5 returns for removed paths.
func isGone(err error) bool {
	var apiErr *FleetAPIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusGone
}

// isInvalidArgument reports whether err is a *FleetAPIError for a rejected
// parameter: Fleet answers 422, and its docs say 400.
func isInvalidArgument(err error) bool {
	var apiErr *FleetAPIError
	return errors.As(err, &apiErr) && (apiErr.StatusCode == http.StatusUnprocessableEntity || apiErr.StatusCode == http.StatusBadRequest)
}

// resolveCompat is the pure decision core behind GetCompat, extracted so it
// can be unit-tested without SDK plumbing.
//
// cached is the previously resolved generation for the family (nil if not yet
// resolved). When cached, exactly one request is made against that generation
// and its result is returned verbatim — a genuine 404 (e.g. a deleted id) must
// surface/ignore normally, never flip the generation.
//
// When not cached, the NEW path is tried first. Resolution only happens on a
// definitive signal:
//   - new path succeeds            -> useNew=true
//   - new path 404, old succeeds   -> useNew=false
//   - new path 404, old 410        -> new path's 404 returned, useNew=true
//     (Fleet 5 answers removed paths with 410)
//   - new path 404, old also errs  -> old error returned, nothing resolved
//     (could be a genuine 404 on both generations)
//   - new path non-404 error       -> error returned, nothing resolved
//     (401/403/5xx say nothing about the generation)
//
// The returned useNew is non-nil only when this call resolved the generation.
func resolveCompat(tryNew, tryOld func() error, cached *bool) (useNew *bool, err error) {
	if cached != nil {
		if *cached {
			return nil, tryNew()
		}
		return nil, tryOld()
	}

	if err := tryNew(); err != nil {
		if !is404(err) {
			return nil, err
		}
		if oldErr := tryOld(); oldErr != nil {
			if isGone(oldErr) {
				// Fleet 5 removed the old path, so the new path's 404 is a
				// genuine miss.
				resolved := true
				return &resolved, err
			}
			return nil, oldErr
		}
		resolved := false
		return &resolved, nil
	}
	resolved := true
	return &resolved, nil
}

// GetCompat performs a GET against a renamed endpoint family, transparently
// falling back from the new path to the old one on 404 and caching the
// resolved generation in the connection cache (which is already scoped
// per-connection, so the key needs no connection name).
func (c *FleetDMClient) GetCompat(ctx context.Context, d *plugin.QueryData, fam endpointFamily, pathArgs []any, params url.Values, target any) error {
	paths, ok := endpointPaths[fam]
	if !ok {
		return fmt.Errorf("endpoint_compat: unknown endpoint family %q", fam)
	}
	newPath, oldPath := paths[0], paths[1]
	if len(pathArgs) > 0 {
		newPath = fmt.Sprintf(newPath, pathArgs...)
		oldPath = fmt.Sprintf(oldPath, pathArgs...)
	}

	cacheKey := "endpoint_family/" + string(fam)
	var cached *bool
	if v, ok := d.ConnectionCache.Get(ctx, cacheKey); ok {
		if b, ok := v.(bool); ok {
			cached = &b
		}
	}

	useNew, err := resolveCompat(
		func() error { return c.Get(ctx, newPath, params, target) },
		func() error { return c.Get(ctx, oldPath, params, target) },
		cached,
	)
	if useNew != nil {
		plugin.Logger(ctx).Info("endpoint_compat", "family", fam, "use_new", *useNew)
		if cerr := d.ConnectionCache.Set(ctx, cacheKey, *useNew); cerr != nil {
			plugin.Logger(ctx).Warn("endpoint_compat", "connection_cache_set_error", cerr, "family", fam)
		}
	}
	return err
}

// coalesceSlice returns newer when it has elements, otherwise older. Used to
// read response envelopes that renamed their key (e.g. "fleets" vs "teams")
// without caring which generation answered.
func coalesceSlice[T any](newer, older []T) []T {
	if len(newer) > 0 {
		return newer
	}
	return older
}

// fleetIDParamForVersion returns the query parameter that filters by fleet
// (formerly team) for a server version. Fleet 4.82 renamed team_id to fleet_id
// and rejects requests carrying both, but its user list still reads only
// team_id; every endpoint takes fleet_id from 4.83, and Fleet 5 rejects
// team_id. team_id stays accepted on every 4.x, so it is the fallback for
// older or unknown versions.
func fleetIDParamForVersion(version string) string {
	major, minor, ok := parseMajorMinor(version)
	if !ok {
		return "team_id"
	}
	if major > 4 || (major == 4 && minor >= 83) {
		return "fleet_id"
	}
	return "team_id"
}

// parseMajorMinor reads the major and minor numbers of a Fleet version such
// as "4.95.0" or "v5.0.0-rc1".
func parseMajorMinor(version string) (major, minor int, ok bool) {
	parts := strings.SplitN(strings.TrimPrefix(strings.TrimSpace(version), "v"), ".", 3)
	if len(parts) < 2 {
		return 0, 0, false
	}
	major, err1 := strconv.Atoi(parts[0])
	minor, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || major < 1 {
		return 0, 0, false
	}
	return major, minor, true
}

// serverVersionCacheKey holds the server version in the connection cache.
const serverVersionCacheKey = "server_version"

// versionLookupRetry is how long a failed version lookup is remembered, so a
// failing server is not asked again for every page.
const versionLookupRetry = 30 * time.Second

// serverVersion returns the Fleet version the server reports, from the
// authenticated GET /api/v1/fleet/version and cached per connection for an
// hour; "" means unknown. A refusal (401, 403, 404) or an unusable version is cached like a
// version, other failures only for versionLookupRetry.
func (c *FleetDMClient) serverVersion(ctx context.Context, d *plugin.QueryData) string {
	if v, ok := d.ConnectionCache.Get(ctx, serverVersionCacheKey); ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	var info VersionInfo
	version, ttl := "", time.Hour
	if err := c.Get(ctx, "version", nil, &info); err != nil {
		plugin.Logger(ctx).Warn("serverVersion", "version_lookup_error", err)
		if !isRefusal(err) {
			ttl = versionLookupRetry
		}
	} else if _, _, ok := parseMajorMinor(info.Version); ok {
		version = info.Version
	} else {
		plugin.Logger(ctx).Warn("serverVersion", "unusable_version", info.Version)
	}
	if err := d.ConnectionCache.SetWithTTL(ctx, serverVersionCacheKey, version, ttl); err != nil {
		plugin.Logger(ctx).Warn("serverVersion", "connection_cache_set_error", err)
	}
	return version
}

// isRefusal reports whether err is a 401, 403 or 404 from Fleet.
func isRefusal(err error) bool {
	var apiErr *FleetAPIError
	return errors.As(err, &apiErr) && (apiErr.StatusCode == http.StatusUnauthorized ||
		apiErr.StatusCode == http.StatusForbidden || apiErr.StatusCode == http.StatusNotFound)
}

// isFleet5 reports whether the server runs Fleet 5 or later. An unknown
// version counts as Fleet 4, so Fleet 4 servers keep working as before.
func (c *FleetDMClient) isFleet5(ctx context.Context, d *plugin.QueryData) bool {
	major, _, ok := parseMajorMinor(c.serverVersion(ctx, d))
	return ok && major >= 5
}

// versionBefore reports whether the server is known to run a Fleet older
// than major.minor; false when its version is unknown.
func (c *FleetDMClient) versionBefore(ctx context.Context, d *plugin.QueryData, major, minor int) bool {
	got, gotMinor, ok := parseMajorMinor(c.serverVersion(ctx, d))
	return ok && (got < major || (got == major && gotMinor < minor))
}

// addFleetIDParam sets the fleet/team filter under the name the server
// expects for its version.
func (c *FleetDMClient) addFleetIDParam(ctx context.Context, d *plugin.QueryData, params url.Values, id string) {
	params.Set(fleetIDParamForVersion(c.serverVersion(ctx, d)), id)
}

// secretsExposed reports whether the connection opted in to secret material
// with expose_secrets = true; unset means no.
func secretsExposed(d *plugin.QueryData) bool {
	config := GetConfig(d.Connection)
	return config.ExposeSecrets != nil && *config.ExposeSecrets
}

// requireExposeSecrets gates tables that return live secret material behind
// the expose_secrets connection config flag.
func requireExposeSecrets(d *plugin.QueryData) error {
	if secretsExposed(d) {
		return nil
	}
	return errors.New("this table returns live secrets; set expose_secrets = true in the fleetdm connection config to query it")
}

// itemIfSecretsExposed returns the list item only when expose_secrets is set,
// so columns that may carry credentials read NULL otherwise. No extra API call
// is made.
func itemIfSecretsExposed(ctx context.Context, d *plugin.QueryData, h *plugin.HydrateData) (interface{}, error) {
	if !secretsExposed(d) {
		return nil, nil
	}
	return h.Item, nil
}

// nullURLKeys sets the named keys of a JSON object to null, for URL fields
// that can embed credentials (user:token@host, ?token=) when expose_secrets
// is off. Anything that is not an object is returned unchanged.
func nullURLKeys(v any, keys ...string) any {
	m, ok := v.(map[string]any)
	if !ok {
		return v
	}
	for _, k := range keys {
		if _, ok := m[k]; ok {
			m[k] = nil
		}
	}
	return m
}

// nullURLKeysEach applies nullURLKeys to every object in a JSON array.
func nullURLKeysEach(v any, keys ...string) any {
	items, ok := v.([]any)
	if !ok {
		return v
	}
	for i := range items {
		items[i] = nullURLKeys(items[i], keys...)
	}
	return items
}

// nullURLKeysRaw is nullURLKeys for a raw JSON object.
func nullURLKeysRaw(raw json.RawMessage, keys ...string) json.RawMessage {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil || m == nil {
		return raw
	}
	out, err := json.Marshal(nullURLKeys(m, keys...))
	if err != nil {
		return raw
	}
	return out
}

// isPremiumError classifies err as a Fleet Premium licensing failure: a 402,
// or a 400/403 whose body mentions a license/premium requirement.
func isPremiumError(err error) bool {
	var apiErr *FleetAPIError
	if !errors.As(err, &apiErr) {
		return false
	}
	switch apiErr.StatusCode {
	case http.StatusPaymentRequired:
		return true
	case http.StatusBadRequest, http.StatusForbidden:
		snippet := strings.ToLower(apiErr.Snippet)
		return strings.Contains(snippet, "license") || strings.Contains(snippet, "premium")
	}
	return false
}

// isMDMOffError classifies err as Fleet refusing an MDM endpoint because MDM
// is not turned on.
func isMDMOffError(err error) bool {
	var apiErr *FleetAPIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusBadRequest {
		return false
	}
	return strings.Contains(strings.ToLower(apiErr.Snippet), "mdm features aren't turned on")
}

// handleUnavailableFeature returns true when err means the feature behind a
// table is not available on this server (Fleet Premium license missing, or
// MDM turned off), so the query should yield zero rows instead of failing.
// It logs one Warn per connection+table, deduped via the connection cache.
func handleUnavailableFeature(ctx context.Context, d *plugin.QueryData, table string, err error) bool {
	if !isPremiumError(err) && !isMDMOffError(err) {
		return false
	}
	cacheKey := "unavailable_warned/" + table
	if d != nil && d.ConnectionCache != nil {
		if _, warned := d.ConnectionCache.Get(ctx, cacheKey); warned {
			return true
		}
		if cerr := d.ConnectionCache.Set(ctx, cacheKey, true); cerr != nil {
			plugin.Logger(ctx).Warn("handleUnavailableFeature", "connection_cache_set_error", cerr, "table", table)
		}
	}
	plugin.Logger(ctx).Warn("handleUnavailableFeature", "table", table, "feature_unavailable", err.Error())
	return true
}

// onlyQuals reports whether every key-column qual in the query is one of
// allowed, so a direct lookup cannot skip a filter the list would apply.
func onlyQuals(d *plugin.QueryData, allowed ...string) bool {
	for column := range d.Quals {
		if !slices.Contains(allowed, column) {
			return false
		}
	}
	return true
}

// streamByID streams the single row fetch returns, from a list call. A 404
// yields no rows (via the ignore config), as does a feature that is not
// available on this server.
func streamByID(ctx context.Context, d *plugin.QueryData, table string, fetch plugin.HydrateFunc) (interface{}, error) {
	row, err := fetch(ctx, d, nil)
	if err != nil {
		if handleUnavailableFeature(ctx, d, table, err) {
			return nil, nil
		}
		return nil, err
	}
	if row != nil {
		d.StreamListItem(ctx, row)
	}
	return nil, nil
}
