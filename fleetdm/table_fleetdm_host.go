package fleetdm

import (
	"context"
	"encoding/json" // For json.RawMessage
	"fmt"
	"net/url"
	"slices"
	"strconv"

	"github.com/turbot/steampipe-plugin-sdk/v6/grpc/proto"
	"github.com/turbot/steampipe-plugin-sdk/v6/plugin"
	"github.com/turbot/steampipe-plugin-sdk/v6/plugin/transform"
)

// HostUser represents a user on a specific host.
type HostUser struct {
	UID       int    `json:"uid"`
	Username  string `json:"username"`
	Type      string `json:"type"`
	Groupname string `json:"groupname"`
	Shell     string `json:"shell"`
}

// HostPolicy represents a policy's status on a specific host.
type HostPolicy struct {
	ID                    uint      `json:"id"`
	Name                  string    `json:"name"`
	Query                 string    `json:"query"`
	Critical              bool      `json:"critical"`
	Description           string    `json:"description"`
	AuthorID              *uint     `json:"author_id"`
	AuthorName            string    `json:"author_name"`
	AuthorEmail           string    `json:"author_email"`
	TeamID                *uint     `json:"team_id"`
	Resolution            string    `json:"resolution"`
	Platform              string    `json:"platform"`
	CalendarEventsEnabled bool      `json:"calendar_events_enabled"`
	Hidden                bool      `json:"hidden"` // Hidden from end users in Fleet Desktop (Fleet 4.94+)
	CreatedAt             FleetTime `json:"created_at"`
	UpdatedAt             FleetTime `json:"updated_at"`
	Response              string    `json:"response"` // e.g., "pass", "fail"
}

