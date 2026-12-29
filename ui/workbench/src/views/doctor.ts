import { el } from "../dom.ts";
import {
  buildEnvTroubleshootPrompt,
  type EnrichedPort,
  type EnvironmentCheck,
  type InstalledCore,
  type InstalledLibrary,
  type ToolchainProbe,
} from "../schemas.ts";

export interface DoctorViewProps {
  env?: EnvironmentCheck;
  ports: EnrichedPort[];
  cores: InstalledCore[];
  libraries: InstalledLibrary[];
  filterQuery: string;
  onFilterChange: (q: string) => void;
  canSendMessage: boolean;
  onAskAgent: (prompt: string) => void;
}

function statusBadge(status: string): HTMLElement {
  switch (status) {
    case "found":
    case "ok":
    case "monitoring":
      return el("span", { className: "badge badge-ok" }, el("span", { className: "status-dot" }), status);
    case "not_installed":
    case "closed":
      return el("span", { className: "badge" }, status.replaceAll("_", " "));
    case "warn":
    case "releasing":
    case "uploading":
      return el("span", { className: "badge badge-warn" }, el("span", { className: "status-dot" }), status);
    default:
      return el("span", { className: "badge badge-critical" }, el("span", { className: "status-dot" }), status);
  }
}

function renderSummary(props: DoctorViewProps): HTMLElement {
  const { env } = props;
  if (!env) {
    return el(
      "div",
      { className: "empty-state" },
      el("p", { className: "empty-title", text: "Environment check unavailable" }),
      el("p", { className: "empty-desc", text: "Click Refresh to query arduino-cli readiness, or load Demo Data." }),
    );
  }

  return el(
    "div",
    { className: "kpi-grid" },
    el(
      "div",
      { className: "metric-card" },
      el("span", { className: "metric-label", text: "Status" }),
      el("div", { className: "metric-value" }, env.ok ? statusBadge("ok") : statusBadge("issues")),
      el("span", { className: "metric-sub", text: `${(env.issues ?? []).length} issue(s)` }),
    ),
    el(
      "div",
      { className: "metric-card" },
      el("span", { className: "metric-label", text: "arduino-cli" }),
      el("span", { className: "metric-value mono", text: env.cli_version || "missing" }),
      el("span", { className: "metric-sub", text: env.cli_discovery_source ? `source: ${env.cli_discovery_source}` : env.cli_binary }),
    ),
    el(
      "div",
      { className: "metric-card" },
      el("span", { className: "metric-label", text: "Active Serial" }),
      el("span", { className: "metric-value mono", text: String(env.active_sessions) }),
      el("span", { className: "metric-sub", text: `${props.ports.length} port(s) listed` }),
    ),
    el(
      "div",
      { className: "metric-card" },
      el("span", { className: "metric-label", text: "Workspace" }),
      el("span", { className: "metric-value", text: env.workspace_source || "default" }),
      el("span", { className: "metric-sub", text: `${(env.workspace_roots ?? [env.workspace_root]).length} root(s)` }),
    ),
  );
}

function renderRootsPanel(env: EnvironmentCheck): HTMLElement {
  const roots = env.workspace_roots && env.workspace_roots.length > 0 ? env.workspace_roots : [env.workspace_root];
  return el(
    "section",
    { className: "panel" },
    el(
      "div",
      { className: "panel-header" },
      el("h2", { className: "panel-title", text: "Workspace Roots" }),
      el("span", { className: "badge", text: env.workspace_source || "cwd" }),
    ),
    el(
      "div",
      { className: "panel-body" },
      el(
        "div",
        { className: "root-list" },
        ...roots.map((r) => el("div", { className: "root-item mono", text: r })),
      ),
    ),
  );
}

