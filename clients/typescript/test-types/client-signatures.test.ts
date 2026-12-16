import {
  PatchClientV3,
  type AuthOutputV3Body,
  type CreateAccountOutputBody,
  type WeatherForecastRow,
} from "../src";

const client = new PatchClientV3();

const createAccountOutputWithoutName: CreateAccountOutputBody = {
  id: "account-1",
  type: "manager",
  organizations: null,
};

void createAccountOutputWithoutName;

const auth: Promise<AuthOutputV3Body> = client.authenticateUser({
  type: "manager",
  email: "manager@example.com",
  password: "pw",
});

void auth;
void client.getPlantList({ page: 1, size: 20, full: true });
void client.fieldworkMessagePreviews({ work_id: ["work-1", "work-2"] });
void client.fieldworkAttachmentDownload({ work_id: "work-1", object_key: "photo", expires: 123, signature: "signed" });

// @ts-expect-error message previews require an array of work IDs
void client.fieldworkMessagePreviews({ work_id: "work-1" });
void client.assignPlantPermission("org123", "unw4id41ud2p0wt", {
  type: "viewer",
  username: "viewer1",
});
void client.startOAuthLogin({ provider: "google", redirect_url: "myscheme://callback" });
void client.createPlantFilter("unw4id41ud2p0wt", { name: "Inverter A", map_ids: ["inv-a"] });
const forecast: Promise<WeatherForecastRow[] | null> = client.getPlantWeatherForecast(
  "unw4id41ud2p0wt",
  { days: 3 }
);
void forecast;
void client.getLatestDeviceMetrics("unw4id41ud2p0wt", { includeState: true, ago: 15 });
void client.getMetricsByDate(
  "unw4id41ud2p0wt",
  "device",
  "plant",
  "1d",
  "2024-01-24",
  { before: 1, fields: ["i_out", "p"], id: ["pnl-001"] }
);
void client.getMetricsByDate(
  "unw4id41ud2p0wt",
  "ess",
  "point",
  "5m",
  "2024-01-24"
);
void client.getV4PlantBlueprint("unw4id41ud2p0wt", "2026-01-01", {
  headers: { "If-None-Match": '"v1"' },
});
void client.fileUploadBytes("session-1", "ctx", 4, new Uint8Array([1, 2]));
void client.getAccountInfo(undefined, "write");
void client.refreshUserTokenWithBody({
  installation_id: "install-1",
  work_id: "work-1",
  expected_actor_ref: "actor-1",
  name: "Participant",
  organization_name: "Org",
});
void client.signupSafetyManager({ username: "safety", password: "password1" });
void client.registerAssetToPlantGuarded("unw4id41ud2p0wt", {
  asset_type: "insolation_sensor",
  map_id: "m",
  map_type: "insolation_sensor",
  guard: { expected: null, allocate_insolation_id: true },
});
void client.fieldworkParticipantProfileUpdate("work-1", { name: "A", organization_name: "Org" });
void client.fieldworkTemporaryPushDispatch({
  recipient_id: "member-0000000001",
  work_id: "work-1",
  event: "work.updated",
  title: "Update",
  body: "Work changed",
});
void client.fieldworkWorkReportEdit("work-1", {
  report_id: "report-00000001",
  revision: 1,
  changes: { note: "Updated" },
});
void client.fieldworkItemAnswer(
  "work-1",
  "item-1",
  { expected_revision: 1, value: true },
  { idempotencyKey: "command-01" }
);
void client.fieldworkSectionAvailability(
  "work-1",
  "section-1",
  { status: "available", expected_items_revision: 1, expected_revision: 1 },
  { idempotencyKey: "command-01" }
);
void client.fieldworkWorkReportGet("work-1");
void client.fieldworkWorkItemsTemplatesList({ plant_id: "plant-1" });
void client.fieldworkWorksList({ scope: "all", status: "active" });
void client.fieldworkWorkGet("work-1", { before: "cursor", after: "cursor", entry: "latest" });
void client.fieldworkAttachmentDownloadHead({
  work_id: "work-1",
  object_key: "photo",
  expires: 123,
  signature: "signed",
  thumb: "512x512f",
});
void client.filterPlantRegistryLogs("unw4id41ud2p0wt", {
  asset_type: "insolation_sensor",
  map_type: "insolation_sensor",
});
void client.getPlantAnomalyLogs("unw4id41ud2p0wt", {
  date: "2026-06-15",
  map_type: "plant",
  severity: "high",
});
void client.filterPlantRegistryLogs("unw4id41ud2p0wt", {
  asset_type: "device",
  map_type: "tracker",
});

// @ts-expect-error login type must match the OpenAPI enum
void client.authenticateUser({ type: "admin", password: "pw" });

// @ts-expect-error plant permission now requires a plantId
void client.assignPlantPermission("org123", { type: "viewer", username: "viewer1" });

// @ts-expect-error filter map_ids must be strings
void client.createPlantFilter("unw4id41ud2p0wt", { name: "x", map_ids: [1] });

// @ts-expect-error create account output still requires organizations
const createAccountOutputMissingOrganizations: CreateAccountOutputBody = {
  id: "account-1",
  type: "manager",
};
void createAccountOutputMissingOrganizations;

// @ts-expect-error includeState must be boolean
void client.getLatestDeviceMetrics("unw4id41ud2p0wt", { includeState: "true" });

// @ts-expect-error ago must be number
void client.getLatestDeviceMetrics("unw4id41ud2p0wt", { ago: "15" });

// @ts-expect-error before must be number
void client.getMetricsByDate("unw4id41ud2p0wt", "device", "plant", "1d", "2024-01-24", { before: "1", fields: ["i_out"] });

// @ts-expect-error metric source must match the OpenAPI enum
void client.getMetricsByDate("unw4id41ud2p0wt", "bad-source", "plant", "1d", "2024-01-24");

// @ts-expect-error metric unit must match the OpenAPI enum
void client.getMetricsByDate("unw4id41ud2p0wt", "ess", "bad-unit", "5m", "2024-01-24");

// @ts-expect-error anomaly map_type must match the OpenAPI enum
void client.getPlantAnomalyLogs("unw4id41ud2p0wt", { date: "2026-06-15", map_type: "device" });

// @ts-expect-error anomaly severity must match the OpenAPI enum
void client.getPlantAnomalyLogs("unw4id41ud2p0wt", { date: "2026-06-15", severity: "critical" });

// @ts-expect-error registry asset_type must match the OpenAPI enum
void client.filterPlantRegistryLogs("unw4id41ud2p0wt", { asset_type: "rack" });

// @ts-expect-error registry map_type must match the OpenAPI enum
void client.filterPlantRegistryLogs("unw4id41ud2p0wt", { map_type: "plant" });

// @ts-expect-error participant restore requires all required fields
void client.refreshUserTokenWithBody({ work_id: "work-1" });

// @ts-expect-error guarded registration requires guard
void client.registerAssetToPlantGuarded("unw4id41ud2p0wt", {
  asset_type: "insolation_sensor",
  map_id: "m",
  map_type: "insolation_sensor",
});

// @ts-expect-error fieldwork work cursor is a string
void client.fieldworkWorkGet("work-1", { before: 10 });

// @ts-expect-error participant profile requires organization_name
void client.fieldworkParticipantProfileUpdate("work-1", { name: "A" });

// @ts-expect-error item answer requires expected_revision
void client.fieldworkItemAnswer("work-1", "item-1", {}, { idempotencyKey: "command-01" });
