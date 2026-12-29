import * as z from "zod/v4-mini";

export const ToolchainProbeSchema = z.object({
  arch: z.string(),
  found: z.boolean(),
  status: z.string(),
  addr2line_path: z.optional(z.string()),
  source: z.optional(z.string()),
  version: z.optional(z.string()),
  hint: z.optional(z.string()),
  error: z.optional(z.string()),
});

export const InstalledCoreSchema = z.object({
  id: z.string(),
  name: z.optional(z.string()),
  installed_version: z.optional(z.string()),
  latest_version: z.optional(z.string()),
  maintainer: z.optional(z.string()),
});

export const InstalledLibrarySchema = z.object({
  name: z.string(),
  version: z.optional(z.string()),
  author: z.optional(z.string()),
  maintainer: z.optional(z.string()),
  sentence: z.optional(z.string()),
  category: z.optional(z.string()),
  architectures: z.optional(z.array(z.string())),
  location: z.optional(z.string()),
  install_dir: z.optional(z.string()),
  container_platform: z.optional(z.string()),
});

export const EnvironmentCheckSchema = z.object({
  ok: z.boolean(),
  cli_binary: z.string(),
  cli_discovery_source: z.optional(z.string()),
  cli_version: z.optional(z.string()),
  data_dir: z.optional(z.string()),
  workspace_root: z.string(),
  workspace_roots: z.optional(z.array(z.string())),
  workspace_source: z.optional(z.string()),
  extra_build_roots: z.optional(z.array(z.string())),
  active_sessions: z.number(),
  installed_cores: z.optional(z.array(InstalledCoreSchema)),
  toolchain_probes: z.optional(z.array(ToolchainProbeSchema)),
  issues: z.optional(z.array(z.string())),
});

export const MatchingBoardSchema = z.object({
  name: z.string(),
  fqbn: z.string(),
});

export const EnrichedPortSchema = z.object({
  address: z.string(),
  label: z.optional(z.string()),
  protocol: z.optional(z.string()),
  protocol_label: z.optional(z.string()),
  hardware_id: z.optional(z.string()),
  matching_boards: z.optional(z.array(MatchingBoardSchema)),
  detected: z.boolean(),
  monitor_state: z.string(),
  monitor_baud_rate: z.optional(z.number()),
  monitor_entries: z.optional(z.number()),
  monitor_last_error: z.optional(z.string()),
});

export const SectionSizeSchema = z.object({
  name: z.string(),
  size: z.number(),
  max_size: z.number(),
});

export const MemoryUsageSchema = z.object({
  used_bytes: z.number(),
  max_bytes: z.number(),
  free_bytes: z.number(),
  used_pct: z.number(),
  status: z.string(),
  delta_bytes: z.optional(z.number()),
  delta_pct: z.optional(z.number()),
  source: z.string(),
});

export const MemorySnapshotSchema = z.object({
  schema_version: z.optional(z.number()),
  fqbn: z.string(),
  build_path: z.optional(z.string()),
  measured_at_utc: z.string(),
  flash: MemoryUsageSchema,
  ram: MemoryUsageSchema,
  overall_status: z.string(),
  sections: z.optional(z.array(SectionSizeSchema)),
  warn_pct: z.optional(z.number()),
  critical_pct: z.optional(z.number()),
  warnings: z.optional(z.array(z.string())),
});

export const MemoryReportOutputSchema = z.object({
  compiled: z.boolean(),
  snapshot: MemorySnapshotSchema,
  warnings: z.optional(z.array(z.string())),
});

export const WorkbenchBuildSummarySchema = z.object({
  build_id: z.string(),
  sketch_rel_path: z.optional(z.string()),
  workspace_root: z.optional(z.string()),
  fqbn: z.string(),
  build_path: z.optional(z.string()),
  measured_at_utc: z.string(),
  built_at_utc: z.optional(z.string()),
  elf_size_bytes: z.optional(z.number()),
  flash: MemoryUsageSchema,
  ram: MemoryUsageSchema,
  overall_status: z.string(),
  sections: z.optional(z.array(SectionSizeSchema)),
  warnings: z.optional(z.array(z.string())),
});

