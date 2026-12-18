package netgear

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestRemoteDiagnosticsReads(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	serverResult := make(chan error, 1)
	go func() {
		serverResult <- serveCLI(listener)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	connection, err := ConnectCLI(ctx, "telnet://"+listener.Addr().String(), func(needsUsername bool) (string, string, error) {
		if !needsUsername {
			t.Error("Telnet should request a username")
		}
		return "admin", "fixture-password", nil
	})
	if err != nil {
		select {
		case fixtureErr := <-serverResult:
			t.Logf("Telnet fixture: %v", fixtureErr)
		default:
		}
		t.Fatal(err)
	}
	defer connection.Close()
	if id := connection.Identity(); id.Model != "GS308T" || id.Firmware != "1.0.5.12" ||
		id.Boot != "1.0.0.2" || connection.VLANEdit != nil {
		t.Fatalf("unexpected Remote Diagnostics profile: %+v", id)
	}
	vlans, err := connection.VLAN.VLANs(ctx)
	if err != nil || len(vlans) != 2 || vlans[1].Name != "Test lab" ||
		strings.Join(vlans[0].Untagged, ",") != "g1,g2,l1,l2" ||
		strings.Join(vlans[1].Tagged, ",") != "g8" {
		t.Fatalf("unexpected native VLAN read: %+v, %v", vlans, err)
	}
	ports, err := connection.PortVLAN.PortVLANs(ctx)
	if err != nil || len(ports) != 16 || ports[7].Port != "g8" || ports[7].PVID != 42 ||
		ports[15].Port != "l8" || ports[7].Admission != "All" {
		t.Fatalf("unexpected native switchport read: %+v, %v", ports, err)
	}
	if connection.MAC == nil {
		t.Fatal("missing CLI MAC table service")
	}
	macs, err := connection.MAC.MACTable(ctx)
	if err != nil || len(macs) != 2 || macs[0].Type != "Learned" || macs[0].Port != "g8" ||
		macs[1].Type != "Management" || macs[1].Port != "CPU" {
		t.Fatalf("unexpected native MAC table: %+v, %v", macs, err)
	}
	if connection.STP == nil {
		t.Fatal("missing CLI spanning tree service")
	}
	stp, err := connection.STP.SpanningTree(ctx)
	if err != nil || !stp.Enabled || stp.Version != "RSTP" || stp.Priority != "32768" ||
		len(stp.Ports) != 1 || stp.Ports[0].Port != "g8" || stp.Ports[0].Role != "Root" {
		t.Fatalf("unexpected native spanning tree: %+v, %v", stp, err)
	}
	stp, err = connection.STP.SpanningTree(ctx)
	if err != nil || stp.Enabled || stp.Ports == nil || len(stp.Ports) != 0 {
		t.Fatalf("unexpected disabled native spanning tree: %+v, %v", stp, err)
	}
	if connection.LAG == nil || connection.LLDPLocal == nil || connection.LLDP == nil {
		t.Fatal("Remote Diagnostics is missing the stock CLI LAG or LLDP services")
	}
	groups, err := connection.LAG.LinkAggregation(ctx)
	if err != nil || len(groups) != 2 || groups[0].ID != "l1" || groups[0].Mode != "lacp" ||
		strings.Join(groups[0].Members, ",") != "g1,g2,g3" || strings.Join(groups[0].ActiveMembers, ",") != "g3" ||
		groups[1].ID != "l8" || groups[1].ActiveMembers == nil || len(groups[1].ActiveMembers) != 0 {
		t.Fatalf("unexpected native LAGs: %+v, %v", groups, err)
	}
	local, err := connection.LLDPLocal.LLDPLocal(ctx)
	if err != nil || local.ChassisID != "02:00:00:00:00:01" || local.SystemName != "fixture-switch" ||
		strings.Join(local.EnabledCapabilities, ",") != "Bridge" {
		t.Fatalf("unexpected native LLDP identity: %+v, %v", local, err)
	}
	neighbors, err := connection.LLDP.LLDPNeighbors(ctx)
	if err != nil || len(neighbors) != 2 || neighbors[0].LocalPort != "g1" || neighbors[0].RemotePort != "eth0" ||
		neighbors[1].LocalPort != "g1" || neighbors[1].SystemName != "fixture | peer|west uplink" ||
		neighbors[1].ChassisID != "02:00:00:00:00:03" {
		t.Fatalf("unexpected native LLDP neighbors: %+v, %v", neighbors, err)
	}
	if neighbors, err := connection.LLDP.LLDPNeighbors(ctx); err == nil || neighbors != nil {
		t.Fatalf("accepted ambiguous native LLDP neighbor columns: %+v, %v", neighbors, err)
	}
	if connection.Status == nil {
		t.Fatal("Remote Diagnostics is missing native physical port status")
	}
	status, err := connection.Status.PortStatus(ctx)
	if err != nil || len(status) != 8 || status[0].Description == nil || *status[0].Description != "Uplink fixture" ||
		status[0].LinkUp == nil || !*status[0].LinkUp || status[0].Negotiated != "1000 Mbps Full Duplex" ||
		status[1].Enabled == nil || *status[1].Enabled || status[1].LinkUp != nil ||
		status[2].LinkUp == nil || *status[2].LinkUp || status[2].Enabled != nil {
		t.Fatalf("unexpected native port status: %+v, %v", status, err)
	}
	checkCLIModes(t, ctx, connection.Session.(*cliDevice).session)
	connection.Close()
	if err := <-serverResult; err != nil {
		t.Fatal(err)
	}
}

func serveCLI(listener net.Listener) error {
	conn, err := listener.Accept()
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return err
	}
	in := bufio.NewReader(conn)
	if _, err := conn.Write([]byte{255, 251, 1}); err != nil {
		return err
	}
	var reply [3]byte
	if _, err := io.ReadFull(in, reply[:]); err != nil || reply != [3]byte{255, 253, 1} {
		return fmt.Errorf("native echo negotiation failed: %v: %v", reply, err)
	}
	exchange := func(output, expected string) error {
		if _, err := io.WriteString(conn, output); err != nil {
			return err
		}
		prompt := output[strings.LastIndexByte(output, '\n')+1:]
		for {
			var line strings.Builder
			for {
				char, err := in.ReadByte()
				if err != nil {
					return err
				}
				line.WriteByte(char)
				// Scrapligo waits for the command echo before sending Return.
				if strings.HasSuffix(prompt, "# ") && line.String() == expected {
					if _, err := io.WriteString(conn, expected); err != nil {
						return err
					}
				}
				if char == '\n' {
					break
				}
			}
			switch line.String() {
			case expected + "\r\n":
				return nil
			case "\r\n":
				if strings.HasSuffix(prompt, "# ") {
					if _, err := io.WriteString(conn, "\r\n"+prompt); err != nil {
						return err
					}
					continue
				}
			}
			return fmt.Errorf("expected %q in Telnet fixture, got %q", expected, line.String())
		}
	}
	for i, pair := range [][2]string{
		{"\x1b[H\x1b[JUsername: ", "admin"},
		{"\r\nPassword: ", "fixture-password"},
		{"\r\nfixture-switch# ", "show version"},
		{"\r\nLoader Version : 1.0.0.2\r\nFirmware Version : 1.0.5.12 (1.0.5.12)\r\nfixture-switch# ", "show running-config"},
	} {
		if err := exchange(pair[0], pair[1]); err != nil {
			return fmt.Errorf("login and identity fixture step %d: %w", i+1, err)
		}
	}
	if _, err := io.WriteString(conn, "\r\n! Model: GS308T\r\n--More--"); err != nil {
		return err
	}
	if b, err := in.ReadByte(); err != nil || b != 'q' {
		return fmt.Errorf("did not stop reading private running config after the model header: %v", err)
	}
	if err := exchange("\r\nfixture-switch# ", "show vlan 1-4094"); err != nil {
		return err
	}
	output := "\r\nVID | VLAN Name | Untagged Ports | Tagged Ports | Type\r\n" +
		"-----+-----+-----+-----+-----\r\n1 | Default | g1-2,lag1-2 | --- | Default\r\n42 | Test lab | --- | g8 | Static\r\nfixture-switch# "
	for i := range 16 {
		label := fmt.Sprintf("g%d", i+1)
		display := label
		if i >= 8 {
			label, display = fmt.Sprintf("l%d", i-7), fmt.Sprintf("lag%d", i-7)
		}
		if err := exchange(output, "show interfaces switchport "+label); err != nil {
			return err
		}
		pvid := 1
		if i == 7 {
			pvid = 42
		}
		output = fmt.Sprintf("\r\nPort : %s\r\nAcceptable Frame Type : All\r\nIngress UnTagged VLAN ( NATIVE ) : %d\r\nfixture-switch# ", display, pvid)
	}
	if err := exchange(output, "show mac address-table"); err != nil {
		return err
	}
	const macPage = "\r\nVID | MAC Address | Type | Ports\r\n1 | 02:00:00:00:00:01 | Dynamic | g8\r\n--More--"
	if _, err := io.WriteString(conn, macPage); err != nil {
		return err
	}
	if key, err := in.ReadByte(); err != nil || key != ' ' {
		return fmt.Errorf("did not advance native MAC table pager: %v", err)
	}
	if err := exchange("\x1b[K1 | 02:00:00:00:00:02 | Management | CPU\r\nfixture-switch# ", "show spanning-tree"); err != nil {
		return err
	}
	stp := "\r\nSpanning tree enabled mode RSTP\r\n" +
		"Bridge ID  Priority    32768\r\nHello Time  2 sec  Max Age 20 sec  Forward Delay 15 sec\r\n" +
		"Interfaces\r\nName State Prio.Nbr Cost Sts Role EdgePort Type\r\n" +
		"g8 enabled 128.8 20000 Frw Root Yes P2P (RSTP)\r\nfixture-switch# "
	if err := exchange(stp, "show spanning-tree"); err != nil {
		return err
	}
	if err := exchange("\r\nSpanning tree disabled (BPDU flooding)\r\nDefault port cost method: long\r\nfixture-switch# ", "show lag"); err != nil {
		return err
	}
	lag := "\r\n Group ID |  Type  |          Ports\r\n" +
		"----------+--------+----------------------------------------------\r\n" +
		"   1      |  LACP  | Active: g3 Inactive: g1-g2\r\n"
	for i := 2; i < 8; i++ {
		lag += fmt.Sprintf("   %d      | ------ | \r\n", i)
	}
	lag += "   8      | Static | Inactive: g7,g8\r\nfixture-switch# "
	if err := exchange(lag, "show lldp local-device"); err != nil {
		return err
	}
	local := "\r\nLLDP Local Device Information:\r\n" +
		" Chassis Type : Mac Address\r\n Chassis ID   : 02:00:00:00:00:01\r\n" +
		" System Name  : fixture-switch\r\n System Description  : NETGEAR GS308T\r\n" +
		" System Capabilities Support : Bridge \r\n System Capabilities Enable  : Bridge \r\n" +
		" Management Address : 192.0.2.8(IPv4) \r\nfixture-switch# "
	if err := exchange(local, "show lldp neighbor"); err != nil {
		return err
	}
	const neighborHeader = "\r\n Port |   Device ID       |     Port ID      |      SysName      |  Capabilities  |  TTL \r\n" +
		" ---- + ----------------- + ---------------- + ----------------- + -------------- + -----\r\n"
	const neighborRow = "%5s |%18s |%17s |%18s |%15s |%6d\r\n"
	neighbors := neighborHeader +
		fmt.Sprintf(neighborRow, "g1", "02:00:00:00:00:02", "eth0", "router", "Bridge", 120) +
		fmt.Sprintf(neighborRow, "", "02:00:00:00:00:03", "lan", "fixture | peer|west uplink", "Bridge", 105)
	if err := exchange(neighbors+"fixture-switch# ", "show lldp neighbor"); err != nil {
		return err
	}
	ambiguous := neighborHeader + fmt.Sprintf(neighborRow, "g1", "02:00:00:00:00:04", "uplink",
		"abcdefghijklmnopqrst | abcdefghijklmnopqrst", "Bridge", 120)
	if err := exchange(ambiguous+"fixture-switch# ", "show interfaces g1-8 status"); err != nil {
		return err
	}
	status := "\r\nPort  Name                 Status      Vlan  Duplex  Speed    Type \r\n" +
		"g1    Uplink fixture       connected   1     a-full  a-1000M  Copper\r\n" +
		"g2                         disable     1     auto    auto     Copper\r\n"
	for i := 3; i <= 8; i++ {
		status += fmt.Sprintf("g%d                         notconnect  1     auto    auto     Copper\r\n", i)
	}
	status += "fixture-switch# "
	if runtime.GOOS == "windows" {
		if _, err := io.WriteString(conn, "\r\n"+status); err != nil {
			return err
		}
		if _, err := in.ReadByte(); err != io.EOF {
			return fmt.Errorf("expected client to close after the last response: %v", err)
		}
		return nil
	}
	if err := exchange(status, "configure"); err != nil {
		return err
	}
	if err := exchange("\r\nfixture-switch(config)# ", "end"); err != nil {
		return err
	}
	_, err = io.WriteString(conn, "\r\nfixture-switch# ")
	return err
}
