package wireless

import (
	"context"
	"time"
)

type Band string

const (
	Band2GHz Band = "2.4ghz"
	Band5GHz Band = "5ghz"
	Band6GHz Band = "6ghz"
)

type Security string

const (
	WPA2       Security = "wpa2-personal"
	WPA3       Security = "wpa3-personal"
	Transition Security = "wpa2-wpa3-personal"
)

type Device struct {
	Vendor   string `json:"vendor"`
	Model    string `json:"model"`
	Board    string `json:"board,omitempty"`
	Firmware string `json:"firmware"`
	Hostname string `json:"hostname,omitempty"`
	Country  string `json:"country,omitempty"`
}

type Capabilities struct {
	Bands             []Band                     `json:"bands"`
	WLANs             bool                       `json:"wlans"`
	Radios            bool                       `json:"radios"`
	Clients           bool                       `json:"clients"`
	ClientDisconnect  bool                       `json:"client_disconnect,omitempty"`
	Neighbors         bool                       `json:"neighbors"`
	Survey            bool                       `json:"survey"`
	Scan              bool                       `json:"active_scan"`
	WLANWrite         bool                       `json:"wlan_write"`
	RadioWrite        bool                       `json:"radio_write"`
	PPSK              bool                       `json:"ppsk"`
	CredentialVLAN    bool                       `json:"credential_vlan"`
	Rotate            bool                       `json:"rotate_credentials"`
	ChangeSetWrite    bool                       `json:"change_set_write,omitempty"`
	Regulatory        bool                       `json:"regulatory,omitempty"`
	RegulatoryWrite   bool                       `json:"regulatory_write,omitempty"`
	RadioCapabilities map[string]RadioCapability `json:"radio_capabilities,omitempty"`
}

type RadioCapability struct {
	RadioWrite         bool  `json:"radio_write"`
	ActiveScan         bool  `json:"active_scan"`
	ScanFrequenciesMHz []int `json:"scan_frequencies_mhz,omitempty"`
}

type Credential struct {
	Passphrase string `json:"passphrase"`
	VLAN       *int   `json:"vlan,omitempty"`
}

type WLAN struct {
	SSID        string       `json:"ssid"`
	Security    Security     `json:"security"`
	Bands       []Band       `json:"bands"`
	VLAN        *int         `json:"vlan,omitempty"`
	Credentials []Credential `json:"credentials,omitempty"`
}

type WLANState struct {
	SSID            string     `json:"ssid"`
	Security        Security   `json:"security,omitempty"`
	NativeSecurity  string     `json:"native_security,omitempty"`
	Bands           []Band     `json:"bands"`
	VLAN            *int       `json:"vlan,omitempty"`
	CredentialCount *int       `json:"credential_count,omitempty"`
	Inconsistent    bool       `json:"inconsistent,omitempty"`
	Instances       []Instance `json:"instances"`
}

type Instance struct {
	RadioID      string   `json:"radio_id"`
	Band         Band     `json:"band,omitempty"`
	Interface    string   `json:"interface,omitempty"`
	BSSID        string   `json:"bssid,omitempty"`
	FrequencyMHz *int     `json:"frequency_mhz,omitempty"`
	WidthMHz     *int     `json:"width_mhz,omitempty"`
	Networks     []string `json:"networks"`
	VLAN         *int     `json:"vlan,omitempty"`

	// Per-BSS display details are optional and do not change the v1 wire contract.
	Security         Security          `json:"-"`
	NativeSecurity   string            `json:"-"`
	CredentialCount  *int              `json:"-"`
	VLANDestinations []VLANDestination `json:"-"`
}

type VLANDestination struct {
	ID   int
	Name string
}