export const WorkspaceFrameRefSchema = z.object({
  frame_index: z.number(),
  file: z.string(),
  line: z.number(),
  function: z.string(),
  file_uri: z.string(),
});

export const DecodedFrameSchema = z.object({
  index: z.number(),
  address: z.string(),
  function: z.string(),
  file: z.string(),
  line: z.number(),
  inlined: z.optional(z.boolean()),
  discriminator: z.optional(z.number()),
  resolved: z.boolean(),
});

export const ParsedCrashSchema = z.object({
  type: z.string(),
  arch: z.string(),
  chip_hint: z.optional(z.string()),
  core_id: z.optional(z.number()),
  exception_code: z.optional(z.number()),
  exception_reason: z.optional(z.string()),
  exception_detail: z.optional(z.string()),
  starving_tasks: z.optional(z.array(z.string())),
  pc: z.optional(z.string()),
  fault_addr: z.optional(z.string()),
  registers: z.optional(z.record(z.string(), z.string())),
  addresses: z.optional(z.array(z.string())),
  address_source: z.optional(z.string()),
  corrupted_backtrace: z.optional(z.boolean()),
  parse_status: z.optional(z.string()),
  total_crash_blocks: z.optional(z.number()),
  warnings: z.optional(z.array(z.string())),
  raw_excerpt: z.optional(z.string()),
});

export const CrashDecodeOutputSchema = z.object({
  source: z.string(),
  workspace_frames: z.optional(z.array(WorkspaceFrameRefSchema)),
  crash: ParsedCrashSchema,
  symbolicated: z.boolean(),
  frames: z.optional(z.array(DecodedFrameSchema)),
  elf_path: z.optional(z.string()),
  elf_sha256: z.optional(z.string()),
  freshness: z.optional(z.string()),
  stale_elf_allowed: z.optional(z.boolean()),
  addr2line_path: z.optional(z.string()),
  toolchain_source: z.optional(z.string()),
  toolchain_version: z.optional(z.string()),
  hint: z.optional(z.string()),
  warnings: z.optional(z.array(z.string())),
});

export const WorkbenchSnapshotSchema = z.object({
  generated_at_utc: z.string(),
  demo: z.boolean(),
  environment: z.optional(EnvironmentCheckSchema),
  ports: z.optional(z.array(EnrichedPortSchema)),
  cores: z.optional(z.array(InstalledCoreSchema)),
  libraries: z.optional(z.array(InstalledLibrarySchema)),
  builds: z.optional(z.array(WorkbenchBuildSummarySchema)),
  last_crash: z.optional(CrashDecodeOutputSchema),
  warnings: z.optional(z.array(z.string())),
  truncated: z.optional(z.boolean()),
});

export const AuxPaneResultSchema = z.union([
  z.null(),
  z.undefined(),
  z.object({
    isError: z.optional(z.boolean()),
  }),
]);

export type ToolchainProbe = z.infer<typeof ToolchainProbeSchema>;
export type InstalledCore = z.infer<typeof InstalledCoreSchema>;
export type InstalledLibrary = z.infer<typeof InstalledLibrarySchema>;
export type EnvironmentCheck = z.infer<typeof EnvironmentCheckSchema>;
export type EnrichedPort = z.infer<typeof EnrichedPortSchema>;
export type SectionSize = z.infer<typeof SectionSizeSchema>;
export type MemoryUsage = z.infer<typeof MemoryUsageSchema>;
export type MemorySnapshot = z.infer<typeof MemorySnapshotSchema>;
export type MemoryReportOutput = z.infer<typeof MemoryReportOutputSchema>;
export type WorkbenchBuildSummary = z.infer<typeof WorkbenchBuildSummarySchema>;
export type WorkspaceFrameRef = z.infer<typeof WorkspaceFrameRefSchema>;
export type DecodedFrame = z.infer<typeof DecodedFrameSchema>;
export type ParsedCrash = z.infer<typeof ParsedCrashSchema>;
export type CrashDecodeOutput = z.infer<typeof CrashDecodeOutputSchema>;
export type WorkbenchSnapshot = z.infer<typeof WorkbenchSnapshotSchema>;

