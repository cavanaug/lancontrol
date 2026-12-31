// Package snmpdaemon binds switch adapter views to standalone SNMP endpoints.
package snmpdaemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"sync"
	"time"

	"github.com/gosnmp/gosnmp"

	"github.com/cavanaug/lancontrol/internal/snmpadapter"
	"github.com/cavanaug/lancontrol/internal/snmpadapter/config"
	"github.com/cavanaug/lancontrol/internal/snmpadapter/engine"
	"github.com/cavanaug/lancontrol/third_party/gosnmpserver"
)

type readSource interface {
	View() snmpadapter.View
	Demand(snmpadapter.Group)
}

type endpoint struct {
	server *GoSNMPServer.SNMPServer
	engine *engine.Lease
}

func (e *endpoint) close() error {
	e.server.Shutdown()
	if e.engine != nil {
		return e.engine.Close()
	}
	return nil
}

func openEndpoint(ctx context.Context, stateDir string, enterprise uint32, target config.Target, source readSource) (*endpoint, error) {
	users := make([]gosnmp.UsmSecurityParameters, 0, len(target.SNMP.Users))
	for _, user := range target.SNMP.Users {
		users = append(users, gosnmp.UsmSecurityParameters{
			UserName: user.Name, AuthenticationProtocol: gosnmp.SHA256,
			AuthenticationPassphrase: user.AuthPassphrase, PrivacyProtocol: gosnmp.AES,
			PrivacyPassphrase: user.PrivacyPassphrase,
		})
	}
	openView := func(pkt *gosnmp.SnmpPacket) GoSNMPServer.ReadView {
		return requestView(ctx, time.Now().Add(target.Refresh.Timeout), source, pkt)
	}
	subAgents := []*GoSNMPServer.SubAgent{{OpenReadView: openView}}
	if target.SNMP.Community != "" {
		subAgents = append(subAgents, &GoSNMPServer.SubAgent{
			CommunityIDs: []string{target.SNMP.Community}, OpenReadView: openView,
		})
	}
	master := GoSNMPServer.MasterAgent{
		MaxBulkResponseBytes: 1200,
		Logger:               GoSNMPServer.NewDiscardLogger(),
		SecurityConfig: GoSNMPServer.SecurityConfig{
			SnmpV3Only:     target.SNMP.Community == "",
			StrictReadOnly: true,
			Users:          users,
		},
		SubAgents: subAgents,
	}
	var lease *engine.Lease
	if len(users) != 0 {
		var err error
		lease, err = engine.OpenWithEnterprise(stateDir, target.ID, enterprise)
		if err != nil {
			return nil, fmt.Errorf("reserve engine state: %w", err)
		}
		master.SecurityConfig.AuthoritativeEngineIDBytes = lease.ID()
		master.SecurityConfig.AuthoritativeEngineBoots = lease.Boots()
		master.SecurityConfig.OnGetAuthoritativeEngineTime = lease.Time
	}
	server := GoSNMPServer.NewSNMPServer(master)
	listener := &endpoint{server: server, engine: lease}
	protocol := "udp4"
	if target.Listen.Addr().Is6() {
		protocol = "udp6"
	}
	if err := server.ListenUDP(protocol, target.Listen.String()); err != nil {
		return nil, errors.Join(fmt.Errorf("bind %s: %w", target.Listen, err), listener.close())
	}
	return listener, nil
}