type Radio struct {
	ID           string    `json:"id"`
	Band         Band      `json:"band,omitempty"`
	PHY          string    `json:"phy,omitempty"`
	MAC          string    `json:"mac,omitempty"`
	Enabled      *bool     `json:"enabled,omitempty"`
	Up           *bool     `json:"up,omitempty"`
	Country      string    `json:"country,omitempty"`
	Channel      *int      `json:"channel,omitempty"`
	FrequencyMHz *int      `json:"frequency_mhz,omitempty"`
	WidthMHz     *int      `json:"width_mhz,omitempty"`
	NativeWidth  string    `json:"native_width,omitempty"`
	TxPowerDBm   *int      `json:"tx_power_dbm,omitempty"`
	Channels     []Channel `json:"channels,omitempty"`
	Config       struct {
		Channel    string `json:"channel,omitempty"`
		Width      string `json:"width,omitempty"`
		TxPowerDBm *int   `json:"tx_power_dbm,omitempty"`
	} `json:"configured"`
}

type Channel struct {
	Number        int      `json:"channel"`
	FrequencyMHz  int      `json:"frequency_mhz"`
	MaxTxPowerDBm *float64 `json:"max_tx_power_dbm,omitempty"`
	Disabled      bool     `json:"disabled"`
	NoIR          bool     `json:"no_initiating_radiation"`
	DFS           bool     `json:"dfs"`
	NoHT40Plus    bool     `json:"no_ht40_plus,omitempty"`
	NoHT40Minus   bool     `json:"no_ht40_minus,omitempty"`
	No80MHz       bool     `json:"no_80_mhz,omitempty"`
	No160MHz      bool     `json:"no_160_mhz,omitempty"`
	DFSState      string   `json:"dfs_state,omitempty"`
}

type Client struct {
	MAC              string      `json:"mac"`
	RadioID          string      `json:"radio_id"`
	Interface        string      `json:"interface"`
	SSID             string      `json:"ssid,omitempty"`
	VLAN             int         `json:"vlan,omitempty"`
	Hostname         string      `json:"hostname,omitempty"`
	IPAddresses      []string    `json:"ip_addresses,omitempty"`
	SignalDBm        *int        `json:"signal_dbm,omitempty"`
	SignalAvgDBm     *int        `json:"signal_avg_dbm,omitempty"`
	NoiseDBm         *int        `json:"noise_dbm,omitempty"`
	InactiveMS       *uint64     `json:"inactive_ms,omitempty"`
	ConnectedSeconds *uint64     `json:"connected_seconds,omitempty"`
	RX               *ClientLink `json:"rx,omitempty"`
	TX               *ClientLink `json:"tx,omitempty"`
}

// ClientLink describes the last reported link rate and cumulative counters,
// in the given direction from the access point's perspective.
type ClientLink struct {
	BitrateKbps     uint64  `json:"bitrate_kbps,omitempty"`
	WidthMHz        int     `json:"width_mhz,omitempty"`
	Mode            string  `json:"mode,omitempty"`
	MCS             *uint64 `json:"mcs,omitempty"`
	SpatialStreams  int     `json:"spatial_streams,omitempty"`
	ShortGI         *bool   `json:"short_gi,omitempty"`
	GuardIntervalNS int     `json:"guard_interval_ns,omitempty"`
	Bytes           *uint64 `json:"bytes,omitempty"`
	Packets         *uint64 `json:"packets,omitempty"`
	Retries         *uint64 `json:"retries,omitempty"`
	Failed          *uint64 `json:"failed,omitempty"`
	DroppedMisc     *uint64 `json:"dropped_misc,omitempty"`
}

type Neighbor struct {
	SSID         *string `json:"ssid,omitempty"`
	BSSID        string  `json:"bssid"`
	RadioID      string  `json:"radio_id"`
	FrequencyMHz *int    `json:"frequency_mhz,omitempty"`
	Channel      *int    `json:"channel,omitempty"`
	WidthMHz     *int    `json:"width_mhz,omitempty"`
	SignalDBm    *int    `json:"signal_dbm,omitempty"`
}

