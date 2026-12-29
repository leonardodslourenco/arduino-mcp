import "./styles.css";

import {
  App,
  applyDocumentTheme,
  applyHostStyleVariables,
  type McpUiHostContext,
} from "@modelcontextprotocol/ext-apps";

import { clear, el, iconArduinoLogo, iconMoon, iconRefresh, iconSun } from "./dom.ts";
import {
  AuxPaneResultSchema,
  classifyToolPayload,
  isSafeWorkspaceFileURI,
  memorySnapshotToBuildSummary,
  safeIdent,
  type CrashDecodeOutput,
  type EnrichedPort,
  type EnvironmentCheck,
  type InstalledCore,
  type InstalledLibrary,
  type WorkbenchBuildSummary,
  type WorkbenchSnapshot,
  type WorkspaceFrameRef,
} from "./schemas.ts";
import { renderCrashView } from "./views/crash.ts";
import { renderDoctorView } from "./views/doctor.ts";
import { renderMemoryView } from "./views/memory.ts";

type TabKey = "doctor" | "memory" | "crash";
type ThemeMode = "light" | "dark";

function detectInitialTheme(): ThemeMode {
  try {
    if (typeof window !== "undefined" && typeof window.matchMedia === "function") {
      return window.matchMedia("(prefers-color-scheme: dark)").matches ? "dark" : "light";
    }
  } catch {
    // Ignore matchMedia errors inside restricted sandboxes.
  }
  return "light";
}

interface WorkbenchState {
  tab: TabKey;
  theme: ThemeMode;
  hostTheme?: ThemeMode;
  themeOverridden: boolean;
  connected: boolean;
  demo: boolean;
  loading: boolean;
  filterQuery: string;
  selectedBuildID?: string;
  env?: EnvironmentCheck;
  ports: EnrichedPort[];
  cores: InstalledCore[];
  libraries: InstalledLibrary[];
  builds: WorkbenchBuildSummary[];
  lastCrash?: CrashDecodeOutput;
  warnings: string[];
  truncated: boolean;
  notice?: string;
  canCallServerTools: boolean;
  canSendMessage: boolean;
  canUpdateModelContext: boolean;
}

const state: WorkbenchState = {
  tab: "doctor",
  theme: detectInitialTheme(),
  themeOverridden: false,
  connected: false,
  demo: false,
  loading: false,
  filterQuery: "",
  ports: [],
  cores: [],
  libraries: [],
  builds: [],
  warnings: [],
  truncated: false,
  canCallServerTools: false,
  canSendMessage: false,
  canUpdateModelContext: false,
};

interface RenderOptions {
  restoreFocusSelector?: string;
  restoreFocusBuildID?: string;
}

let lastRenderedTab: TabKey | null = null;

const rootEl = document.getElementById("root")!;
const app = new App({ name: "arduino-workbench", version: "2.0.0" });

function applyHostContext(ctx: McpUiHostContext | undefined): void {
  if (!ctx) return;
  if (ctx.theme) {
    if (ctx.theme === "light" || ctx.theme === "dark") {
      state.hostTheme = ctx.theme;
      state.theme = ctx.theme;
    }
    state.themeOverridden = false;
    document.documentElement.removeAttribute("data-theme-override");
    applyDocumentTheme(ctx.theme);
  }
  if (ctx.styles?.variables) {
    applyHostStyleVariables(ctx.styles.variables);
  }
}

function syncCapabilities(): void {
  const caps = app.getHostCapabilities();
  state.canCallServerTools = Boolean(caps?.serverTools);
  state.canSendMessage = Boolean(caps?.message);
  state.canUpdateModelContext = Boolean(caps?.updateModelContext);
}

function ingestSnapshot(snap: WorkbenchSnapshot): void {
  state.demo = snap.demo;
  state.env = snap.environment;
  state.ports = snap.ports ?? [];
  state.cores = snap.cores ?? snap.environment?.installed_cores ?? [];
  state.libraries = snap.libraries ?? [];
  state.builds = snap.builds ?? [];
  state.lastCrash = snap.last_crash;
  state.warnings = snap.warnings ?? [];
  state.truncated = Boolean(snap.truncated);

  if (
    state.selectedBuildID &&
    !state.builds.some((b) => b.build_id === state.selectedBuildID)
  ) {
    state.selectedBuildID = state.builds[0]?.build_id;
  } else if (!state.selectedBuildID && state.builds.length > 0) {
    state.selectedBuildID = state.builds[0].build_id;
  }
}

