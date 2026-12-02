package device

import "github.com/EmekaNkwo/nexora/backend/pkg/protocol"

// OnlineEvent is the payload of device.online.
type OnlineEvent struct {
	DeviceID string `json:"deviceId"`
	At       int64  `json:"at"`
}

// OfflineEvent is the payload of device.offline.
type OfflineEvent struct {
	DeviceID string `json:"deviceId"`
	At       int64  `json:"at"`
	Reason   string `json:"reason"`
}

// StatusChangedEvent is the payload of device.status.changed.
type StatusChangedEvent struct {
	DeviceID string `json:"deviceId"`
	From     string `json:"from"`
	To       string `json:"to"`
	At       int64  `json:"at"`
	Reason   string `json:"reason"`
}

// ProvisionedEvent is the payload of device.provisioned.
type ProvisionedEvent struct {
	Device View `json:"device"`
}

// Patch is a partial device update, a subset of the frontend DevicePatch.
type Patch struct {
	ID              string             `json:"id"`
	Status          string             `json:"status,omitempty"`
	LastSeen        int64              `json:"lastSeen,omitempty"`
	FirmwareVersion string             `json:"firmwareVersion,omitempty"`
	Location        *protocol.Location `json:"location,omitempty"`
}

// PatchEvent is the payload of device.patch.
type PatchEvent struct {
	Patches []Patch `json:"patches"`
}