// UnmarshalJSON fills team_id from fleet_id, the only name Fleet 5 sends, so
// the policies column keeps its keys.
func (p *HostPolicy) UnmarshalJSON(data []byte) error {
	type hostPolicyJSON HostPolicy
	var raw struct {
		hostPolicyJSON
		FleetID *uint `json:"fleet_id"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*p = HostPolicy(raw.hostPolicyJSON)
	if p.TeamID == nil {
		p.TeamID = raw.FleetID
	}
	return nil
}

// HostLabel represents a label applied to a specific host.
type HostLabel struct {
	ID                  uint      `json:"id"`
	CreatedAt           FleetTime `json:"created_at"`
	UpdatedAt           FleetTime `json:"updated_at"`
	Name                string    `json:"name"`
	Description         string    `json:"description"`
	Query               string    `json:"query"`
	Platform            string    `json:"platform"`
	LabelType           string    `json:"label_type"`
	LabelMembershipType string    `json:"label_membership_type"`
	AuthorID            *uint     `json:"author_id,omitempty"`
}

// HostIssues represents the 'issues' object for a host.
type HostIssues struct {
	FailingPoliciesCount         int `json:"failing_policies_count"`
	CriticalVulnerabilitiesCount int `json:"critical_vulnerabilities_count"`
	TotalIssuesCount             int `json:"total_issues_count"`
}

// HostMDM represents the 'mdm' object for a host.
type HostMDM struct {
	EnrollmentStatus       string  `json:"enrollment_status"`
	DEPProfileError        bool    `json:"dep_profile_error"`
	ServerURL              *string `json:"server_url"`
	Name                   *string `json:"name"`
	EncryptionKeyAvailable bool    `json:"encryption_key_available"`
	ConnectedToFleet       *bool   `json:"connected_to_fleet"`
}

// DeviceMappingItem represents an item within the device_mapping array.
type DeviceMappingItem struct {
	Email  string `json:"email"`
	Source string `json:"source"`
}

// Host represents a FleetDM host.
// Refer to: https://fleetdm.com/docs/rest-api/rest-api#list-hosts
type Host struct {
	ID                          int                 `json:"id"`
	CreatedAt                   FleetTime           `json:"created_at"`
	UpdatedAt                   FleetTime           `json:"updated_at"`
	SoftwareUpdatedAt           *FleetTime          `json:"software_updated_at"`
	DetailUpdatedAt             FleetTime           `json:"detail_updated_at"`
	LabelUpdatedAt              FleetTime           `json:"label_updated_at"`
	PolicyUpdatedAt             FleetTime           `json:"policy_updated_at"`
	LastEnrolledAt              FleetTime           `json:"last_enrolled_at"`
	SeenTime                    FleetTime           `json:"seen_time"`
	RefetchRequested            bool                `json:"refetch_requested"`
	UUID                        string              `json:"uuid"`
	Hostname                    string              `json:"hostname"`
	DisplayName                 string              `json:"display_name"`
	DisplayText                 string              `json:"display_text"`
	ComputerName                string              `json:"computer_name"`
	Platform                    string              `json:"platform"`
	PlatformLike                string              `json:"platform_like"`
	OsVersion                   string              `json:"os_version"`
	Build                       string              `json:"build"`
	CodeName                    string              `json:"code_name"`
	Uptime                      int64               `json:"uptime"` // Nanoseconds
	Memory                      int64               `json:"memory"` // bytes
	CPUType                     string              `json:"cpu_type"`
	CPUSubtype                  string              `json:"cpu_subtype"`
	CPUBrand                    string              `json:"cpu_brand"`
	CPUPhysicalCores            int                 `json:"cpu_physical_cores"`
	CPULogicalCores             int                 `json:"cpu_logical_cores"`
	HardwareVendor              string              `json:"hardware_vendor"`
	HardwareModel               string              `json:"hardware_model"`
	HardwareVersion             string              `json:"hardware_version"`
	HardwareSerial              string              `json:"hardware_serial"`
	PrimaryIP                   string              `json:"primary_ip"`
	PrimaryMac                  string              `json:"primary_mac"`
	PublicIP                    string              `json:"public_ip"`
	OrbitVersion                *string             `json:"orbit_version"`
	FleetDesktopVersion         *string             `json:"fleet_desktop_version"`
	ScriptsEnabled              *bool               `json:"scripts_enabled"`
	OsqueryVersion              *string             `json:"osquery_version"`
	TeamID                      *int                `json:"team_id"`
	TeamName                    *string             `json:"team_name"`
	FleetID                     *int                `json:"fleet_id"`   // team_id since Fleet 4.82
	FleetName                   *string             `json:"fleet_name"` // team_name since Fleet 4.82
	TimeZone                    *string             `json:"timezone"`
	HardwareMarketingName       string              `json:"hardware_marketing_name"`
	GigsAllDiskSpace            *float64            `json:"gigs_all_disk_space"`
	DiskEncryptionEnabled       *bool               `json:"disk_encryption_enabled"`
	LastMDMCheckedInAt          *FleetTime          `json:"last_mdm_checked_in_at"`
	EndUsers                    []HostEndUser       `json:"end_users,omitempty"`
	DistributedInterval         *int                `json:"distributed_interval"`
	ConfigTLSRefresh            *int                `json:"config_tls_refresh"`
	LoggerTLSPeriod             *int                `json:"logger_tls_period"`
	PackStats                   *json.RawMessage    `json:"pack_stats"`
	GigsDiskSpaceAvailable      float64             `json:"gigs_disk_space_available"`
	PercentDiskSpaceAvailable   float64             `json:"percent_disk_space_available"`
	GigsTotalDiskSpace          float64             `json:"gigs_total_disk_space"`
	Status                      string              `json:"status"`
	Issues                      *HostIssues         `json:"issues"`
	MDM                         *HostMDM            `json:"mdm"`
	RefetchCriticalQueriesUntil *FleetTime          `json:"refetch_critical_queries_until"`
	LastRestartedAt             *FleetTime          `json:"last_restarted_at"`
	Users                       []HostUser          `json:"users,omitempty"`
	Policies                    []HostPolicy        `json:"policies,omitempty"`
	Labels                      []HostLabel         `json:"labels,omitempty"`
	DeviceMapping               []DeviceMappingItem `json:"device_mapping,omitempty"` // Updated from *json.RawMessage
}

// ListHostsResponse is the expected structure for the list hosts API call.
type ListHostsResponse struct {
	Hosts []Host `json:"hosts"`
}

// Custom transform to ensure MDM struct is marshalled to JSON string
func mdmToJSONString(ctx context.Context, d *transform.TransformData) (interface{}, error) {
	if d.Value == nil {
		return nil, nil
	}
	mdmData, ok := d.Value.(*HostMDM)
	if !ok {
		return nil, fmt.Errorf("mdmToJSONString: type assertion to *HostMDM failed for type %T", d.Value)
	}
	if mdmData == nil {
		return nil, nil
	}

	// Marshal the HostMDM struct
	jsonBytes, err := json.Marshal(mdmData)
	if err != nil {
		return nil, err
	}
	return string(jsonBytes), nil
}

// Custom transform to ensure other JSONB fields are marshalled correctly
func arrayOrObjectToJSONString(ctx context.Context, d *transform.TransformData) (interface{}, error) {
	if d.Value == nil {
		return nil, nil
	}
	// This function can handle slices of structs (like Users, Policies, Labels, DeviceMapping)
	// or pointers to structs (like Issues, PackStats if it were a struct).
	// It will also handle *json.RawMessage directly if that's what PackStats remains.
	jsonBytes, err := json.Marshal(d.Value)
	if err != nil {
		plugin.Logger(ctx).Error("arrayOrObjectToJSONString", "json_marshal_error", err, "value_type", fmt.Sprintf("%T", d.Value))
		return nil, err
	}
	return string(jsonBytes), nil
}

func tableFleetdmHost(ctx context.Context) *plugin.Table {
	return &plugin.Table{
		Name:        "fleetdm_host",
		Description: "Information about hosts managed by FleetDM.",
		List: &plugin.ListConfig{
			Hydrate: listHosts,
			KeyColumns: []*plugin.KeyColumn{
				{Name: "query", Require: plugin.Optional},                 // Search by hostname, serial, uuid, ip, email
				{Name: "team_id", Require: plugin.Optional},               // Filter by team (Fleet Premium)
				{Name: "status", Require: plugin.Optional},                // Filter by host status
				{Name: "os_version_id", Require: plugin.Optional},         // Filter by OS version ID
				{Name: "vulnerability", Require: plugin.Optional},         // Filter by CVE
				{Name: "software_version_id", Require: plugin.Optional},   // Filter by software version ID
				{Name: "software_title_id", Require: plugin.Optional},     // Filter by software title ID
				{Name: "policy_id", Require: plugin.Optional},             // Filter by policy ID
				{Name: "policy_response", Require: plugin.Optional},       // Requires policy_id. 'passing' or 'failing'
				{Name: "mdm_enrollment_status", Require: plugin.Optional}, // Filter by MDM enrollment status
				{Name: "low_disk_space", Require: plugin.Optional},        // Filter by low disk space threshold (Fleet Premium)
			},
		},
		Columns: []*plugin.Column{
			// Core Identification
			{Name: "id", Type: proto.ColumnType_INT, Description: "The unique ID of the host."},
			{Name: "hostname", Type: proto.ColumnType_STRING, Description: "The hostname of the host."},
			{Name: "uuid", Type: proto.ColumnType_STRING, Description: "The unique UUID of the host."},
			{Name: "display_name", Type: proto.ColumnType_STRING, Description: "The display name of the host."},
			{Name: "display_text", Type: proto.ColumnType_STRING, Description: "The display text for the host (often same as hostname or display_name)."},
			{Name: "computer_name", Type: proto.ColumnType_STRING, Description: "The computer name of the host."},

			// Status and Timestamps
			{Name: "status", Type: proto.ColumnType_STRING, Description: "The current status of the host (online, offline, mia)."},
			{Name: "seen_time", Type: proto.ColumnType_TIMESTAMP, Transform: transform.FromField("SeenTime").Transform(flexibleTimeTransform), Description: "Timestamp when the host was last seen by Fleet."},
			{Name: "created_at", Type: proto.ColumnType_TIMESTAMP, Transform: transform.FromField("CreatedAt").Transform(flexibleTimeTransform), Description: "Timestamp when the host was created in Fleet."},
			{Name: "updated_at", Type: proto.ColumnType_TIMESTAMP, Transform: transform.FromField("UpdatedAt").Transform(flexibleTimeTransform), Description: "Timestamp when the host record was last updated in Fleet."},
			{Name: "software_updated_at", Type: proto.ColumnType_TIMESTAMP, Transform: transform.FromField("SoftwareUpdatedAt").Transform(flexibleTimeTransform), Description: "Timestamp when the host software inventory was last updated."},
			{Name: "detail_updated_at", Type: proto.ColumnType_TIMESTAMP, Transform: transform.FromField("DetailUpdatedAt").Transform(flexibleTimeTransform), Description: "Timestamp when the host details were last updated."},
			{Name: "label_updated_at", Type: proto.ColumnType_TIMESTAMP, Transform: transform.FromField("LabelUpdatedAt").Transform(flexibleTimeTransform), Description: "Timestamp when the host labels were last updated."},
			{Name: "policy_updated_at", Type: proto.ColumnType_TIMESTAMP, Transform: transform.FromField("PolicyUpdatedAt").Transform(flexibleTimeTransform), Description: "Timestamp when the host policy status was last updated."},
			{Name: "last_enrolled_at", Type: proto.ColumnType_TIMESTAMP, Transform: transform.FromField("LastEnrolledAt").Transform(flexibleTimeTransform), Description: "Timestamp when the host last enrolled."},
			{Name: "last_restarted_at", Type: proto.ColumnType_TIMESTAMP, Transform: transform.FromField("LastRestartedAt").Transform(flexibleTimeTransform), Description: "Timestamp of the last host restart event."},
			{Name: "refetch_requested", Type: proto.ColumnType_BOOL, Description: "Indicates if a refetch of host details has been requested."},
			{Name: "refetch_critical_queries_until", Type: proto.ColumnType_TIMESTAMP, Transform: transform.FromField("RefetchCriticalQueriesUntil").Transform(flexibleTimeTransform), Description: "Timestamp until which critical queries will be refetched for this host."},

			// OS and Platform
			{Name: "platform", Type: proto.ColumnType_STRING, Description: "The platform of the host (e.g., 'darwin', 'windows', 'linux')."},
			{Name: "platform_like", Type: proto.ColumnType_STRING, Description: "Platform-like classification (e.g., 'darwin')."},
			{Name: "os_version", Type: proto.ColumnType_STRING, Description: "The operating system version."},
			{Name: "build", Type: proto.ColumnType_STRING, Description: "The operating system build string."},
			{Name: "code_name", Type: proto.ColumnType_STRING, Description: "The OS code name."},
			{Name: "osquery_version", Type: proto.ColumnType_STRING, Description: "The version of osquery running on the host."},
			{Name: "orbit_version", Type: proto.ColumnType_STRING, Description: "The version of Orbit running on the host."},
			{Name: "fleet_desktop_version", Type: proto.ColumnType_STRING, Description: "The version of Fleet Desktop running on the host."},
			{Name: "scripts_enabled", Type: proto.ColumnType_BOOL, Description: "Indicates if running scripts is enabled for this host via Fleet."},

			// Hardware
			{Name: "uptime", Type: proto.ColumnType_INT, Description: "Uptime of the host in nanoseconds."},
			{Name: "memory", Type: proto.ColumnType_INT, Description: "Total physical memory in bytes."},
			{Name: "cpu_type", Type: proto.ColumnType_STRING, Description: "CPU type."},
			{Name: "cpu_subtype", Type: proto.ColumnType_STRING, Description: "CPU subtype."},
			{Name: "cpu_brand", Type: proto.ColumnType_STRING, Description: "CPU brand string."},
			{Name: "cpu_physical_cores", Type: proto.ColumnType_INT, Description: "Number of physical CPU cores."},
			{Name: "cpu_logical_cores", Type: proto.ColumnType_INT, Description: "Number of logical CPU cores."},
			{Name: "hardware_vendor", Type: proto.ColumnType_STRING, Description: "Hardware vendor."},
			{Name: "hardware_model", Type: proto.ColumnType_STRING, Description: "Hardware model."},
			{Name: "hardware_version", Type: proto.ColumnType_STRING, Description: "Hardware version."},
			{Name: "hardware_serial", Type: proto.ColumnType_STRING, Description: "Hardware serial number."},
			{Name: "hardware_marketing_name", Type: proto.ColumnType_STRING, Description: "Marketing name of the hardware model (e.g., 'MacBook Pro (14-inch, 2023)')."},
			{Name: "timezone", Type: proto.ColumnType_STRING, Transform: transform.FromField("TimeZone"), Description: "Time zone reported by the host."},
			{Name: "disk_encryption_enabled", Type: proto.ColumnType_BOOL, Description: "Whether disk encryption is enabled on the host. Null when not reported."},
			{Name: "last_mdm_checked_in_at", Type: proto.ColumnType_TIMESTAMP, Transform: transform.FromField("LastMDMCheckedInAt").Transform(flexibleTimeTransform), Description: "Timestamp of the host's last MDM check-in."},

			// Network
			{Name: "primary_ip", Type: proto.ColumnType_IPADDR, Transform: transform.FromField("PrimaryIP").Transform(ipAddrTransform), Description: "The primary IP address of the host."},
			{Name: "primary_mac", Type: proto.ColumnType_STRING, Description: "The primary MAC address of the host."},
			{Name: "public_ip", Type: proto.ColumnType_IPADDR, Transform: transform.FromField("PublicIP").Transform(ipAddrTransform), Description: "The public IP address of the host."},
			// Fleet Configuration
			{Name: "team_id", Type: proto.ColumnType_INT, Transform: transform.FromField("FleetID", "TeamID"), Description: "The ID of the team (fleet) the host belongs to, if any."},
			{Name: "team_name", Type: proto.ColumnType_STRING, Transform: transform.FromField("FleetName", "TeamName"), Description: "The name of the team (fleet) the host belongs to, if any."},
			{Name: "distributed_interval", Type: proto.ColumnType_INT, Description: "The distributed query interval for the host."},
			{Name: "config_tls_refresh", Type: proto.ColumnType_INT, Description: "The config TLS refresh interval."},
			{Name: "logger_tls_period", Type: proto.ColumnType_INT, Description: "The logger TLS period."},
			{Name: "pack_stats", Type: proto.ColumnType_JSON, Transform: transform.FromField("PackStats").Transform(arrayOrObjectToJSONString), Description: "Statistics for query packs on the host."},
			// Disk Space
			{Name: "gigs_disk_space_available", Type: proto.ColumnType_DOUBLE, Description: "Gigabytes of disk space available."},
			{Name: "percent_disk_space_available", Type: proto.ColumnType_DOUBLE, Description: "Percentage of disk space available. JSON sample shows int, using float64 for flexibility."},
			{Name: "gigs_total_disk_space", Type: proto.ColumnType_DOUBLE, Description: "Total gigabytes of disk space."},
			{Name: "gigs_all_disk_space", Type: proto.ColumnType_DOUBLE, Description: "Total gigabytes across all disks (Linux)."},
			// Issues, MDM, Users, Policies, Labels
			{Name: "issues", Type: proto.ColumnType_JSON, Transform: transform.FromField("Issues").Transform(arrayOrObjectToJSONString), Description: "Host issues summary (failing policies, vulnerabilities)."},
			{Name: "mdm", Type: proto.ColumnType_JSON, Transform: transform.FromField("MDM").Transform(mdmToJSONString), Description: "Mobile Device Management (MDM) information for the host."},
			{Name: "users", Type: proto.ColumnType_JSON, Transform: transform.FromField("Users").Transform(arrayOrObjectToJSONString), Description: "Users on this host. Only fetched when this column is selected."},
			{Name: "policies", Type: proto.ColumnType_JSON, Transform: transform.FromField("Policies").Transform(arrayOrObjectToJSONString), Description: "Policy compliance status for this host. Only fetched when this column is selected."},
			{Name: "labels", Type: proto.ColumnType_JSON, Transform: transform.FromField("Labels").Transform(arrayOrObjectToJSONString), Description: "Labels applied to this host. Only fetched when this column is selected."},
			{Name: "device_mapping", Type: proto.ColumnType_JSON, Transform: transform.FromField("DeviceMapping").Transform(arrayOrObjectToJSONString), Description: "Device mapping (end user emails and their source). Only fetched when this column is selected."},
			{Name: "end_users", Type: proto.ColumnType_JSON, Transform: transform.FromField("EndUsers").Transform(arrayOrObjectToJSONString), Description: "End users associated with the host via IdP or other mappings. Only fetched when this column is selected (Fleet 4.93+)."},

			// Query parameters that can be used for filtering (key columns)
			{Name: "query", Type: proto.ColumnType_STRING, Transform: transform.FromQual("query"), Description: "Search query keywords. Searchable fields include hostname, hardware_serial, uuid, ipv4, and email. Set in WHERE clause."},
			{Name: "os_version_id", Type: proto.ColumnType_INT, Transform: transform.FromQual("os_version_id"), Description: "Filter by OS version ID. Set in WHERE clause."},
			{Name: "vulnerability", Type: proto.ColumnType_STRING, Transform: transform.FromQual("vulnerability"), Description: "Filter by CVE identifier (e.g., 'cve-2021-44228'). Set in WHERE clause."},
			{Name: "software_version_id", Type: proto.ColumnType_INT, Transform: transform.FromQual("software_version_id"), Description: "Filter by software version ID. Set in WHERE clause."},
			{Name: "software_title_id", Type: proto.ColumnType_INT, Transform: transform.FromQual("software_title_id"), Description: "Filter by software title ID. Set in WHERE clause."},
			{Name: "policy_id", Type: proto.ColumnType_INT, Transform: transform.FromQual("policy_id"), Description: "Filter by policy ID. Set in WHERE clause."},
			{Name: "policy_response", Type: proto.ColumnType_STRING, Transform: transform.FromQual("policy_response"), Description: "Filter by policy response. Requires policy_id. Options: 'passing', 'failing'. Set in WHERE clause."},
			{Name: "mdm_enrollment_status", Type: proto.ColumnType_STRING, Transform: transform.FromQual("mdm_enrollment_status"), Description: "Filter by MDM enrollment status: 'manual', 'automatic', 'personal', 'manual-personal' (Fleet 4.94+), 'enrolled', 'pending', 'unenrolled'. Set in WHERE clause."},
			{Name: "low_disk_space", Type: proto.ColumnType_INT, Transform: transform.FromQual("low_disk_space"), Description: "Filter hosts with less than N GB free disk space (1-100, Fleet Premium). Set in WHERE clause."},
		},
	}
}

// hostPopulationParams maps the host columns that Fleet only fills on request
// to the query parameter that requests them. Each costs Fleet extra work per
// host, so it is only sent when the column is wanted.
var hostPopulationParams = []struct{ column, param string }{
	{"device_mapping", "device_mapping"},
	{"policies", "populate_policies"},
	{"users", "populate_users"},
	{"labels", "populate_labels"},
	{"end_users", "populate_end_users"},
}

// addHostPopulationParams requests the optional host data for each column
// wanted reports true.
func addHostPopulationParams(params url.Values, wanted func(column string) bool) {
	for _, p := range hostPopulationParams {
		if wanted(p.column) {
			params.Add(p.param, "true")
		}
	}
}

// listHosts fetches a list of hosts from the FleetDM API.
func listHosts(ctx context.Context, d *plugin.QueryData, h *plugin.HydrateData) (interface{}, error) {
	client, err := getClient(ctx, d)
	if err != nil {
		plugin.Logger(ctx).Error("fleetdm_host.listHosts", "connection_error", err)
		return nil, err
	}

	err = paginatedList(ctx, d, 100, func(ctx context.Context, page, perPage int) ([]Host, *ListMeta, error) {
		params := url.Values{}
		params.Add("page", strconv.Itoa(page))
		params.Add("per_page", strconv.Itoa(perPage))
		params.Add("order_key", "id")
		params.Add("order_direction", "asc") // Ascending ID keeps offset paging stable while iterating

		addHostPopulationParams(params, func(column string) bool {
			return slices.Contains(d.QueryContext.Columns, column)
		})

		// Apply key column filters
		if d.EqualsQuals["query"] != nil {
			params.Add("query", d.EqualsQuals["query"].GetStringValue())
		}
		if d.EqualsQuals["team_id"] != nil {
			client.addFleetIDParam(ctx, d, params, strconv.FormatInt(d.EqualsQuals["team_id"].GetInt64Value(), 10))
		}
		if d.EqualsQuals["status"] != nil {
			params.Add("status", d.EqualsQuals["status"].GetStringValue())
		}
		if d.EqualsQuals["os_version_id"] != nil {
			params.Add("os_version_id", strconv.FormatInt(d.EqualsQuals["os_version_id"].GetInt64Value(), 10))
		}
		if d.EqualsQuals["vulnerability"] != nil {
			params.Add("vulnerability", d.EqualsQuals["vulnerability"].GetStringValue())
		}
		if d.EqualsQuals["software_version_id"] != nil {
			params.Add("software_version_id", strconv.FormatInt(d.EqualsQuals["software_version_id"].GetInt64Value(), 10))
		}
		if d.EqualsQuals["software_title_id"] != nil {
			params.Add("software_title_id", strconv.FormatInt(d.EqualsQuals["software_title_id"].GetInt64Value(), 10))
		}
		if d.EqualsQuals["policy_id"] != nil {
			params.Add("policy_id", strconv.FormatInt(d.EqualsQuals["policy_id"].GetInt64Value(), 10))
		}
		if d.EqualsQuals["policy_response"] != nil {
			params.Add("policy_response", d.EqualsQuals["policy_response"].GetStringValue())
		}
		if d.EqualsQuals["mdm_enrollment_status"] != nil {
			params.Add("mdm_enrollment_status", d.EqualsQuals["mdm_enrollment_status"].GetStringValue())
		}
		if d.EqualsQuals["low_disk_space"] != nil {
			params.Add("low_disk_space", strconv.FormatInt(d.EqualsQuals["low_disk_space"].GetInt64Value(), 10))
		}

		plugin.Logger(ctx).Debug("fleetdm_host.listHosts", "request_params", params.Encode())

		var response ListHostsResponse
		if err := client.Get(ctx, "hosts", params, &response); err != nil {
			plugin.Logger(ctx).Error("fleetdm_host.listHosts", "api_error", err, "page", page, "params", params.Encode())
			return nil, nil, err
		}
		// GET /hosts does not document a meta object for pagination.
		return response.Hosts, nil, nil
	})
	if err != nil {
		return nil, err
	}

	return nil, nil
}
