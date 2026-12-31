package trendnetrpc

import (
	"context"
	"fmt"
	"slices"
	"strconv"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

const mirroringChunk = `"chunk-1d46bba2":"15b084f4"`

func (c *Client) MutateMirroring(ctx context.Context, intent switches.MirrorIntent, apply bool) (switches.Result, error) {
	if c.verifiedOnly || webmgmt.VerifiedOnly(ctx) {
		return switches.Result{}, ErrUnsupportedProfile
	}
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	if intent.ID != 1 {
		return switches.Result{}, switches.ErrNotFound
	}
	if intent.DestinationIngress != nil {
		return switches.Result{}, &switches.WriteUnavailableError{
			Reason: "field_unsupported", Message: "TRENDnet RPC mirroring cannot configure ingress on the destination.",
		}
	}
	var result switches.Result
	err := c.withWriteSession(ctx, apply, func(s *session) error {
		if !s.supportsStockMaintenance() {
			return ErrUnsupportedProfile
		}
		if err := s.qualifyLayer2Chunk(ctx, mirroringChunk); err != nil {
			return err
		}
		unlock, err := s.lockMaintenanceChassis(ctx, apply)
		if err != nil {
			return err
		}
		defer unlock()
		before, err := s.readMirror(ctx)
		if err != nil {
			return err
		}
		if intent.Expected != nil && !before.Equal(*intent.Expected) {
			return fmt.Errorf("%w: TRENDnet mirror configuration changed; abort and restage", ErrConflict)
		}
		after := before
		if intent.Enabled != nil {
			after.Enabled = *intent.Enabled
		}
		if intent.DestinationPort != nil {
			after.DestinationPort = *intent.DestinationPort
		}
		if intent.RXSourcePorts != nil {
			after.RXSourcePorts = *intent.RXSourcePorts
		}
		if intent.TXSourcePorts != nil {
			after.TXSourcePorts = *intent.TXSourcePorts
		}
		destination, err := s.maintenancePort(after.DestinationPort)
		if err != nil {
			return err
		}
		rx, err := s.mirrorSources(after.RXSourcePorts, destination)
		if err != nil {
			return err
		}
		tx, err := s.mirrorSources(after.TXSourcePorts, destination)
		if err != nil {
			return err
		}
		after.RXSourcePorts, after.TXSourcePorts = mirrorPortIDs(rx), mirrorPortIDs(tx)
		configured := before
		configured.DestinationPort = after.DestinationPort
		configured.RXSourcePorts, configured.TXSourcePorts = after.RXSourcePorts, after.TXSourcePorts
		edit := !before.Equal(configured)
		result = switches.Result{Changed: !before.Equal(after), Before: before, After: after}
		if !result.Changed {
			return nil
		}
		if (edit || after.Enabled) && (destination == 0 || len(rx)+len(tx) == 0) {
			return fmt.Errorf("%w: TRENDnet mirroring requires a destination and at least one source", ErrConflict)
		}
		if edit && !after.Enabled {
			return &switches.WriteUnavailableError{
				Reason: "mirror_edit_requires_enabled", Message: "TRENDnet RPC has no qualified source or destination edit that keeps mirroring disabled.",
			}
		}
		if edit && !before.Enabled && (before.DestinationPort != "" || len(before.RXSourcePorts)+len(before.TXSourcePorts) != 0) {
			return &switches.ConflictError{
				Reason: "mirror_edit_would_activate_retained_config", Message: "TRENDnet RPC cannot enable and edit this session without first activating its retained mirror configuration.",
			}
		}
		var affected []int
		for _, text := range slices.Concat([]string{before.DestinationPort, after.DestinationPort},
			before.RXSourcePorts, before.TXSourcePorts, after.RXSourcePorts, after.TXSourcePorts) {
			if text != "" {
				port, _ := strconv.Atoi(text)
				affected = append(affected, port)
			}
		}
		slices.Sort(affected)
		affected = slices.Compact(affected)
		topology, management, err := s.readMirrorGuard(ctx, affected)
		if err != nil || !apply {
			return err
		}
		if err := s.verifyMirrorState(ctx, before, topology, management, affected); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if edit {
			if !before.Enabled {
				// The stock UI enables the engine before editing. Only a
				// confirmed empty session can take this path.
				emptyEnabled := before
				emptyEnabled.Enabled = true
				if err := s.setMirrorEnabled(ctx, true); err != nil {
					return attempted(err)
				}
				if err := s.verifyMirrorState(ctx, emptyEnabled, topology, management, affected); err != nil {
					return attempted(err)
				}
			}
			fields := map[string]any{
				"FuncName": "MirrGlob_Set", "mirrorStatus": "1", "mirrorToPort": destination,
				"mirrorIngressPortList": encodePorts(rx), "mirrorEgressPortList": encodePorts(tx),
			}
			if err := s.rpc(ctx, "Apply mirror session", "BatchPost", []any{fields}, nil); err != nil {
				return attempted(err)
			}
		} else if err := s.setMirrorEnabled(ctx, after.Enabled); err != nil {
			return attempted(err)
		}
		if err := s.verifyMirrorState(ctx, after, topology, management, affected); err != nil {
			return attempted(err)
		}
		return nil
	})
	if err != nil {
		return switches.Result{}, err
	}
	return result, nil
}

func (s *session) setMirrorEnabled(ctx context.Context, enabled bool) error {
	status := "2"
	if enabled {
		status = "1"
	}
	return s.rpc(ctx, "Apply port mirroring", "CommonSet", map[string]string{"Template": mirrorTemplate, "mirrorStatus": status}, nil)
}

func (s *session) mirrorSources(labels []string, destination int) ([]int, error) {
	ports := make([]int, 0, len(labels))
	for _, label := range labels {
		port, err := s.maintenancePort(label)
		if err != nil || port == 0 || port == destination || slices.Contains(ports, port) {
			return nil, fmt.Errorf("%w: a TRENDnet mirror source must be a unique physical port distinct from the destination", ErrInvalidIntent)
		}
		ports = append(ports, port)
	}
	slices.Sort(ports)
	return ports, nil
}

func mirrorPortIDs(ports []int) []string {
	result := make([]string, len(ports))
	for i, port := range ports {
		result[i] = strconv.Itoa(port)
	}
	return result
}

func (s *session) readMirrorGuard(ctx context.Context, affected []int) (State, managementBinding, error) {
	inventory, err := s.read(ctx)
	if err != nil {
		return State{}, managementBinding{}, err
	}
	if err := checkPhysicalLayout(inventory); err != nil {
		return State{}, managementBinding{}, err
	}
	if err := s.profile.checkPorts(inventory, affected, nil); err != nil {
		return State{}, managementBinding{}, err
	}
	management, err := s.readManagementBinding(ctx, inventory)
	if err != nil {
		return State{}, managementBinding{}, err
	}
	vlan := inventory.VLANs[int(management.vlan)]
	for _, port := range affected {
		if inventory.Interfaces[port].LinkUp && (slices.Contains(vlan.Tagged, port) || slices.Contains(vlan.Untagged, port)) {
			return State{}, managementBinding{}, fmt.Errorf("%w: TRENDnet port %d can carry live management traffic", ErrConflict, port)
		}
	}
	return inventory, management, nil
}

func (s *session) verifyMirrorState(ctx context.Context, expected switches.MirrorSession, topology State, management managementBinding, affected []int) error {
	if _, err := s.identify(ctx); err != nil {
		return err
	}
	if !s.supportsStockMaintenance() {
		return ErrUnsupportedProfile
	}
	if mac, err := s.systemBaseMAC(ctx); err != nil || mac != s.writeMAC {
		return fmt.Errorf("%w: TRENDnet chassis changed during mirror configuration", ErrConflict)
	}
	inventory, currentManagement, err := s.readMirrorGuard(ctx, affected)
	if err != nil {
		return err
	}
	if err := checkTopologyConfig(topology, inventory); err != nil {
		return err
	}
	actual, err := s.readMirror(ctx)
	if err != nil {
		return err
	}
	if currentManagement != management || !actual.Equal(expected) {
		return fmt.Errorf("%w: TRENDnet mirror state or management binding differs from the expected configuration", ErrConflict)
	}
	return nil
}