function ingestPayload(raw: unknown): void {
  const classified = classifyToolPayload(raw);
  switch (classified.kind) {
    case "snapshot":
      ingestSnapshot(classified.data);
      return;
    case "environment":
      state.demo = false;
      state.env = classified.data;
      if (classified.data.installed_cores && state.cores.length === 0) {
        state.cores = classified.data.installed_cores;
      }
      state.tab = "doctor";
      return;
    case "memory": {
      const summary = memorySnapshotToBuildSummary(classified.data);
      const rest = state.builds.filter((b) => b.build_id !== summary.build_id);
      state.builds = [summary, ...rest];
      state.selectedBuildID = summary.build_id;
      if (classified.warnings?.length) {
        state.warnings = classified.warnings;
      }
      state.demo = false;
      state.tab = "memory";
      return;
    }
    case "crash":
      state.demo = false;
      state.lastCrash = classified.data;
      state.tab = "crash";
      return;
    case "unknown":
      return;
  }
}

function setNotice(msg: string | undefined): void {
  state.notice = msg;
  render();
}

function syncModelContext(tab: TabKey): void {
  if (!state.connected || !state.canUpdateModelContext) return;
  const activeBuild =
    state.builds.find((b) => b.build_id === state.selectedBuildID) ?? state.builds[0];
  const lines = [`Arduino Workbench active view: ${tab}`, `Mode: ${state.demo ? "demo" : "live"}`];
  if (activeBuild) {
    lines.push(`Selected build FQBN: ${safeIdent(activeBuild.fqbn, 128)}`);
  }
  if (state.lastCrash) {
    lines.push(`Last crash type: ${safeIdent(state.lastCrash.crash.type, 48)}`);
  }
  void app
    .updateModelContext({
      content: [{ type: "text", text: lines.join("\n") }],
    })
    .catch(() => {
      // Non-fatal: host may not persist context updates.
    });
}

function shouldRestoreToolbarFocus(action: "refresh" | "demo"): boolean {
  const active = document.activeElement;
  if (!active || active === document.body || active === rootEl) return true;
  return active.getAttribute("data-action") === action;
}

async function handleRefresh(restoreAction?: "refresh" | "demo"): Promise<void> {
  if (!state.connected || !state.canCallServerTools) {
    setNotice("Host does not expose serverTools capability; refresh unavailable.");
    return;
  }
  state.loading = true;
  state.notice = undefined;
  render(
    restoreAction ? { restoreFocusSelector: `[data-action="${restoreAction}"]` } : undefined,
  );
  try {
    const res = await app.callServerTool({
      name: "workbench_refresh",
      arguments: { refresh: true },
    });
    if (res.isError) {
      state.notice = "Refresh failed. Check server logs or try Demo Data.";
    } else if (res.structuredContent !== undefined) {
      ingestPayload(res.structuredContent);
    }
  } catch {
    state.notice = "Failed to call workbench_refresh on host.";
  } finally {
    state.loading = false;
    const opts =
      restoreAction && shouldRestoreToolbarFocus(restoreAction)
        ? { restoreFocusSelector: `[data-action="${restoreAction}"]` }
        : undefined;
    render(opts);
  }
}

async function handleLoadDemo(fromToolbar = false): Promise<void> {
  if (!state.connected || !state.canCallServerTools) {
    setNotice("Demo data requires a connected MCP App host with serverTools capability.");
    return;
  }
  state.loading = true;
  state.notice = undefined;
  render(fromToolbar ? { restoreFocusSelector: '[data-action="demo"]' } : undefined);
  try {
    const res = await app.callServerTool({
      name: "workbench_demo_data",
      arguments: {},
    });
    if (res.isError) {
      state.notice = "Failed to load demo data from server.";
    } else if (res.structuredContent !== undefined) {
      ingestPayload(res.structuredContent);
    }
  } catch {
    state.notice = "Failed to call workbench_demo_data on host.";
  } finally {
    state.loading = false;
    const opts =
      fromToolbar && shouldRestoreToolbarFocus("demo")
        ? { restoreFocusSelector: '[data-action="demo"]' }
        : undefined;
    render(opts);
  }
}

