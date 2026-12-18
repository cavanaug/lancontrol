package switches

import (
	"context"
	"strings"
	"unicode"
	"unicode/utf8"
)

type QoSTrustMode string

const (
	QoSTrustCoS     QoSTrustMode = "cos"
	QoSTrustDSCP    QoSTrustMode = "dscp"
	QoSTrustCoSDSCP QoSTrustMode = "cos-dscp"
)

type QoSScheduler string

const (
	QoSSchedulerStrict QoSScheduler = "strict-priority"
	QoSSchedulerWRR    QoSScheduler = "wrr"
)

type QoSGlobal struct {
	Enabled    bool         `json:"enabled"`
	TrustMode  QoSTrustMode `json:"trust_mode"`
	Scheduler  QoSScheduler `json:"scheduler"`
	WRRWeights []int        `json:"wrr_weights"`
}

type QoSGlobalIntent struct {
	Enabled    *bool         `json:"enabled,omitempty"`
	TrustMode  *QoSTrustMode `json:"trust_mode,omitempty"`
	Scheduler  *QoSScheduler `json:"scheduler,omitempty"`
	WRRWeights []int         `json:"wrr_weights,omitempty"`
	Expected   *QoSGlobal    `json:"-"`
}

func (i QoSGlobalIntent) Validate() error {
	if i.Enabled == nil && i.TrustMode == nil && i.Scheduler == nil && i.WRRWeights == nil {
		return ErrInvalidRequest
	}
	if i.TrustMode != nil {
		switch *i.TrustMode {
		case QoSTrustCoS, QoSTrustDSCP, QoSTrustCoSDSCP:
		default:
			return ErrInvalidRequest
		}
	}
	if i.Scheduler != nil && *i.Scheduler != QoSSchedulerStrict && *i.Scheduler != QoSSchedulerWRR {
		return ErrInvalidRequest
	}
	for _, weight := range i.WRRWeights {
		if weight < 0 {
			return ErrInvalidRequest
		}
	}
	return nil
}

type QoSGlobalReader interface {
	QoSGlobal(context.Context) (QoSGlobal, error)
}

type QoSGlobalWriter interface {
	MutateQoSGlobal(context.Context, QoSGlobalIntent, bool) (Result, error)
}

type MSTP struct {
	Enabled   bool           `json:"enabled"`
	Protocol  string         `json:"protocol"`
	Region    *MSTPRegion    `json:"region,omitempty"`
	Instances []MSTPInstance `json:"instances"`
}

type MSTPRegion struct {
	Name     string `json:"name"`
	Revision int    `json:"revision"`
}

type MSTPInstance struct {
	ID       int   `json:"id"`
	VLANs    []int `json:"vlans"`
	Priority int   `json:"priority"`
}

type MSTPRegionIntent struct {
	Name     *string `json:"name,omitempty"`
	Revision *int    `json:"revision,omitempty"`
	Expected *MSTP   `json:"-"`
}

func (i MSTPRegionIntent) Validate() error {
	if i.Name == nil && i.Revision == nil {
		return ErrInvalidRequest
	}
	if i.Name != nil && (len(*i.Name) > 32 || !utf8.ValidString(*i.Name) || strings.ContainsFunc(*i.Name, unicode.IsControl)) {
		return ErrInvalidRequest
	}
	if i.Revision != nil && (*i.Revision < 0 || *i.Revision > 65535) {
		return ErrInvalidRequest
	}
	return nil
}

type MSTPInstanceIntent struct {
	Action   string `json:"-"`
	ID       int    `json:"id"`
	VLANs    []int  `json:"vlans,omitempty"`
	Priority *int   `json:"priority,omitempty"`
	Expected *MSTP  `json:"-"`
}

func (i MSTPInstanceIntent) Validate() error {
	if i.ID < 1 || i.ID > 4094 {
		return ErrInvalidRequest
	}
	switch i.Action {
	case "create":
		if len(i.VLANs) == 0 {
			return ErrInvalidRequest
		}
	case "update":
		if i.VLANs == nil && i.Priority == nil || i.VLANs != nil && len(i.VLANs) == 0 {
			return ErrInvalidRequest
		}
	case "delete":
		if i.VLANs != nil || i.Priority != nil {
			return ErrInvalidRequest
		}
	default:
		return ErrInvalidRequest
	}
	if i.Priority != nil && (*i.Priority < 0 || *i.Priority > 61440 || *i.Priority%4096 != 0) {
		return ErrInvalidRequest
	}
	seen := make(map[int]bool, len(i.VLANs))
	for _, vid := range i.VLANs {
		if vid < 1 || vid > 4094 || seen[vid] {
			return ErrInvalidRequest
		}
		seen[vid] = true
	}
	return nil
}

type MSTPReader interface {
	MSTP(context.Context) (MSTP, error)
}

type MSTPRegionWriter interface {
	MutateMSTPRegion(context.Context, MSTPRegionIntent, bool) (Result, error)
}

type MSTPInstanceWriter interface {
	MutateMSTPInstance(context.Context, MSTPInstanceIntent, bool) (Result, error)
}

// DAI describes Dynamic ARP Inspection configuration. It does not describe
// IP packet enforcement or IP Source Guard.
type DAI struct {
	VLANs      []int         `json:"vlans"`
	Ports      []DAIPort     `json:"ports"`
	Validation DAIValidation `json:"validation"`
}

type DAIPort struct {
	Port    string `json:"port"`
	Trusted bool   `json:"trusted"`
}

type DAIValidation struct {
	SourceMAC      bool `json:"source_mac"`
	DestinationMAC bool `json:"destination_mac"`
	IP             bool `json:"ip"`
}

type DAIIntent struct {
	VLAN       *DAIVLANIntent       `json:"vlan,omitempty"`
	Port       *DAIPortIntent       `json:"port,omitempty"`
	Validation *DAIValidationIntent `json:"validation,omitempty"`
	Expected   *DAI                 `json:"-"`
}

type DAIVLANIntent struct {
	ID      int   `json:"id"`
	Enabled *bool `json:"enabled"`
}

type DAIPortIntent struct {
	Port    string `json:"port"`
	Trusted *bool  `json:"trusted"`
}

type DAIValidationIntent struct {
	SourceMAC      *bool `json:"source_mac,omitempty"`
	DestinationMAC *bool `json:"destination_mac,omitempty"`
	IP             *bool `json:"ip,omitempty"`
}

func (i DAIIntent) Validate() error {
	switch {
	case i.VLAN != nil && i.Port == nil && i.Validation == nil:
		if i.VLAN.ID >= 1 && i.VLAN.ID <= 4094 && i.VLAN.Enabled != nil {
			return nil
		}
	case i.VLAN == nil && i.Port != nil && i.Validation == nil:
		if strings.TrimSpace(i.Port.Port) != "" && i.Port.Trusted != nil {
			return nil
		}
	case i.VLAN == nil && i.Port == nil && i.Validation != nil:
		if i.Validation.SourceMAC != nil || i.Validation.DestinationMAC != nil || i.Validation.IP != nil {
			return nil
		}
	}
	return ErrInvalidRequest
}

type DAIReader interface {
	DAI(context.Context) (DAI, error)
}

type DAIWriter interface {
	MutateDAI(context.Context, DAIIntent, bool) (Result, error)
}