function renderPortsPanel(ports: EnrichedPort[]): HTMLElement {
  if (ports.length === 0) {
    return el(
      "section",
      { className: "panel" },
      el("div", { className: "panel-header" }, el("h2", { className: "panel-title", text: "Boards & Serial Ports" })),
      el("div", { className: "panel-body" }, el("span", { className: "muted", text: "No boards or serial ports detected." })),
    );
  }

  return el(
    "section",
    { className: "panel" },
    el(
      "div",
      { className: "panel-header" },
      el("h2", { className: "panel-title", text: "Boards & Serial Ports" }),
      el("span", { className: "badge mono", text: String(ports.length) }),
    ),
    el(
      "div",
      { className: "panel-body-tight table-wrap" },
      el(
        "table",
        { className: "data-table ports-table" },
        el(
          "thead",
          undefined,
          el(
            "tr",
            undefined,
            el("th", { text: "Port" }),
            el("th", { text: "Board / FQBN" }),
            el("th", { text: "Monitor" }),
            el("th", { className: "num col-wide-only", text: "Baud" }),
            el("th", { className: "num col-wide-only", text: "Buf" }),
          ),
        ),
        el(
          "tbody",
          undefined,
          ...ports.map((p) => {
            const board = p.matching_boards?.[0];
            const narrowMetaParts: string[] = [];
            if (p.monitor_baud_rate) narrowMetaParts.push(String(p.monitor_baud_rate));
            if (p.monitor_entries !== undefined) narrowMetaParts.push(`${p.monitor_entries} buf`);
            const narrowMeta = narrowMetaParts.join(" · ");
            return el(
              "tr",
              undefined,
              el("td", { className: "mono", text: p.address }),
              el(
                "td",
                { className: "port-board-cell" },
                board
                  ? el("div", undefined, el("div", { text: board.name }), el("div", { className: "muted mono", text: board.fqbn }))
                  : el("span", { className: "muted", text: p.protocol_label || p.label || "Unknown device" }),
              ),
              el(
                "td",
                undefined,
                statusBadge(p.monitor_state),
                narrowMeta ? el("div", { className: "port-meta-narrow muted mono", text: narrowMeta }) : null,
              ),
              el("td", { className: "num mono col-wide-only", text: p.monitor_baud_rate ? String(p.monitor_baud_rate) : "—" }),
              el("td", { className: "num mono col-wide-only", text: p.monitor_entries !== undefined ? String(p.monitor_entries) : "—" }),
            );
          }),
        ),
      ),
    ),
  );
}

function renderProbesPanel(probes: ToolchainProbe[]): HTMLElement {
  return el(
    "section",
    { className: "panel" },
    el(
      "div",
      { className: "panel-header" },
      el("h2", { className: "panel-title", text: "Crash-Decode Toolchains (addr2line)" }),
      el("span", { className: "badge mono", text: String(probes.length) }),
    ),
    el(
      "div",
      { className: "panel-body" },
      probes.length === 0
        ? el("span", { className: "muted", text: "No toolchain probes reported." })
        : el(
            "div",
            { className: "probe-list" },
            ...probes.map((p) =>
              el(
                "div",
                { className: "probe-row" },
                el(
                  "div",
                  undefined,
                  el("span", { className: "mono", text: p.arch }),
                  p.version ? el("span", { className: "muted mono", text: `  v${p.version}` }) : null,
                ),
                statusBadge(p.status),
                p.hint ? el("div", { className: "probe-hint", text: p.hint }) : null,
                p.error ? el("div", { className: "probe-hint", text: p.error }) : null,
              ),
            ),
          ),
    ),
  );
}