type Survey struct {
	RadioID      string   `json:"radio_id"`
	FrequencyMHz int      `json:"frequency_mhz"`
	NoiseDBm     *int     `json:"noise_dbm,omitempty"`
	ActiveMS     *uint64  `json:"active_ms,omitempty"`
	BusyMS       *uint64  `json:"busy_ms,omitempty"`
	RxMS         *uint64  `json:"rx_ms,omitempty"`
	TxMS         *uint64  `json:"tx_ms,omitempty"`
	Utilization  *float64 `json:"utilization_percent,omitempty"`
	InUse        bool     `json:"in_use"`
}

type Scan struct {
	Observer              string     `json:"observer,omitempty"`
	RadioID               string     `json:"radio_id,omitempty"`
	Started               time.Time  `json:"started"`
	Finished              time.Time  `json:"finished"`
	Cached                bool       `json:"cached"`
	Complete              bool       `json:"complete"`
	OperatingFrequencyMHz *int       `json:"operating_frequency_mhz,omitempty"`
	RequestedMHz          []int      `json:"requested_mhz,omitempty"`
	ObservedMHz           []int      `json:"observed_mhz,omitempty"`
	Neighbors             []Neighbor `json:"neighbors"`
}

type RadioUpdate struct {
	ID         string `json:"id"`
	Channel    *int   `json:"channel,omitempty"`
	WidthMHz   *int   `json:"width_mhz,omitempty"`
	TxPowerDBm *int   `json:"tx_power_dbm,omitempty"`
}

type RadioOperating struct {
	Channel            int `json:"channel"`
	FrequencyMHz       int `json:"frequency_mhz"`
	WidthMHz           int `json:"width_mhz"`
	CenterFrequencyMHz int `json:"center_frequency_mhz,omitempty"`
}

type Regulatory struct {
	ConfiguredCountries map[string]string `json:"configured_countries"`
	EffectiveCountry    string            `json:"effective_country,omitempty"`
	PHYCountries        map[string]string `json:"phy_countries,omitempty"`
}

type RegulatoryUpdate struct {
	Country string `json:"country"`
}

type ClientDisconnect struct {
	MAC       string `json:"mac"`
	Interface string `json:"interface"`
}

const (
	CreateWLAN       = "wlan.create"
	UpdateWLAN       = "wlan.update"
	DeleteWLAN       = "wlan.delete"
	RotateWLAN       = "wlan.rotate-credentials"
	UpdateRadio      = "radio.update"
	UpdateRegulatory = "regulatory.update"
	DisconnectClient = "client.disconnect"
)

type Mutation struct {
	Version    int               `json:"api_version"`
	Operation  string            `json:"operation"`
	SSID       string            `json:"ssid,omitempty"`
	WLAN       *WLAN             `json:"wlan,omitempty"`
	Radio      *RadioUpdate      `json:"radio,omitempty"`
	Regulatory *RegulatoryUpdate `json:"regulatory,omitempty"`
	Client     *ClientDisconnect `json:"client,omitempty"`
}

type Change struct {
	Resource                   string            `json:"resource"`
	Changed                    bool              `json:"changed"`
	Applied                    bool              `json:"applied"`
	SavedConfigurationVerified bool              `json:"saved_configuration_verified,omitempty"`
	Verification               string            `json:"verification,omitempty"`
	Steps                      []string          `json:"steps,omitempty"`
	Proposed                   *RadioUpdate      `json:"proposed,omitempty"`
	OperatingBefore            *RadioOperating   `json:"operating_before,omitempty"`
	OperatingAfter             *RadioOperating   `json:"operating_after,omitempty"`
	ProposedCountry            string            `json:"proposed_country,omitempty"`
	DFSCACRequired             bool              `json:"dfs_cac_required,omitempty"`
	AssociatedStations         *int              `json:"associated_stations,omitempty"`
	ClientDisconnect           *ClientDisconnect `json:"client_disconnect,omitempty"`
	ReconnectBlockSeconds      int               `json:"reconnect_block_seconds,omitempty"`
}

// Failure is safe to serialize. A driver must translate native errors rather
// than placing native command output or request data in Message.
type Failure struct {
	Code           string  `json:"code"`
	Message        string  `json:"message"`
	Change         *Change `json:"change,omitempty"`
	ConflictReason string  `json:"-"`
}

