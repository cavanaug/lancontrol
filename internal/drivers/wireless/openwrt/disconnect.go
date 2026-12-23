package openwrt

import (
	"context"
	"fmt"
	"strings"

	"github.com/cavanaug/switchctl/internal/wireless"
)

const (
	clientBootCommand        = "cat /proc/sys/kernel/random/boot_id"
	clientBlockSeconds       = 60
	clientDisconnectVerified = "station_disconnected_and_block_list_verified"
)

// Project only this MAC's association and temporary block state. The
// same read runs before apply, under the lock, and during verification.
func clientAssociationCommand(client wireless.ClientDisconnect) string {
	return `ucode -e 'import { connect } from "ubus";
let bus = connect(), bss = "hostapd.` + client.Interface + `", mac = "` + client.MAC + `";
let associations = bus.call(bss, "get_clients", {})?.clients;
let bans = bus.call(bss, "list_bans", {})?.clients;
if (type(associations) != "object" || type(bans) != "array") exit(1);
let station = associations[mac];
if (mac in associations && type(station?.assoc) != "bool") exit(1);
let banned = false;
for (let addr in bans) {
  if (type(addr) != "string") exit(1);
  if (lc(addr) == mac) banned = true;
}
if (station?.assoc) print(banned ? "associated_and_banned" : "associated");
else print(banned ? "banned" : "absent");'`
}

func (d *Device) disconnectClient(ctx context.Context, client wireless.ClientDisconnect, apply bool) (wireless.Change, error) {
	client.MAC = strings.ToLower(client.MAC)
	boot, err := d.read(ctx, "boot identity", clientBootCommand)
	if err != nil || !mutationBootIDPattern.MatchString(strings.TrimSpace(boot)) {
		return wireless.Change{}, wireless.Unavailable("could not identify the OpenWrt boot for client disconnect")
	}
	runtime, digest, err := d.readMutationRuntime(ctx)
	if err != nil {
		return wireless.Change{}, err
	}
	matches := 0
	for _, radio := range runtime {
		for _, iface := range radio.Interfaces {
			if iface.IfName == client.Interface {
				if !*radio.Up || *radio.Pending || iface.Mode != "ap" {
					return wireless.Change{}, wlanConflict("the selected interface is not a stable running access point")
				}
				matches++
			}
		}
	}
	if matches != 1 {
		return wireless.Change{}, wlanConflict("the selected interface does not identify one running access point")
	}
	object := "hostapd." + client.Interface
	methods, err := d.read(ctx, "client disconnect support", "ubus -v list "+object)
	if err != nil {
		return wireless.Change{}, err
	}
	if !strings.Contains(methods, `"del_client":`) {
		return wireless.Change{}, wireless.Unsupported("the selected interface does not expose client disconnect")
	}
	association := clientAssociationCommand(client)
	state, err := d.read(ctx, "client association and block list", association)
	if err != nil {
		return wireless.Change{}, err
	}
	switch strings.TrimSpace(state) {
	case "associated":
	case "absent", "banned", "associated_and_banned":
		return wireless.Change{}, wireless.Conflict("client_association_changed",
			"the station is no longer associated on the selected interface or is already blocked")
	default:
		return wireless.Change{}, wireless.Unavailable("could not establish a client association baseline")
	}
	change := wireless.Change{
		Resource: "client_disconnect", Changed: true, ClientDisconnect: &client, ReconnectBlockSeconds: clientBlockSeconds,
		Steps: []string{"Disconnect the selected station and block reconnection on this AP interface for 60 seconds"},
	}
	if !apply {
		return change, nil
	}
	if err := ctx.Err(); err != nil {
		return wireless.Change{}, err
	}
	write := fmt.Sprintf(`ubus call %s del_client '{"addr":"%s","deauth":true,"reason":5,"ban_time":%d}'`,
		object, client.MAC, clientBlockSeconds*1000)
	script := transactionStart + `live=$(
` + wlanMutationRuntimeCommand + `
) || finish precheck_failed
h=$(printf '%s' "$live" | sha256sum) || finish precheck_failed
[ "${h%% *}" = "` + digest + `" ] || finish stale
station=$(
` + association + `
) || finish precheck_failed
[ "$station" = associated ] || finish stale
` + write + ` >/dev/null 2>&1 || finish write_failed
finish disconnected`
	verified := false
	runner := d.session.(sensitiveMutationRunner) // checked by the write capability
	status, txErr := runner.RunTransaction(ctx, "client disconnect", strings.TrimSpace(boot), script, func(ctx context.Context, status string) {
		if status != "disconnected" {
			return
		}
		_, afterDigest, err := d.readMutationRuntime(ctx)
		if err == nil && afterDigest == digest {
			after, err := d.read(ctx, "client association and block list", association)
			verified = err == nil && strings.TrimSpace(after) == "banned"
		}
	})
	if status == "not_started" {
		return wireless.Change{}, wireless.Unavailable("could not open a verified OpenWrt client disconnect channel")
	}
	if txErr == nil {
		switch status {
		case "busy":
			return wireless.Change{}, wireless.Conflict("apply_in_progress", "another wifictl apply holds the device lock")
		case "stale":
			return wireless.Change{}, wireless.Conflict("client_association_changed", "the AP interface or station association changed before disconnect")
		case "precheck_failed":
			return wireless.Change{}, wireless.Unavailable("could not recheck the client association before disconnect")
		case "disconnected":
			if verified {
				change.Applied, change.Verification = true, clientDisconnectVerified
				return change, nil
			}
		}
	}
	change.Verification = "uncertain"
	return change, &wireless.Failure{Code: "apply_uncertain", Message: "OpenWrt client disconnect was attempted; disconnection and temporary block could not both be confirmed"}
}