func requestView(ctx context.Context, deadline time.Time, source readSource, packet *gosnmp.SnmpPacket) GoSNMPServer.ReadView {
	view := source.View()
	var demand snmpadapter.Group
	var unavailable bool
	get := view.Get
	if packet.PDUType == gosnmp.GetRequest {
		// Collect demand for all exact bindings, even when the reply must
		// report an error for the first unavailable binding.
		results := make(map[string]snmpadapter.Lookup, len(packet.Variables))
		for _, variable := range packet.Variables {
			result := view.Get(variable.Name)
			results[variable.Name] = result
			demand |= result.Demand
		}
		get = func(name string) snmpadapter.Lookup { return results[name] }
	}
	lookup := func(name string, result snmpadapter.Lookup) (gosnmp.SnmpPDU, gosnmp.SNMPError) {
		demand |= result.Demand
		switch result.Status {
		case snmpadapter.Found:
			var kind gosnmp.Asn1BER
			value := result.Binding.Value
			switch result.Binding.Syntax {
			case snmpadapter.Integer:
				kind = gosnmp.Integer
				value = int(value.(int32))
			case snmpadapter.OctetString:
				kind = gosnmp.OctetString
			case snmpadapter.Gauge32:
				kind = gosnmp.Gauge32
			case snmpadapter.TimeTicks:
				kind = gosnmp.TimeTicks
			case snmpadapter.Counter32:
				kind = gosnmp.Counter32
			case snmpadapter.Counter64:
				kind = gosnmp.Counter64
			default:
				return gosnmp.SnmpPDU{Name: name, Type: gosnmp.Null}, gosnmp.GenErr
			}
			return gosnmp.SnmpPDU{Name: result.Binding.OID, Type: kind, Value: value}, gosnmp.NoError
		case snmpadapter.NoSuchObject:
			return gosnmp.SnmpPDU{Name: name, Type: gosnmp.NoSuchObject}, gosnmp.NoError
		case snmpadapter.NoSuchInstance:
			return gosnmp.SnmpPDU{Name: name, Type: gosnmp.NoSuchInstance}, gosnmp.NoError
		case snmpadapter.EndOfView:
			return gosnmp.SnmpPDU{Name: name, Type: gosnmp.EndOfMibView}, gosnmp.NoError
		default:
			unavailable = result.Status == snmpadapter.Unavailable
			return gosnmp.SnmpPDU{Name: name, Type: gosnmp.Null}, gosnmp.GenErr
		}
	}
	return GoSNMPServer.ReadView{
		Get: func(name string) (gosnmp.SnmpPDU, gosnmp.SNMPError) { return lookup(name, get(name)) },
		Next: func(name string) (gosnmp.SnmpPDU, gosnmp.SNMPError) {
			return lookup(name, view.Next(name))
		},
		Close: func() {
			if demand != 0 {
				source.Demand(demand)
			}
		},
		Retry: func() (GoSNMPServer.ReadView, bool) {
			updated := view.Updated()
			if !unavailable || updated == nil || !time.Now().Before(deadline) || ctx.Err() != nil {
				return GoSNMPServer.ReadView{}, false
			}
			wait, cancel := context.WithDeadline(ctx, deadline)
			defer cancel()
			select {
			case <-wait.Done():
				return GoSNMPServer.ReadView{}, false
			case <-updated:
				return requestView(ctx, deadline, source, packet), true
			}
		},
	}
}

type runningTarget struct {
	id       string
	listener *endpoint
	worker   *snmpadapter.Target
}

// Bound concurrent UDP handlers independently of backend refreshes, which
// still run on one worker per target.
const listenerReaders = 8

