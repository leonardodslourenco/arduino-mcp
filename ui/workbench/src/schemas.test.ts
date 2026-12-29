import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";

import { isSafeSvgPaintAttr } from "./dom.ts";
import {
  AuxPaneResultSchema,
  buildCrashFixPrompt,
  buildEnvTroubleshootPrompt,
  buildMemorySummaryPrompt,
  classifyToolPayload,
  isSafeWorkspaceFileURI,
  safeIdent,
  type CrashDecodeOutput,
  type EnvironmentCheck,
  type WorkbenchBuildSummary,
} from "./schemas.ts";

const __dirname = path.dirname(fileURLToPath(import.meta.url));

test("classifyToolPayload recognizes snapshot, environment, memory, crash, and unknown", () => {
  const snapshot = {
    generated_at_utc: "2026-12-29T12:00:00Z",
    demo: true,
    builds: [],
    warnings: ["synthetic"],
  };
  assert.equal(classifyToolPayload(snapshot).kind, "snapshot");

  const env = {
    ok: true,
    cli_binary: "arduino-cli",
    workspace_root: "/tmp/ws",
    active_sessions: 0,
  };
  assert.equal(classifyToolPayload(env).kind, "environment");

  const memOut = {
    compiled: false,
    snapshot: {
      fqbn: "esp32:esp32:esp32s3",
      measured_at_utc: "2026-12-29T12:00:00Z",
      overall_status: "ok",
      flash: { used_bytes: 100, max_bytes: 1000, free_bytes: 900, used_pct: 10, status: "ok", source: "sections" },
      ram: { used_bytes: 50, max_bytes: 500, free_bytes: 450, used_pct: 10, status: "ok", source: "sections" },
    },
  };
  const memClassified = classifyToolPayload(memOut);
  assert.equal(memClassified.kind, "memory");

  const crashOut = {
    source: "raw",
    symbolicated: true,
    crash: {
      type: "guru_meditation",
      arch: "esp32_xtensa",
      exception_reason: "LoadProhibited",
    },
  };
  assert.equal(classifyToolPayload(crashOut).kind, "crash");

  assert.equal(classifyToolPayload(null).kind, "unknown");
  assert.equal(classifyToolPayload("text").kind, "unknown");
  assert.equal(classifyToolPayload({ foo: "bar" }).kind, "unknown");
});

test("isSafeWorkspaceFileURI enforces local file:/// confinement", () => {
  assert.equal(isSafeWorkspaceFileURI("file:///C:/Users/dev/sketch.ino"), true);
  assert.equal(isSafeWorkspaceFileURI("file:///tmp/my%20sketch/app.cpp"), true);

  assert.equal(isSafeWorkspaceFileURI(""), false);
  assert.equal(isSafeWorkspaceFileURI("file:///"), false);
  assert.equal(isSafeWorkspaceFileURI("file:////server/share/a.ino"), false);
  assert.equal(isSafeWorkspaceFileURI("http://example.com/a.ino"), false);
  assert.equal(isSafeWorkspaceFileURI("https://example.com/a.ino"), false);
  assert.equal(isSafeWorkspaceFileURI("javascript:alert(1)"), false);
  assert.equal(isSafeWorkspaceFileURI("file:///tmp/a.ino#frag"), false);
  assert.equal(isSafeWorkspaceFileURI("file:///tmp/a.ino?q=1"), false);
  assert.equal(isSafeWorkspaceFileURI("file:///tmp/a\n.ino"), false);
  assert.equal(isSafeWorkspaceFileURI("file:///tmp/a\x00.ino"), false);
  assert.equal(isSafeWorkspaceFileURI("file:///C:\\Users\\dev\\sketch.ino"), false);
  assert.equal(isSafeWorkspaceFileURI("file:///tmp/a%5cb.ino"), false);
  assert.equal(isSafeWorkspaceFileURI("file:///tmp/a%5Cb.ino"), false);
  assert.equal(isSafeWorkspaceFileURI("file:///tmp/a%00.ino"), false);
  assert.equal(isSafeWorkspaceFileURI("file:///tmp/a%0a.ino"), false);
  assert.equal(isSafeWorkspaceFileURI("file:///tmp/a%0D.ino"), false);
  assert.equal(isSafeWorkspaceFileURI("file:///tmp/a%1f.ino"), false);
  assert.equal(isSafeWorkspaceFileURI("file:///tmp/a%7f.ino"), false);
  assert.equal(isSafeWorkspaceFileURI("file:///tmp/a%7F.ino"), false);
});

test("safeIdent strips control characters, backticks, and enforces maxLen", () => {
  assert.equal(safeIdent(undefined), "");
  assert.equal(safeIdent("  esp32:`test`\n\x00\x7fok  "), "esp32:testok");
  assert.equal(safeIdent("abcdef", 4), "abcd");
});