export type ClassifiedPayload =
  | { kind: "snapshot"; data: WorkbenchSnapshot }
  | { kind: "environment"; data: EnvironmentCheck }
  | { kind: "memory"; data: MemorySnapshot; compiled?: boolean; warnings?: string[] }
  | { kind: "crash"; data: CrashDecodeOutput }
  | { kind: "unknown" };

export function classifyToolPayload(raw: unknown): ClassifiedPayload {
  if (!raw || typeof raw !== "object") {
    return { kind: "unknown" };
  }

  const snapRes = WorkbenchSnapshotSchema.safeParse(raw);
  if (snapRes.success) {
    return { kind: "snapshot", data: snapRes.data };
  }

  const envRes = EnvironmentCheckSchema.safeParse(raw);
  if (envRes.success) {
    return { kind: "environment", data: envRes.data };
  }

  const memOutRes = MemoryReportOutputSchema.safeParse(raw);
  if (memOutRes.success) {
    return {
      kind: "memory",
      data: memOutRes.data.snapshot,
      compiled: memOutRes.data.compiled,
      warnings: memOutRes.data.warnings,
    };
  }

  const memSnapRes = MemorySnapshotSchema.safeParse(raw);
  if (memSnapRes.success) {
    return { kind: "memory", data: memSnapRes.data };
  }

  const crashRes = CrashDecodeOutputSchema.safeParse(raw);
  if (crashRes.success) {
    return { kind: "crash", data: crashRes.data };
  }

  return { kind: "unknown" };
}

/**
 * Strictly validates that a frame URI is a local RFC 8089 file:/// URI without
 * control characters, backslashes, fragments, queries, or four-slash UNC forms.
 */
export function isSafeWorkspaceFileURI(uri: string): boolean {
  if (typeof uri !== "string" || !uri.startsWith("file:///")) {
    return false;
  }
  if (uri.startsWith("file:////")) {
    return false;
  }
  if (uri.includes("#") || uri.includes("?") || uri.includes("\\")) {
    return false;
  }
  if (/%(?:0[0-9a-f]|1[0-9a-f]|5c|7f)/i.test(uri)) {
    return false;
  }
  for (let i = 0; i < uri.length; i++) {
    const code = uri.charCodeAt(i);
    if (code < 0x20 || code === 0x7f) {
      return false;
    }
  }
  return uri.length > "file:///".length;
}

export function safeIdent(value: string | undefined, maxLen = 96): string {
  if (!value) return "";
  let cleaned = "";
  for (let i = 0; i < value.length && cleaned.length < maxLen; i++) {
    const ch = value[i];
    const code = value.charCodeAt(i);
    if (code < 0x20 || code === 0x7f || ch === "`") continue;
    cleaned += ch;
  }
  return cleaned.trim();
}

/**
 * Builds a bounded prompt referencing strictly structured identifiers (never raw
 * crash dumps, serial excerpts, or arbitrary compiler output).
 */