// Run binds every listener before admitting requests on any of them.
func Run(ctx context.Context, cfg config.Config, logger *slog.Logger) (err error) {
	if len(cfg.Targets) == 0 {
		return errors.New("at least one target is required")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	running := make([]runningTarget, 0, len(cfg.Targets))
	defer func() {
		for _, target := range running {
			err = errors.Join(err, target.listener.close())
		}
	}()
	for _, target := range cfg.Targets {
		if ctx.Err() != nil {
			return nil
		}
		indexPath := filepath.Join(cfg.StateDir, target.ID+".ifindex.json")
		worker, err := snmpadapter.NewSwitchTarget(target.ID, indexPath, target.Switch, target.Refresh, cfg.AllowNativeSNMPTargets)
		if err != nil {
			return fmt.Errorf("target %s: %w", target.ID, err)
		}
		listener, err := openEndpoint(ctx, cfg.StateDir, cfg.EngineEnterprise, target, worker)
		if err != nil {
			return fmt.Errorf("target %s: %w", target.ID, err)
		}
		running = append(running, runningTarget{id: target.ID, listener: listener, worker: worker})
	}

	exit := make(chan error, (listenerReaders+1)*len(running))
	var workers sync.WaitGroup
	for _, target := range running {
		logger.Info("SNMP listener ready", "target", target.id, "listen", target.listener.server.Address().String())
		for range listenerReaders {
			workers.Go(func() { serveUntilStopped(ctx, target.id, "listener", target.listener.server.ServeForever, exit) })
		}
		workers.Go(func() {
			serveUntilStopped(ctx, target.id, "switch worker", func() error { return target.worker.Run(ctx) }, exit)
		})
		workers.Go(func() { monitorRefresh(ctx, target, logger) })
	}
	select {
	case <-ctx.Done():
	case err = <-exit:
	}
	cancel()
	for _, target := range running {
		target.listener.server.Shutdown()
	}
	workers.Wait()
	return err
}

func serveUntilStopped(ctx context.Context, id, component string, run func() error, exit chan<- error) {
	err := run()
	if ctx.Err() == nil {
		if err == nil {
			err = errors.New("stopped unexpectedly")
		}
		exit <- fmt.Errorf("target %s: %s: %w", id, component, err)
	}
}

func monitorRefresh(ctx context.Context, target runningTarget, logger *slog.Logger) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	var connectionFailed, portFailed, systemFailed, bridgeFailed, vlanFailed, lldpFailed bool
	var pvidFailed, stpFailed, counterFailed, nativeSNMPBlocked bool
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			health := target.worker.Health()
			blocked := errors.Is(health.ConnectionError, snmpadapter.ErrNativeSNMPTarget)
			if blocked && !nativeSNMPBlocked {
				logger.Warn("SNMP target rejected", "target", target.id, "reason", health.ConnectionError)
			}
			nativeSNMPBlocked = blocked
			reportRefresh(logger, target.id, "connection", now, time.Time{}, health.ConnectionError != nil, &connectionFailed)
			reportRefresh(logger, target.id, "ports", now, health.Ports.LastSuccess, health.Ports.LastError != nil, &portFailed)
			reportRefresh(logger, target.id, "system", now, health.System.LastSuccess, health.System.LastError != nil, &systemFailed)
			reportRefresh(logger, target.id, "bridge", now, health.Bridge.LastSuccess, health.Bridge.LastError != nil, &bridgeFailed)
			reportRefresh(logger, target.id, "vlan", now, health.VLAN.LastSuccess, health.VLAN.LastError != nil, &vlanFailed)
			reportRefresh(logger, target.id, "lldp", now, health.LLDP.LastSuccess, health.LLDP.LastError != nil, &lldpFailed)
			reportRefresh(logger, target.id, "pvid", now, health.PVID.LastSuccess, health.PVID.LastError != nil, &pvidFailed)
			reportRefresh(logger, target.id, "stp", now, health.STP.LastSuccess, health.STP.LastError != nil, &stpFailed)
			reportRefresh(logger, target.id, "counters", now, health.Counters.LastSuccess, health.Counters.LastError != nil, &counterFailed)
		}
	}
}

func reportRefresh(logger *slog.Logger, targetID, group string, now, last time.Time, failed bool, previous *bool) {
	if failed != *previous {
		if failed {
			logger.Warn("switch read unavailable", "target", targetID, "group", group, "last_success", last)
		} else {
			logger.Info("switch read recovered", "target", targetID, "group", group)
		}
		*previous = failed
	}
	if !last.IsZero() {
		logger.Debug("switch data age", "target", targetID, "group", group, "age", now.Sub(last))
	}
}