function renderCoresAndLibs(props: DoctorViewProps): HTMLElement {
  const q = props.filterQuery.trim().toLowerCase();
  const cores = props.cores.filter(
    (c) => !q || c.id.toLowerCase().includes(q) || (c.name ?? "").toLowerCase().includes(q),
  );
  const libs = props.libraries.filter(
    (l) => !q || l.name.toLowerCase().includes(q) || (l.author ?? "").toLowerCase().includes(q),
  );

  const filterInput = el("input", {
    className: "input",
    attrs: {
      type: "search",
      placeholder: "Filter cores & libraries…",
      "aria-label": "Filter cores and libraries",
      value: props.filterQuery,
      autocomplete: "off",
      spellcheck: "false",
    },
    on: {
      input: (ev) => {
        const target = ev.currentTarget as HTMLInputElement;
        props.onFilterChange(target.value);
      },
    },
  });

  return el(
    "div",
    { className: "view-stack" },
    el(
      "div",
      { className: "panel" },
      el(
        "div",
        { className: "panel-header" },
        el("h2", { className: "panel-title", text: "Cores & Libraries" }),
        el("div", { className: "filter-row" }, filterInput),
      ),
      el(
        "div",
        { className: "panel-body" },
        el(
          "div",
          { className: "two-col" },
          el(
            "div",
            { className: "view-stack" },
            el("div", { className: "metric-label", text: `Installed Cores (${cores.length})` }),
            cores.length === 0
              ? el("span", { className: "muted", text: q ? "No matching cores." : "No installed cores reported." })
              : el(
                  "div",
                  { className: "table-wrap" },
                  el(
                    "table",
                    { className: "data-table" },
                    el(
                      "tbody",
                      undefined,
                      ...cores.map((c) =>
                        el(
                          "tr",
                          undefined,
                          el("td", undefined, el("div", { className: "mono", text: c.id }), c.name ? el("div", { className: "muted", text: c.name }) : null),
                          el(
                            "td",
                            { className: "num mono" },
                            c.installed_version || "—",
                            c.latest_version && c.latest_version !== c.installed_version
                              ? el("span", { className: "badge badge-warn", text: `→ ${c.latest_version}` })
                              : null,
                          ),
                        ),
                      ),
                    ),
                  ),
                ),
          ),
          el(
            "div",
            { className: "view-stack" },
            el("div", { className: "metric-label", text: `Installed Libraries (${libs.length})` }),
            libs.length === 0
              ? el("span", { className: "muted", text: q ? "No matching libraries." : "No installed libraries reported." })
              : el(
                  "div",
                  { className: "table-wrap" },
                  el(
                    "table",
                    { className: "data-table" },
                    el(
                      "tbody",
                      undefined,
                      ...libs.map((l) =>
                        el(
                          "tr",
                          undefined,
                          el("td", undefined, el("div", { text: l.name }), l.author ? el("div", { className: "muted", text: l.author }) : null),
                          el("td", { className: "num mono", text: l.version || "—" }),
                        ),
                      ),
                    ),
                  ),
                ),
          ),
        ),
      ),
    ),
  );
}

export function renderDoctorView(props: DoctorViewProps): HTMLElement {
  const stack = el("div", { className: "view-stack" });
  stack.appendChild(renderSummary(props));

  if (props.env && !props.env.ok && props.canSendMessage) {
    stack.appendChild(
      el(
        "div",
        { className: "notice-banner" },
        el("span", { text: "Environment issues detected. Send a bounded diagnostic summary to the agent." }),
        el("button", {
          className: "btn btn-primary",
          text: "Troubleshoot",
          attrs: { type: "button" },
          on: { click: () => props.onAskAgent(buildEnvTroubleshootPrompt(props.env!)) },
        }),
      ),
    );
  }

  if (props.env?.issues && props.env.issues.length > 0) {
    stack.appendChild(
      el(
        "section",
        { className: "warning-strip" },
        el("strong", { text: "Environment Issues" }),
        el(
          "ul",
          { className: "warning-list" },
          ...props.env.issues.map((issue) => el("li", { text: issue })),
        ),
      ),
    );
  }

  if (props.env) {
    stack.appendChild(renderRootsPanel(props.env));
  }
  stack.appendChild(renderPortsPanel(props.ports));
  stack.appendChild(renderProbesPanel(props.env?.toolchain_probes ?? []));
  stack.appendChild(renderCoresAndLibs(props));
  return stack;
}
