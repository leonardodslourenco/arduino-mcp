import { el, iconSearch } from "../dom.ts";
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

function inlineStatus(status: string, labelOverride?: string): HTMLElement {
  const label = labelOverride ?? status.replaceAll("_", " ");
  let tone = "critical";
  let showDot = true;
  switch (status) {
    case "found":
    case "ok":
    case "monitoring":
      tone = "ok";
      break;
    case "not_installed":
    case "closed":
      tone = "muted";
      showDot = false;
      break;
    case "warn":
    case "releasing":
    case "uploading":
      tone = "warn";
      break;
    default:
      tone = "critical";
      break;
  }
  return el(
    "span",
    { className: "inline-status", attrs: { "data-status": tone } },
    showDot
      ? el("span", {
          className: status === "monitoring" ? "status-dot status-dot-live" : "status-dot",
        })
      : null,
    label,
  );
}

function renderHeroStrip(props: DoctorViewProps): HTMLElement {
  const { env } = props;
  if (!env) {
    return el(
      "div",
      { className: "empty-state" },
      el("p", { className: "empty-title", text: "Environment check unavailable" }),
      el("p", {
        className: "empty-desc",
        text: "Click Refresh to query arduino-cli readiness, or load Demo data.",
      }),
    );
  }

  const issueCount = (env.issues ?? []).length;
  const rootsCount = (env.workspace_roots && env.workspace_roots.length > 0
    ? env.workspace_roots
    : [env.workspace_root]
  ).length;

  return el(
    "section",
    { className: "panel hero-strip", attrs: { "aria-label": "Environment summary" } },
    el(
      "div",
      { className: "hero-stat" },
      el("span", { className: "hero-stat-label", text: "Status" }),
      el(
        "div",
        { className: "hero-stat-value" },
        env.ok
          ? el("span", { className: "hero-health", attrs: { "data-status": "ok" } }, el("span", { className: "status-dot status-dot-glow" }), "Healthy")
          : el("span", { className: "hero-health", attrs: { "data-status": "critical" } }, el("span", { className: "status-dot status-dot-glow" }), "Issues"),
      ),
      el("span", { className: "hero-stat-sub", text: issueCount === 0 ? "No issues" : `${issueCount} issue${issueCount === 1 ? "" : "s"}` }),
    ),
    el(
      "div",
      { className: "hero-stat" },
      el("span", { className: "hero-stat-label", text: "arduino-cli" }),
      el("span", { className: "hero-stat-value mono", text: env.cli_version || "missing" }),
      el("span", { className: "hero-stat-sub mono", text: env.cli_discovery_source || env.cli_binary }),
    ),
    el(
      "div",
      { className: "hero-stat" },
      el("span", { className: "hero-stat-label", text: "Serial" }),
      el("span", { className: "hero-stat-value mono", text: `${env.active_sessions} active` }),
      el("span", { className: "hero-stat-sub", text: `${props.ports.length} port${props.ports.length === 1 ? "" : "s"}` }),
    ),
    el(
      "div",
      { className: "hero-stat" },
      el("span", { className: "hero-stat-label", text: "Workspace" }),
      el("span", { className: "hero-stat-value", text: `${rootsCount} root${rootsCount === 1 ? "" : "s"}` }),
      el("span", { className: "hero-stat-sub mono", text: env.workspace_source || "cli" }),
    ),
  );
}

function renderPortsCard(ports: EnrichedPort[]): HTMLElement {
  return el(
    "section",
    { className: "panel" },
    el(
      "div",
      { className: "panel-header" },
      el("h2", { className: "panel-title", text: "Boards & Serial Ports" }),
      el("span", { className: "panel-meta mono", text: `${ports.length} detected` }),
    ),
    el(
      "div",
      { className: "panel-body-list" },
      ports.length === 0
        ? el("p", { className: "list-empty muted", text: "No boards or serial ports detected." })
        : el(
            "div",
            { className: "grouped-list" },
            ...ports.map((p) => {
              const board = p.matching_boards?.[0];
              const metaParts: string[] = [];
              if (p.monitor_baud_rate) metaParts.push(String(p.monitor_baud_rate));
              if (p.monitor_entries !== undefined) metaParts.push(`${p.monitor_entries} buf`);
              const metaText = metaParts.join(" · ");

              return el(
                "div",
                { className: "port-row" },
                el("span", { className: "port-chip mono", text: p.address }),
                el(
                  "div",
                  { className: "port-info" },
                  el("div", {
                    className: "port-board-name",
                    text: board ? board.name : p.protocol_label || p.label || "Unknown device",
                  }),
                  board
                    ? el("div", { className: "port-fqbn mono", text: board.fqbn })
                    : p.hardware_id
                      ? el("div", { className: "port-fqbn mono", text: p.hardware_id })
                      : null,
                ),
                el(
                  "div",
                  { className: "port-status-col" },
                  inlineStatus(p.monitor_state),
                  metaText ? el("span", { className: "port-meta mono", text: metaText }) : null,
                ),
              );
            }),
          ),
    ),
  );
}

