package switches

// ConfigCopyWrites is the subset of VLAN and interface operations the bound
// native change set accepts for CLI file copy. A single-operation writer (or
// the existence of a ChangeSet) does not establish any of these capabilities.
// The native planner still enforces state-dependent constraints and guards.
type ConfigCopyWrites uint16

const (
	CopyVLAN           ConfigCopyWrites = 1 << iota // Create/delete and update VLAN settings.
	CopyVLANMembership                              // Existing VLAN membership updates only.
	CopyPortPVID
	CopyPortAdmission
	CopyPortAdmin
	CopyPortDescription
	CopyPortIsolation
)

func (w ConfigCopyWrites) SupportsInterface(intent *InterfaceIntent) bool {
	return intent != nil && (intent.PVID != nil || intent.Admission != nil || intent.Enabled != nil ||
		intent.Description != nil || intent.Isolated != nil) &&
		(intent.PVID == nil || w&CopyPortPVID != 0) &&
		(intent.Admission == nil || w&CopyPortAdmission != 0) &&
		(intent.Enabled == nil || w&CopyPortAdmin != 0) &&
		(intent.Description == nil || w&CopyPortDescription != 0) &&
		(intent.Isolated == nil || w&CopyPortIsolation != 0)
}