async function handleAskAgent(prompt: string): Promise<void> {
  if (!state.connected || !state.canSendMessage) {
    setNotice("Host does not support sendMessage from this view.");
    return;
  }
  try {
    const res = await app.sendMessage({
      role: "user",
      content: [{ type: "text", text: prompt }],
    });
    if (res.isError) {
      setNotice("Host rejected the message request.");
    } else {
      setNotice("Sent structured summary to the agent.");
    }
  } catch {
    setNotice("Unable to send message to host.");
  }
}

async function handleOpenFile(frame: WorkspaceFrameRef): Promise<void> {
  if (!isSafeWorkspaceFileURI(frame.file_uri)) {
    setNotice("Refused to open non-local or invalid workspace URI.");
    return;
  }
  if (!state.connected) {
    setNotice(`Not connected to host; open ${frame.file}:${frame.line} manually.`);
    return;
  }
  try {
    const reqClient = app as unknown as {
      request: <T>(
        req: { method: string; params: Record<string, unknown> },
        schema: unknown,
      ) => Promise<T>;
    };
    const res = await reqClient.request<{ isError?: boolean } | null | undefined>(
      {
        method: "com.google.antigravity/toggle-aux-pane",
        params: { tabType: "fileView", uri: frame.file_uri },
      },
      AuxPaneResultSchema,
    );
    if (res?.isError) {
      setNotice(`Could not open ${frame.file}:${frame.line} in host editor.`);
    }
  } catch (err: unknown) {
    const code =
      typeof err === "object" && err !== null && "code" in err
        ? (err as { code?: unknown }).code
        : undefined;
    if (code === -32601) {
      setNotice(`Editor navigation unavailable in this host. Open ${frame.file}:${frame.line}.`);
    } else {
      setNotice(`Unable to open ${frame.file}:${frame.line} in host editor.`);
    }
  }
}

function renderSegmentedControl(): HTMLElement {
  const tabs: Array<{ key: TabKey; label: string; count?: number }> = [
    { key: "doctor", label: "Doctor", count: state.ports.length || undefined },
    { key: "memory", label: "Memory", count: state.builds.length || undefined },
    { key: "crash", label: "Crash", count: state.lastCrash?.frames?.length || undefined },
  ];

  const activateTab = (nextKey: TabKey): void => {
    state.tab = nextKey;
    syncModelContext(nextKey);
    render({ restoreFocusSelector: `[data-tab="${nextKey}"]` });
  };

  const onTabKeydown = (ev: KeyboardEvent, idx: number): void => {
    let nextIdx = -1;
    if (ev.key === "ArrowRight") {
      nextIdx = (idx + 1) % tabs.length;
    } else if (ev.key === "ArrowLeft") {
      nextIdx = (idx - 1 + tabs.length) % tabs.length;
    } else if (ev.key === "Home") {
      nextIdx = 0;
    } else if (ev.key === "End") {
      nextIdx = tabs.length - 1;
    }
    if (nextIdx >= 0) {
      ev.preventDefault();
      activateTab(tabs[nextIdx].key);
    }
  };

  return el(
    "nav",
    { className: "segmented", attrs: { role: "tablist", "aria-label": "Workbench views" } },
    ...tabs.map((t, idx) => {
      const selected = state.tab === t.key;
      return el(
        "button",
        {
          className: "tab-btn",
          attrs: {
            id: `wb-tab-${t.key}`,
            type: "button",
            role: "tab",
            "data-tab": t.key,
            "aria-selected": selected ? "true" : "false",
            "aria-controls": "wb-tabpanel-main",
            tabindex: selected ? 0 : -1,
          },
          on: {
            click: () => activateTab(t.key),
            keydown: (ev) => onTabKeydown(ev, idx),
          },
        },
        t.label,
        t.count !== undefined ? el("span", { className: "tab-count", text: String(t.count) }) : null,
      );
    }),
  );
}