func (f *Failure) Error() string { return f.Message }

func OperationFailed(message string) error {
	return &Failure{Code: "operation_failed", Message: message}
}
func Unsupported(message string) error { return &Failure{Code: "unsupported", Message: message} }

// NotImplemented reports a Lancontrol capability gap, not a firmware limitation.
func NotImplemented(operation string) error {
	return &Failure{Code: "unavailable", Message: "Unavailable: Lancontrol has not implemented " + operation + " for this profile."}
}

func Conflict(reason, message string) error {
	return &Failure{Code: "conflict", Message: message, ConflictReason: reason}
}

type Backend interface {
	Device(context.Context) (Device, error)
	Capabilities(context.Context) (Capabilities, error)
	Close()
}

type WLANReader interface {
	WLANs(context.Context) ([]WLANState, error)
}

// WLANPassphraseReader is used only for explicit interactive disclosure.
type WLANPassphraseReader interface {
	SupportsWLANPassphrase() bool
	WLANPassphrase(context.Context, string) (string, error)
}
type RadioReader interface {
	Radios(context.Context) ([]Radio, error)
}

// RunningConfig contains only settings loaded by the AP's wireless manager,
// not pending edits or operational RF samples. Only private readers populate
// Credentials, which are excluded from JSON.
type RunningConfig struct {
	Radios []RunningRadioConfig
	WLANs  []RunningWLANConfig
}

type RunningRadioConfig struct {
	ID          string
	Band        Band
	Channel     string // A fixed channel number or "auto".
	ChannelMode string // PHY mode and width, e.g. HE80.
	TxPowerDBm  *int
	Country     string
	Disabled    bool
}

type RunningWLANConfig struct {
	ID                    string // Native BSS configuration identifier, not the SSID or BSSID.
	SSID                  string
	RadioID               string
	Security              Security
	NativeSecurity        string // Recognized display-only mode without a typed write mapping.
	Networks              []string
	VLAN                  *int                // Only when the loaded network binding identifies one VLAN.
	DefaultVLAN           bool                // Verified native default policy, not a numeric VLAN or an unknown attachment.
	Credentials           []RunningCredential `json:"-"`
	CredentialCount       *int
	CredentialVLANs       []int
	PPSK                  bool
	CredentialPolicyKnown bool
}

type RunningCredential struct {
	ID         string
	Passphrase string `json:"-"`
	VLAN       *int
}

type RunningConfigReader interface {
	SupportsRunningConfig() bool
	RunningConfig(context.Context) (RunningConfig, error)
}

// RunningConfigSecretsReader exposes loaded keys only through explicit human
// display and private config-file copy, never through the automation API.
type RunningConfigSecretsReader interface {
	RunningConfigWithSecrets(context.Context) (RunningConfig, error)
}

// RunningWLANConfigSecretsReader privately reads the loaded configuration for
// one exact SSID. Implementations must scope the native projection before any
// credential leaves the AP and fail closed rather than read all keys. Returned
// WLANs include every matching AP BSS and only their referenced radios; callers
// must keep Credentials in-process or explicitly protect them before output.
// This is not an automation wire API.
type RunningWLANConfigSecretsReader interface {
	SupportsRunningWLANConfigSecrets() bool
	RunningWLANConfigWithSecrets(ctx context.Context, ssid string) (RunningConfig, error)
}

// RunningConfigBackupReader exposes loaded keys for private file copy only.
type RunningConfigBackupReader interface {
	RunningConfigForBackup(context.Context) (RunningConfig, error)
}

type RegulatoryReader interface {
	Regulatory(context.Context) (Regulatory, error)
}
type ClientReader interface {
	Clients(context.Context) ([]Client, error)
}
type NeighborReader interface {
	Neighbors(context.Context) (Scan, error)
}
type SurveyReader interface {
	Survey(context.Context) ([]Survey, error)
}
type Scanner interface {
	Scan(context.Context, string, ...int) (Scan, error)
}
type Mutator interface {
	Mutate(context.Context, Mutation, bool) (Change, error)
}
