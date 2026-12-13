package switches

import (
	"context"
	"errors"
)

var (
	ErrInvalidRequest = errors.New("invalid switch request")
	ErrNotFound       = errors.New("switch resource not found")
	ErrUnsupported    = errors.New("unsupported switch operation or profile")
	ErrConflict       = errors.New("switch state conflicts with the request")
	ErrApplyUncertain = errors.New("switch write attempted; reread running state before retrying")
)

type Interface struct {
	Port        string  `json:"port"`
	PVID        *int    `json:"pvid,omitempty"`
	Description *string `json:"description,omitempty"`
	Enabled     *bool   `json:"enabled,omitempty"`
	LinkUp      *bool   `json:"link_up,omitempty"`
	Admission   string  `json:"admission,omitempty"`
}

type Aggregate struct {
	ID      string   `json:"lag_id"`
	Members []string `json:"members"`
	Mode    string   `json:"mode,omitempty"`
}

type Inventory struct {
	VLANs      []VLAN      `json:"vlans"`
	Interfaces []Interface `json:"interfaces"`
	LAGs       []Aggregate `json:"lags"`
}

type VLANIntent struct {
	ID       int       `json:"vlan_id"`
	Name     *string   `json:"name"`
	Tagged   *[]string `json:"tagged_ports"`
	Untagged *[]string `json:"untagged_ports"`
}

type InterfaceIntent struct {
	Port        string  `json:"port"`
	PVID        *int    `json:"pvid"`
	Description *string `json:"description"`
	Enabled     *bool   `json:"enabled"`
	Admission   *string `json:"admission"`
}

type Mutation struct {
	Resource  string           `json:"resource"`
	Action    string           `json:"action"`
	VLAN      *VLANIntent      `json:"vlan"`
	Interface *InterfaceIntent `json:"interface"`
}

type Result struct {
	Changed bool `json:"changed"`
	// Before and After hold VLAN or Interface rows, or nil for nonexistence.
	Before any `json:"before"`
	After  any `json:"after"`
}

type InventoryReader interface {
	Inventory(context.Context) (Inventory, error)
}

type Mutator interface {
	Mutate(context.Context, Mutation, bool) (Result, error)
}
