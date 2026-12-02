import type { EventBus } from "@/services/events/eventBus";
import {
  DEVICE_STATUSES,
  DEVICE_TYPES,
  type BackendDeviceView,
  type Device,
  type DeviceActuators,
  type DeviceLocation,
  type DeviceMode,
  type DevicePatch,
  type DeviceStatus,
  type DeviceType,
} from "@/types/device";
import type { NexoraEventMap } from "@/types/events";
import {
  METRIC_KEYS,
  type MetricKey,
  type MetricValues,
  type TelemetryFrame,
  type TelemetrySnapshot,
} from "@/types/telemetry";

/**
 * Runtime validation for everything the backend can put on the bus. Every
 * guard takes `unknown`, so nothing here relies on a cast of untrusted data.
 */

const DEVICE_MODES: readonly string[] = ["normal", "eco", "diagnostic", "safe"];
const OFFLINE_REASONS: readonly string[] = [
  "signal-loss",
  "power",
  "network-outage",
  "injected",
];

export function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

export function isFiniteNumber(value: unknown): value is number {
  return typeof value === "number" && Number.isFinite(value);
}

function isString(value: unknown): value is string {
  return typeof value === "string";
}

function isMember<T extends string>(list: readonly T[], value: unknown): value is T {
  return typeof value === "string" && (list as readonly string[]).includes(value);
}

const isMetricKey = (value: unknown): value is MetricKey => isMember(METRIC_KEYS, value);
const isDeviceStatus = (value: unknown): value is DeviceStatus =>
  isMember(DEVICE_STATUSES, value);
const isDeviceType = (value: unknown): value is DeviceType => isMember(DEVICE_TYPES, value);

export function isMetricValues(value: unknown): value is MetricValues {
  return (
    isRecord(value) &&
    Object.entries(value).every(([key, v]) => isMetricKey(key) && isFiniteNumber(v))
  );
}

export function isDeviceLocation(value: unknown): value is DeviceLocation {
  return (
    isRecord(value) &&
    isFiniteNumber(value.lat) &&
    isFiniteNumber(value.lng) &&
    isString(value.site) &&
    isString(value.city) &&
    isString(value.region)
  );
}

export function isBackendDeviceView(value: unknown): value is BackendDeviceView {
  return (
    isRecord(value) &&
    isString(value.id) &&
    isString(value.name) &&
    isDeviceType(value.type) &&
    isString(value.model) &&
    isString(value.firmwareVersion) &&
    isDeviceStatus(value.status) &&
    isFiniteNumber(value.lastSeen) &&
    isDeviceLocation(value.location) &&
    isMetricValues(value.latest)
  );
}

function isTelemetryFrame(value: unknown): value is TelemetryFrame {
  return (
    isRecord(value) &&
    isString(value.deviceId) &&
    isFiniteNumber(value.timestamp) &&
    isMetricValues(value.values) &&
    typeof value.connected === "boolean" &&
    isFiniteNumber(value.sequence)
  );
}

function isTelemetrySnapshot(value: unknown): value is TelemetrySnapshot {
  return isRecord(value) && isFiniteNumber(value.timestamp) && isMetricValues(value.values);
}

function isActuators(value: unknown): value is DeviceActuators {
  return (
    isRecord(value) &&
    typeof value.fan === "boolean" &&
    typeof value.calibrating === "boolean"
  );
}

function isDevice(value: unknown): value is Device {
  return (
    isRecord(value) &&
    isString(value.id) &&
    isString(value.name) &&
    isDeviceType(value.type) &&
    isString(value.model) &&
    isDeviceStatus(value.status) &&
    isDeviceLocation(value.location) &&
    isString(value.groupId) &&
    isTelemetrySnapshot(value.telemetry) &&
    isFiniteNumber(value.battery) &&
    isFiniteNumber(value.signalStrength) &&
    isString(value.firmwareVersion) &&
    isFiniteNumber(value.lastSeen) &&
    isFiniteNumber(value.healthScore) &&
    isFiniteNumber(value.createdAt) &&
    isMember(DEVICE_MODES as readonly DeviceMode[], value.mode) &&
    isActuators(value.actuators) &&
    isFiniteNumber(value.errorCount) &&
    isFiniteNumber(value.messageCount) &&
    Array.isArray(value.tags) &&
    value.tags.every(isString) &&
    typeof value.faulty === "boolean"
  );
}

function optional<T>(value: unknown, guard: (v: unknown) => v is T): boolean {
  return value === undefined || guard(value);
}