function renderToolbar(): HTMLElement {
  const modeLabel = state.demo ? "Demo" : state.connected ? "Live" : "Offline";
  const modeStatus = state.demo ? "demo" : state.connected ? "ok" : "offline";

  return el(
    "header",
    { className: "toolbar" },
    el(
      "div",
      { className: "brand" },
      el("span", { className: "brand-icon" }, iconArduinoLogo()),
      el(
        "div",
        { className: "brand-copy" },
        el("h1", { className: "brand-title", text: "Arduino Workbench" }),
        el(
          "span",
          { className: "brand-status", attrs: { "data-status": modeStatus } },
          el("span", { className: "status-dot" }),
          modeLabel,
        ),
      ),
    ),
    renderSegmentedControl(),
    el(
      "div",
      { className: "toolbar-actions" },
      el(
        "button",
        {
          className: `btn btn-tonal${state.demo ? " btn-active" : ""}`,
          attrs: {
            type: "button",
            "data-action": "demo",
            disabled: state.loading || !state.canCallServerTools,
            "aria-label": state.demo ? "Exit demo mode" : "Load demo data",
            title: state.demo ? "Exit demo mode" : "Load demo data",
          },
          on: {
            click: () => {
              if (state.demo) {
                void handleRefresh("demo");
              } else {
                void handleLoadDemo(true);
              }
            },
          },
        },
        state.demo ? "Exit Demo" : "Demo",
      ),
      el(
        "button",
        {
          className: "btn btn-tonal btn-refresh",
          attrs: {
            type: "button",
            "data-action": "refresh",
            disabled: state.loading || !state.canCallServerTools,
            "aria-label": "Refresh workbench snapshot",
            title: "Refresh workbench snapshot",
          },
          on: { click: () => void handleRefresh("refresh") },
        },
        iconRefresh(),
        el("span", {
          className: "btn-label-wide",
          text: state.loading ? "Refreshing…" : "Refresh",
        }),
      ),
      el(
        "button",
        {
          className: "btn btn-tonal btn-icon",
          attrs: {
            type: "button",
            "data-action": "theme",
            "aria-label": state.theme === "dark" ? "Switch to light mode" : "Switch to dark mode",
            title: state.theme === "dark" ? "Switch to light mode" : "Switch to dark mode",
          },
          on: {
            click: () => {
              const nextTheme: ThemeMode = state.theme === "dark" ? "light" : "dark";
              state.theme = nextTheme;
              const matchesHost = state.hostTheme !== undefined && nextTheme === state.hostTheme;
              if (matchesHost) {
                state.themeOverridden = false;
                document.documentElement.removeAttribute("data-theme-override");
              } else {
                state.themeOverridden = true;
                document.documentElement.setAttribute("data-theme-override", "true");
              }
              applyDocumentTheme(nextTheme);
              render({ restoreFocusSelector: '[data-action="theme"]' });
            },
          },
        },
        state.theme === "dark" ? iconSun() : iconMoon(),
      ),
    ),
  );
}

