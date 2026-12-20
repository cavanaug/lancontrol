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
	Bands          []Band `json:"bands"`
	WLANs          bool   `json:"wlans"`
	Radios         bool   `json:"radios"`
	Clients        bool   `json:"clients"`
	Neighbors      bool   `json:"neighbors"`
	Survey         bool   `json:"survey"`
	Scan           bool   `json:"active_scan"`
	WLANWrite      bool   `json:"wlan_write"`
	RadioWrite     bool   `json:"radio_write"`
	PPSK           bool   `json:"ppsk"`
	CredentialVLAN bool   `json:"credential_vlan"`
	Rotate         bool   `json:"rotate_credentials"`
	ChangeSetWrite bool   `json:"change_set_write,omitempty"`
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
}

type Client struct {
	MAC       string `json:"mac"`
	RadioID   string `json:"radio_id"`
	Interface string `json:"interface"`
	SignalDBm *int   `json:"signal_dbm,omitempty"`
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
	Observer     string     `json:"observer,omitempty"`
	RadioID      string     `json:"radio_id,omitempty"`
	Started      time.Time  `json:"started"`
	Finished     time.Time  `json:"finished"`
	Cached       bool       `json:"cached"`
	Complete     bool       `json:"complete"`
	RequestedMHz []int      `json:"requested_mhz,omitempty"`
	ObservedMHz  []int      `json:"observed_mhz,omitempty"`
	Neighbors    []Neighbor `json:"neighbors"`
}

type RadioUpdate struct {
	ID         string `json:"id"`
	Channel    *int   `json:"channel,omitempty"`
	WidthMHz   *int   `json:"width_mhz,omitempty"`
	TxPowerDBm *int   `json:"tx_power_dbm,omitempty"`
}

const (
	CreateWLAN  = "wlan.create"
	UpdateWLAN  = "wlan.update"
	DeleteWLAN  = "wlan.delete"
	RotateWLAN  = "wlan.rotate-credentials"
	UpdateRadio = "radio.update"
)

type Mutation struct {
	Version   int          `json:"api_version"`
	Operation string       `json:"operation"`
	SSID      string       `json:"ssid,omitempty"`
	WLAN      *WLAN        `json:"wlan,omitempty"`
	Radio     *RadioUpdate `json:"radio,omitempty"`
}

type Change struct {
	Resource                   string   `json:"resource"`
	Changed                    bool     `json:"changed"`
	Applied                    bool     `json:"applied"`
	SavedConfigurationVerified bool     `json:"saved_configuration_verified,omitempty"`
	Verification               string   `json:"verification,omitempty"`
	Steps                      []string `json:"steps,omitempty"`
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

func Unavailable(message string) error { return &Failure{Code: "unavailable", Message: message} }
func Unsupported(message string) error { return &Failure{Code: "unsupported", Message: message} }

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
	Scan(context.Context, string) (Scan, error)
}
type Mutator interface {
	Mutate(context.Context, Mutation, bool) (Change, error)
}
