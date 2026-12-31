package trendnetrpc

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const mstSettingsChunk = `"chunk-2d0c7e65":"f9d03d89"`

func (c *Client) MSTP(ctx context.Context) (switches.MSTP, error) {
	return readQualified(ctx, c, func(s *session) (switches.MSTP, error) {
		if err := s.qualifyLayer2Chunk(ctx, mstSettingsChunk); err != nil {
			return switches.MSTP{}, err
		}
		bridge, err := s.rstpBridge(ctx)
		if err != nil {
			return switches.MSTP{}, err
		}
		protocol := map[string]string{"0": "stp", "2": "rstp", "3": "mstp"}[bridge.StpVersion]
		if !rstpStatus(bridge.StpStatus) || protocol == "" {
			return switches.MSTP{}, errors.New("unrecognized TRENDnet spanning tree configuration")
		}
		result := switches.MSTP{Enabled: bridge.StpStatus == "1", Protocol: protocol, Instances: []switches.MSTPInstance{}}
		if protocol != "mstp" {
			return result, nil
		}
		var region struct {
			Name     *string `json:"mstiConfigurationName"`
			Revision *number `json:"mstiRevisionLevel"`
		}
		if err := s.get(ctx, "mstConfiguration", &region); err != nil {
			return switches.MSTP{}, err
		}
		if region.Name == nil || region.Revision == nil {
			return switches.MSTP{}, errors.New("missing TRENDnet MSTP region configuration")
		}
		revision := int(*region.Revision)
		if err := (switches.MSTPRegionIntent{Name: region.Name, Revision: &revision}).Validate(); err != nil {
			return switches.MSTP{}, errors.New("invalid TRENDnet MSTP region configuration")
		}
		instances, err := s.mstInstances(ctx)
		if err != nil {
			return switches.MSTP{}, err
		}
		result.Region = &switches.MSTPRegion{Name: *region.Name, Revision: revision}
		result.Instances = instances
		return result, nil
	})
}

func (s *session) mstInstances(ctx context.Context) ([]switches.MSTPInstance, error) {
	var raw json.RawMessage
	if err := s.get(ctx, "mstVlanMstiMappingEntry", &raw); err != nil {
		return nil, err
	}
	out := []switches.MSTPInstance{}
	var rows []struct {
		ID                                                                                               number  `json:"mstVlanInstanceIndex"`
		Priority                                                                                         *number `json:"mstMstiBridgePriority"`
		MstInstanceVlanMapped, MstInstanceVlanMapped2k, MstInstanceVlanMapped3k, MstInstanceVlanMapped4k string
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		var summary struct{ Count *number }
		if json.Unmarshal(raw, &summary) == nil && summary.Count != nil && *summary.Count == 0 {
			return out, nil
		}
		return nil, errors.New("invalid TRENDnet MSTP instance table")
	}
	const instanceLimit = 31
	var instances [instanceLimit + 1]bool
	var assigned [4095]bool
	for _, row := range rows {
		if row.ID < 1 || row.ID > instanceLimit || instances[row.ID] ||
			row.Priority == nil || *row.Priority < 0 || *row.Priority > 61440 || *row.Priority%4096 != 0 {
			return nil, errors.New("invalid or duplicate TRENDnet MSTP instance")
		}
		instances[row.ID] = true
		// The browser concatenates the four ordered segments and counts
		// from VLAN 1, most-significant bit first.
		bitmap := strings.Join([]string{
			row.MstInstanceVlanMapped, row.MstInstanceVlanMapped2k,
			row.MstInstanceVlanMapped3k, row.MstInstanceVlanMapped4k,
		}, ":")
		vlans, err := decodePorts(bitmap, 4094, 512)
		if err != nil {
			return nil, errors.New("invalid TRENDnet MSTP VLAN bitmap")
		}
		for _, vlan := range vlans {
			if assigned[vlan] {
				return nil, errors.New("TRENDnet VLAN belongs to more than one MSTP instance")
			}
			assigned[vlan] = true
		}
		out = append(out, switches.MSTPInstance{ID: int(row.ID), Priority: int(*row.Priority), VLANs: append([]int{}, vlans...)})
	}
	slices.SortFunc(out, func(a, b switches.MSTPInstance) int { return a.ID - b.ID })
	return out, nil
}