function render(opts?: RenderOptions): void {
  const shell = el("div", { className: "shell" });
  shell.appendChild(renderToolbar());

  if (state.notice) {
    shell.appendChild(
      el(
        "div",
        { className: "notice-banner", attrs: { role: "status", "aria-live": "polite" } },
        el("span", { text: state.notice }),
        el("button", {
          className: "btn btn-ghost",
          text: "Dismiss",
          attrs: { type: "button" },
          on: { click: () => setNotice(undefined) },
        }),
      ),
    );
  }

  if (state.warnings.length > 0) {
    shell.appendChild(
      el(
        "div",
        { className: "warning-strip" },
        el("strong", { text: state.truncated ? "Snapshot truncated (warnings)" : "Notices" }),
        el(
          "ul",
          { className: "warning-list" },
          ...state.warnings.slice(0, 6).map((w) => el("li", { text: w })),
        ),
      ),
    );
  }

  const activeBuild =
    state.builds.find((b) => b.build_id === state.selectedBuildID) ?? state.builds[0];

  let viewNode: HTMLElement;
  if (state.tab === "doctor") {
    viewNode = renderDoctorView({
      env: state.env,
      ports: state.ports,
      cores: state.cores,
      libraries: state.libraries,
      filterQuery: state.filterQuery,
      onFilterChange: (q) => {
        state.filterQuery = q;
      },
      canCallServerTools: state.canCallServerTools,
      canSendMessage: state.canSendMessage,
      onAskAgent: (p) => void handleAskAgent(p),
      onLoadDemo: () => void handleLoadDemo(),
    });
  } else if (state.tab === "memory") {
    viewNode = renderMemoryView({
      builds: state.builds,
      selectedBuildID: state.selectedBuildID,
      onSelectBuild: (id) => {
        state.selectedBuildID = id;
        syncModelContext("memory");
        render({ restoreFocusBuildID: id });
      },
      canCallServerTools: state.canCallServerTools,
      canSendMessage: state.canSendMessage,
      onAskAgent: (p) => void handleAskAgent(p),
      onLoadDemo: () => void handleLoadDemo(),
    });
  } else {
    viewNode = renderCrashView({
      crash: state.lastCrash,
      activeBuild,
      canCallServerTools: state.canCallServerTools,
      canSendMessage: state.canSendMessage,
      onAskAgent: (p) => void handleAskAgent(p),
      onOpenFile: (frame) => void handleOpenFile(frame),
      onLoadDemo: () => void handleLoadDemo(),
    });
  }

  viewNode.setAttribute("id", "wb-tabpanel-main");
  viewNode.setAttribute("role", "tabpanel");
  viewNode.setAttribute("aria-labelledby", `wb-tab-${state.tab}`);

  if (state.tab !== lastRenderedTab) {
    viewNode.classList.add("is-entering");
    lastRenderedTab = state.tab;
  }
  shell.appendChild(viewNode);

  clear(rootEl);
  rootEl.appendChild(shell);

  if (opts?.restoreFocusBuildID !== undefined) {
    const pills = rootEl.querySelectorAll("[data-build-id]");
    for (const node of pills) {
      if (node.getAttribute("data-build-id") === opts.restoreFocusBuildID) {
        (node as HTMLElement).focus();
        break;
      }
    }
  } else if (opts?.restoreFocusSelector) {
    const target = rootEl.querySelector(opts.restoreFocusSelector) as HTMLElement | null;
    if (target && !target.hasAttribute("disabled")) {
      target.focus();
    }
  }
}

// Register ALL SEP-1865 SDK handlers strictly BEFORE app.connect().
app.ontoolinput = () => {
  state.loading = true;
  render();
};

app.ontoolresult = (params) => {
  state.loading = false;
  if (params.isError) {
    setNotice("The latest tool invocation returned an error.");
    return;
  }
  if (params.structuredContent !== undefined) {
    ingestPayload(params.structuredContent);
  }
  render();
};

app.ontoolcancelled = () => {
  state.loading = false;
  setNotice("Tool invocation was canceled.");
};

app.onhostcontextchanged = (ctx) => {
  const prevTheme = state.theme;
  const prevOverridden = state.themeOverridden;
  applyHostContext(ctx);
  if (state.theme !== prevTheme || state.themeOverridden !== prevOverridden) {
    render();
  }
};

// Apply initial theme to document root BEFORE first render.
applyDocumentTheme(state.theme);

// Initial render immediately so UI is responsive before host handshake finishes.
render();

void (async () => {
  try {
    await app.connect();
    state.connected = true;
    applyHostContext(app.getHostContext());
    syncCapabilities();
    render();

    // If no initial tool result populated data yet and serverTools is available, hydrate snapshot.
    if (
      state.canCallServerTools &&
      !state.env &&
      state.builds.length === 0 &&
      !state.lastCrash
    ) {
      await handleRefresh();
    }
  } catch {
    state.connected = false;
    state.notice = "Running standalone (no MCP App host connected).";
    render();
  }
})();