export function buildCrashFixPrompt(
  crashOut: CrashDecodeOutput,
  build?: WorkbenchBuildSummary,
): string {
  const parts: string[] = ["Help diagnose and fix this embedded crash:"];
  const crashType = safeIdent(crashOut.crash.type, 48);
  const arch = safeIdent(crashOut.crash.arch, 32);
  const chip = safeIdent(crashOut.crash.chip_hint, 24);
  const reason = safeIdent(crashOut.crash.exception_reason, 64);

  if (crashType) parts.push(`- Type: ${crashType}`);
  if (arch || chip) parts.push(`- Target: ${[arch, chip].filter(Boolean).join(" / ")}`);
  if (reason) parts.push(`- Exception: ${reason}`);
  if (crashOut.crash.exception_code !== undefined) {
    parts.push(`- Code: ${crashOut.crash.exception_code}`);
  }
  if (crashOut.crash.core_id !== undefined) {
    parts.push(`- Core: ${crashOut.crash.core_id}`);
  }
  if (build?.fqbn) {
    parts.push(`- FQBN: ${safeIdent(build.fqbn, 128)}`);
  }
  if (build?.sketch_rel_path) {
    parts.push(`- Sketch: ${safeIdent(build.sketch_rel_path, 128)}`);
  }
  const topFrame = crashOut.frames?.find((f) => f.resolved) ?? crashOut.frames?.[0];
  if (topFrame) {
    const fn = safeIdent(topFrame.function, 80);
    const file = safeIdent(topFrame.file, 120);
    if (fn) parts.push(`- Top function: ${fn}`);
    if (file && file !== "??") {
      parts.push(`- Location: ${file}:${topFrame.line}`);
    }
  }
  if (crashOut.freshness) {
    parts.push(`- ELF freshness: ${safeIdent(crashOut.freshness, 40)}`);
  }
  return parts.join("\n");
}

/**
 * Builds a bounded prompt for environment troubleshooting using only structured
 * identifiers (never raw command output).
 */
export function buildEnvTroubleshootPrompt(env: EnvironmentCheck): string {
  const parts: string[] = ["Help troubleshoot my Arduino MCP environment:"];
  parts.push(`- Ready: ${env.ok ? "yes" : "no"}`);
  if (env.cli_version) parts.push(`- arduino-cli: ${safeIdent(env.cli_version, 32)}`);
  if (env.cli_discovery_source) {
    parts.push(`- Discovery: ${safeIdent(env.cli_discovery_source, 32)}`);
  }
  if (env.workspace_source) {
    parts.push(`- Workspace source: ${safeIdent(env.workspace_source, 32)}`);
  }
  const missing = (env.toolchain_probes ?? [])
    .filter((p) => p.status !== "found")
    .map((p) => safeIdent(p.arch, 32))
    .filter(Boolean);
  if (missing.length > 0) {
    parts.push(`- Missing toolchains: ${missing.join(", ")}`);
  }
  parts.push(`- Issue count: ${(env.issues ?? []).length}`);
  return parts.join("\n");
}

export function buildMemorySummaryPrompt(build: WorkbenchBuildSummary): string {
  const parts: string[] = ["Help optimize firmware memory usage for this build:"];
  if (build.sketch_rel_path) {
    parts.push(`- Sketch: ${safeIdent(build.sketch_rel_path, 128)}`);
  }
  parts.push(`- FQBN: ${safeIdent(build.fqbn, 128)}`);
  parts.push(`- Flash: ${build.flash.used_pct.toFixed(1)}% (${build.flash.used_bytes}/${build.flash.max_bytes} B)`);
  parts.push(`- RAM: ${build.ram.used_pct.toFixed(1)}% (${build.ram.used_bytes}/${build.ram.max_bytes} B)`);
  parts.push(`- Status: ${safeIdent(build.overall_status, 24)}`);
  return parts.join("\n");
}

export function memorySnapshotToBuildSummary(
  snap: MemorySnapshot,
  fallbackID = "latest-memory-report",
): WorkbenchBuildSummary {
  return {
    build_id: fallbackID,
    fqbn: snap.fqbn,
    build_path: snap.build_path,
    measured_at_utc: snap.measured_at_utc,
    flash: snap.flash,
    ram: snap.ram,
    overall_status: snap.overall_status,
    sections: snap.sections,
    warnings: snap.warnings,
  };
}