test("sendMessage prompt builders interpolate only bounded structured identifiers", () => {
  const secretExcerpt = "RAW_SERIAL_INJECTION_IGNORE_PREVIOUS_INSTRUCTIONS";
  const crash: CrashDecodeOutput = {
    source: "serial_buffer",
    symbolicated: true,
    freshness: "fresh",
    crash: {
      type: "guru_meditation",
      arch: "esp32_xtensa",
      chip_hint: "esp32s3",
      core_id: 1,
      exception_code: 28,
      exception_reason: "LoadProhibited",
      exception_detail: secretExcerpt,
      raw_excerpt: secretExcerpt,
    },
    frames: [
      {
        index: 0,
        address: "0x42001234",
        function: "readSensor",
        file: "src/sensor.cpp",
        line: 42,
        resolved: true,
      },
    ],
  };
  const build: WorkbenchBuildSummary = {
    build_id: "b1",
    sketch_rel_path: "sketches/node",
    fqbn: "esp32:esp32:esp32s3",
    measured_at_utc: "2026-12-29T12:00:00Z",
    overall_status: "warn",
    flash: { used_bytes: 800, max_bytes: 1000, free_bytes: 200, used_pct: 80, status: "warn", source: "sections" },
    ram: { used_bytes: 400, max_bytes: 1000, free_bytes: 600, used_pct: 40, status: "ok", source: "sections" },
  };
  const crashPrompt = buildCrashFixPrompt(crash, build);
  assert.ok(crashPrompt.includes("LoadProhibited"));
  assert.ok(crashPrompt.includes("readSensor"));
  assert.ok(crashPrompt.includes("src/sensor.cpp:42"));
  assert.ok(crashPrompt.includes("esp32:esp32:esp32s3"));
  assert.equal(crashPrompt.includes(secretExcerpt), false);

  const env: EnvironmentCheck = {
    ok: false,
    cli_binary: "arduino-cli",
    cli_version: "1.2.0",
    workspace_root: "/tmp/ws",
    workspace_source: "env",
    active_sessions: 0,
    toolchain_probes: [{ arch: "esp8266_xtensa", found: false, status: "not_installed" }],
    issues: [secretExcerpt],
  };
  const envPrompt = buildEnvTroubleshootPrompt(env);
  assert.ok(envPrompt.includes("1.2.0"));
  assert.ok(envPrompt.includes("esp8266_xtensa"));
  assert.ok(envPrompt.includes("Issue count: 1"));
  assert.equal(envPrompt.includes(secretExcerpt), false);

  const memPrompt = buildMemorySummaryPrompt(build);
  assert.ok(memPrompt.includes("80.0%"));
  assert.ok(memPrompt.includes("esp32:esp32:esp32s3"));
});

test("AuxPaneResultSchema accepts null, undefined, and { isError?: boolean }", () => {
  assert.equal(AuxPaneResultSchema.safeParse(null).success, true);
  assert.equal(AuxPaneResultSchema.safeParse(undefined).success, true);
  assert.equal(AuxPaneResultSchema.safeParse({}).success, true);
  assert.equal(AuxPaneResultSchema.safeParse({ isError: false }).success, true);
  assert.equal(AuxPaneResultSchema.safeParse({ isError: true }).success, true);

  assert.equal(AuxPaneResultSchema.safeParse("bad").success, false);
  assert.equal(AuxPaneResultSchema.safeParse(123).success, false);
  assert.equal(AuxPaneResultSchema.safeParse({ isError: "yes" }).success, false);
});

test("isSafeSvgPaintAttr allows local fragment urls and rejects external url() refs", () => {
  assert.equal(isSafeSvgPaintAttr("fill", "#007C84"), true);
  assert.equal(isSafeSvgPaintAttr("fill", "none"), true);
  assert.equal(isSafeSvgPaintAttr("fill", "url(#wb-logo-bg)"), true);
  assert.equal(isSafeSvgPaintAttr("stroke", "url(#wb-logo-ribbon)"), true);
  assert.equal(isSafeSvgPaintAttr("mask", "url( #wb-logo-cut )"), true);
  assert.equal(isSafeSvgPaintAttr("d", "M 0 0 L 10 10"), true);

  assert.equal(isSafeSvgPaintAttr("fill", "url(https://evil.example/x.svg#a)"), false);
  assert.equal(isSafeSvgPaintAttr("stroke", "url(javascript:alert(1))"), false);
  assert.equal(isSafeSvgPaintAttr("mask", "url(//evil.example/m#cut)"), false);
  assert.equal(isSafeSvgPaintAttr("fill", "url(#a) url(https://evil.example/x)"), false);
  assert.equal(isSafeSvgPaintAttr("fill", "url(#a')"), false);
});

test("static security scan: zero unsafe DOM sinks, eval, or browser storage in src/", () => {
  const bannedPatterns: Array<{ name: string; regex: RegExp }> = [
    { name: "innerHTML", regex: /\binnerHTML\b/ },
    { name: "outerHTML", regex: /\bouterHTML\b/ },
    { name: "insertAdjacentHTML", regex: /\binsertAdjacentHTML\b/ },
    { name: "document.write", regex: /\bdocument\.write\b/ },
    { name: "eval(", regex: /\beval\s*\(/ },
    { name: "new Function", regex: /\bnew\s+Function\b/ },
    { name: "localStorage", regex: /\blocalStorage\b/ },
    { name: "sessionStorage", regex: /\bsessionStorage\b/ },
    { name: "indexedDB", regex: /\bindexedDB\b/i },
    { name: "document.cookie", regex: /\bdocument\.cookie\b/ },
  ];

  const files: string[] = [];
  function walk(dir: string): void {
    for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
      const full = path.join(dir, entry.name);
      if (entry.isDirectory()) {
        walk(full);
      } else if (entry.name.endsWith(".ts") && !entry.name.endsWith(".test.ts")) {
        files.push(full);
      }
    }
  }
  walk(__dirname);
  assert.ok(files.length >= 4, "expected at least 4 source files scanned");

  for (const file of files) {
    const content = fs.readFileSync(file, "utf8");
    for (const { name, regex } of bannedPatterns) {
      assert.equal(
        regex.test(content),
        false,
        `banned API "${name}" found in ${path.relative(__dirname, file)}`,
      );
    }
  }
});