function renderToolchainsAndWorkspaceCard(
  probes: ToolchainProbe[],
  env?: EnvironmentCheck,
): HTMLElement {
  const roots = env
    ? env.workspace_roots && env.workspace_roots.length > 0
      ? env.workspace_roots
      : [env.workspace_root]
    : [];

  return el(
    "section",
    { className: "panel" },
    el(
      "div",
      { className: "panel-header" },
      el("h2", { className: "panel-title", text: "Toolchains & Workspace" }),
      el("span", { className: "panel-meta mono", text: `${probes.length} probe${probes.length === 1 ? "" : "s"}` }),
    ),
    el(
      "div",
      { className: "panel-body-list" },
      probes.length === 0
        ? el("p", { className: "list-empty muted", text: "No addr2line toolchain probes reported." })
        : el(
            "div",
            { className: "grouped-list" },
            ...probes.map((p) =>
              el(
                "div",
                { className: "probe-item" },
                el(
                  "div",
                  { className: "probe-item-top" },
                  el(
                    "div",
                    { className: "probe-arch-wrap" },
                    el("span", { className: "probe-arch mono", text: p.arch.replaceAll("_", "-") }),
                    p.version ? el("span", { className: "probe-ver mono", text: `v${p.version}` }) : null,
                  ),
                  inlineStatus(p.status, p.status === "not_installed" ? "Not installed" : undefined),
                ),
                p.hint ? el("div", { className: "probe-hint mono", text: p.hint }) : null,
                p.error ? el("div", { className: "probe-hint probe-error", text: p.error }) : null,
              ),
            ),
          ),
      env
        ? el(
            "div",
            { className: "workspace-section" },
            el(
              "div",
              { className: "sub-header" },
              el("span", { className: "sub-title", text: "Workspace Roots" }),
              el("span", { className: "panel-meta mono", text: env.workspace_source || "cwd" }),
            ),
            el(
              "div",
              { className: "grouped-list" },
              ...roots.map((r) => el("div", { className: "root-path-row mono", text: r })),
            ),
          )
        : null,
    ),
  );
}

function renderCoresAndLibsCard(props: DoctorViewProps): HTMLElement {
  const q = props.filterQuery.trim().toLowerCase();
  const cores = props.cores.filter(
    (c) => !q || c.id.toLowerCase().includes(q) || (c.name ?? "").toLowerCase().includes(q),
  );
  const libs = props.libraries.filter(
    (l) => !q || l.name.toLowerCase().includes(q) || (l.author ?? "").toLowerCase().includes(q),
  );

  const filterInput = el("input", {
    className: "search-input",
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
    "section",
    { className: "panel" },
    el(
      "div",
      { className: "panel-header" },
      el("h2", { className: "panel-title", text: "Cores & Libraries" }),
      el("label", { className: "search-pill" }, iconSearch(), filterInput),
    ),
    el(
      "div",
      { className: "catalog-grid" },
      el(
        "div",
        { className: "catalog-col" },
        el(
          "div",
          { className: "sub-header" },
          el("span", { className: "sub-title", text: "Installed Cores" }),
          el("span", { className: "panel-meta mono", text: String(cores.length) }),
        ),
        cores.length === 0
          ? el("p", { className: "list-empty muted", text: q ? "No matching cores." : "No installed cores reported." })
          : el(
              "div",
              { className: "grouped-list" },
              ...cores.map((c) =>
                el(
                  "div",
                  { className: "catalog-row" },
                  el(
                    "div",
                    { className: "catalog-row-main" },
                    el("div", { className: "catalog-name mono", text: c.id }),
                    c.name ? el("div", { className: "catalog-sub", text: c.name }) : null,
                  ),
                  el(
                    "div",
                    { className: "catalog-ver mono" },
                    el("span", { text: c.installed_version || "—" }),
                    c.latest_version && c.latest_version !== c.installed_version
                      ? el("span", { className: "badge badge-warn", text: `→ ${c.latest_version}` })
                      : null,
                  ),
                ),
              ),
            ),
      ),
      el(
        "div",
        { className: "catalog-col" },
        el(
          "div",
          { className: "sub-header" },
          el("span", { className: "sub-title", text: "Installed Libraries" }),
          el("span", { className: "panel-meta mono", text: String(libs.length) }),
        ),
        libs.length === 0
          ? el("p", { className: "list-empty muted", text: q ? "No matching libraries." : "No installed libraries reported." })
          : el(
              "div",
              { className: "grouped-list" },
              ...libs.map((l) =>
                el(
                  "div",
                  { className: "catalog-row" },
                  el(
                    "div",
                    { className: "catalog-row-main" },
                    el("div", { className: "catalog-name", text: l.name }),
                    l.author ? el("div", { className: "catalog-sub", text: l.author }) : null,
                  ),
                  el("span", { className: "catalog-ver mono", text: l.version || "—" }),
                ),
              ),
            ),
      ),
    ),
  );
}

export function renderDoctorView(props: DoctorViewProps): HTMLElement {
  const stack = el("div", { className: "view-stack" });
  stack.appendChild(renderHeroStrip(props));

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

  stack.appendChild(
    el(
      "div",
      { className: "doctor-bento" },
      renderPortsCard(props.ports),
      renderToolchainsAndWorkspaceCard(props.env?.toolchain_probes ?? [], props.env),
    ),
  );
  stack.appendChild(renderCoresAndLibsCard(props));
  return stack;
}