function isDevicePatch(value: unknown): value is DevicePatch {
  return (
    isRecord(value) &&
    isString(value.id) &&
    optional(value.status, isDeviceStatus) &&
    optional(value.telemetry, isTelemetrySnapshot) &&
    optional(value.battery, isFiniteNumber) &&
    optional(value.signalStrength, isFiniteNumber) &&
    optional(value.lastSeen, isFiniteNumber) &&
    optional(value.healthScore, isFiniteNumber) &&
    optional(value.location, isDeviceLocation) &&
    optional(value.firmwareVersion, isString) &&
    optional(value.mode, (v): v is DeviceMode => isMember(DEVICE_MODES as readonly DeviceMode[], v)) &&
    optional(value.actuators, isActuators) &&
    optional(value.errorCount, isFiniteNumber) &&
    optional(value.messageCount, isFiniteNumber)
  );
}

type PayloadGuards = {
  readonly [K in BackendEventName]: (value: unknown) => value is NexoraEventMap[K];
};

/** Events the backend is allowed to send. Anything else is dropped. */
export type BackendEventName =
  | "stream.snapshot"
  | "stream.lagged"
  | "device.telemetry.batch"
  | "device.online"
  | "device.offline"
  | "device.status.changed"
  | "device.provisioned"
  | "device.patch";

const GUARDS: PayloadGuards = {
  "stream.snapshot": (v): v is NexoraEventMap["stream.snapshot"] =>
    isRecord(v) &&
    Array.isArray(v.devices) &&
    v.devices.every(isBackendDeviceView) &&
    isFiniteNumber(v.seq),
  "stream.lagged": (v): v is NexoraEventMap["stream.lagged"] =>
    isRecord(v) && isFiniteNumber(v.dropped) && isFiniteNumber(v.since),
  "device.telemetry.batch": (v): v is NexoraEventMap["device.telemetry.batch"] =>
    isRecord(v) &&
    Array.isArray(v.frames) &&
    v.frames.every(isTelemetryFrame) &&
    isFiniteNumber(v.tick) &&
    isFiniteNumber(v.emittedAt),
  "device.online": (v): v is NexoraEventMap["device.online"] =>
    isRecord(v) && isString(v.deviceId) && isFiniteNumber(v.at),
  "device.offline": (v): v is NexoraEventMap["device.offline"] =>
    isRecord(v) &&
    isString(v.deviceId) &&
    isFiniteNumber(v.at) &&
    isMember(OFFLINE_REASONS, v.reason),
  "device.status.changed": (v): v is NexoraEventMap["device.status.changed"] =>
    isRecord(v) &&
    isString(v.deviceId) &&
    isDeviceStatus(v.from) &&
    isDeviceStatus(v.to) &&
    isFiniteNumber(v.at) &&
    isString(v.reason),
  "device.provisioned": (v): v is NexoraEventMap["device.provisioned"] =>
    isRecord(v) && isDevice(v.device),
  "device.patch": (v): v is NexoraEventMap["device.patch"] =>
    isRecord(v) && Array.isArray(v.patches) && v.patches.every(isDevicePatch),
};

export type ParsedEvent = {
  [K in BackendEventName]: { readonly name: K; readonly payload: NexoraEventMap[K] };
}[BackendEventName];

function isBackendEventName(name: string): name is BackendEventName {
  return Object.prototype.hasOwnProperty.call(GUARDS, name);
}

/** Returns the typed event, or null for an unknown name or invalid payload. */
export function parseEvent(name: string, payload: unknown): ParsedEvent | null {
  if (!isBackendEventName(name)) return null;
  switch (name) {
    case "stream.snapshot":
      return GUARDS[name](payload) ? { name, payload } : null;
    case "stream.lagged":
      return GUARDS[name](payload) ? { name, payload } : null;
    case "device.telemetry.batch":
      return GUARDS[name](payload) ? { name, payload } : null;
    case "device.online":
      return GUARDS[name](payload) ? { name, payload } : null;
    case "device.offline":
      return GUARDS[name](payload) ? { name, payload } : null;
    case "device.status.changed":
      return GUARDS[name](payload) ? { name, payload } : null;
    case "device.provisioned":
      return GUARDS[name](payload) ? { name, payload } : null;
    case "device.patch":
      return GUARDS[name](payload) ? { name, payload } : null;
  }
}

export function emitParsed(bus: EventBus, event: ParsedEvent): void {
  switch (event.name) {
    case "stream.snapshot":
      return bus.emit(event.name, event.payload);
    case "stream.lagged":
      return bus.emit(event.name, event.payload);
    case "device.telemetry.batch":
      return bus.emit(event.name, event.payload);
    case "device.online":
      return bus.emit(event.name, event.payload);
    case "device.offline":
      return bus.emit(event.name, event.payload);
    case "device.status.changed":
      return bus.emit(event.name, event.payload);
    case "device.provisioned":
      return bus.emit(event.name, event.payload);
    case "device.patch":
      return bus.emit(event.name, event.payload);
  }
}
