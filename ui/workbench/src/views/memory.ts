import { el, fmtBytes, fmtDeltaBytes, fmtKB, fmtPct, fmtShortBuildLabel, fmtTime } from "../dom.ts";
import { buildMemorySummaryPrompt, type MemoryUsage, type WorkbenchBuildSummary } from "../schemas.ts";

export interface MemoryViewProps {
  builds: WorkbenchBuildSummary[];
  selectedBuildID?: string;
  onSelectBuild: (buildID: string) => void;
  canSendMessage: boolean;
  onAskAgent: (prompt: string) => void;
  onLoadDemo: () => void;
}

function overallBadge(status: string): HTMLElement {
  const cls =
    status === "critical"
      ? "badge badge-critical"
      : status === "warn"
        ? "badge badge-warn"
        : status === "ok"
          ? "badge badge-ok"
          : "badge";
  return el("span", { className: cls }, el("span", { className: "status-dot" }), status);
}

function renderMeter(label: string, usage: MemoryUsage): HTMLElement {
  const pct = Math.max(0, Math.min(100, usage.used_pct));
  const deltaText = fmtDeltaBytes(usage.delta_bytes);
  const deltaState =
    usage.delta_bytes === undefined || usage.delta_bytes === 0
      ? "flat"
      : usage.delta_bytes > 0
        ? "up"
        : "down";

  const fill = el("div", {
    className: "meter-fill",
    attrs: { "data-status": usage.status },
    style: { width: `${pct.toFixed(2)}%` },
  });

  return el(
    "div",
    { className: "meter-card" },
    el(
      "div",
      { className: "meter-top" },
      el("span", { className: "meter-title" }, label, overallBadge(usage.status)),
      el("span", { className: "meter-pct mono", text: fmtPct(usage.used_pct) }),
    ),
    el("div", { className: "meter-track", attrs: { role: "progressbar", "aria-label": `${label} usage` } }, fill),
    el(
      "div",
      { className: "meter-sub" },
      el(
        "span",
        { className: "mono" },
        `${fmtBytes(usage.used_bytes)} / ${fmtBytes(usage.max_bytes)}  (${fmtBytes(usage.free_bytes)} free)`,
      ),
      deltaText
        ? el("span", {
            className: "delta-pill mono",
            attrs: { "data-status": deltaState },
            text: `Δ ${deltaText}`,
          })
        : el("span", { className: "muted", text: `source: ${usage.source}` }),
    ),
  );
}

export function renderMemoryView(props: MemoryViewProps): HTMLElement {
  if (props.builds.length === 0) {
    return el(
      "div",
      { className: "empty-state" },
      el("p", { className: "empty-title", text: "No build memory snapshots found" }),
      el("p", {
        className: "empty-desc",
        text: "Compile a sketch with sketch_compile or memory_report(compile: true) to inspect Flash/RAM usage and deltas.",
      }),
      el("button", {
        className: "btn",
        text: "Load Demo Data",
        attrs: { type: "button" },
        on: { click: props.onLoadDemo },
      }),
    );
  }

  const active =
    props.builds.find((b) => b.build_id === props.selectedBuildID) ?? props.builds[0];

  const stack = el("div", { className: "view-stack" });

  // Multi-build switcher
  if (props.builds.length > 1) {
    stack.appendChild(
      el(
        "section",
        { className: "panel" },
        el(
          "div",
          { className: "panel-header" },
          el("h2", { className: "panel-title", text: "Builds" }),
          el("span", { className: "badge mono", text: `${props.builds.length} tracked` }),
        ),
        el(
          "div",
          { className: "panel-body" },
          el(
            "div",
            { className: "build-switcher", attrs: { role: "tablist", "aria-label": "Tracked builds" } },
            ...props.builds.map((b) =>
              el(
                "button",
                {
                  className: "build-chip",
                  attrs: {
                    type: "button",
                    role: "tab",
                    "aria-selected": b.build_id === active.build_id ? "true" : "false",
                    "data-build-id": b.build_id,
                  },
                  on: { click: () => props.onSelectBuild(b.build_id) },
                },
                el("span", { className: "build-chip-name", text: fmtShortBuildLabel(b) }),
                el(
                  "span",
                  { className: "build-chip-meta mono" },
                  `${fmtPct(b.flash.used_pct)} Flash · ${fmtPct(b.ram.used_pct)} RAM`,
                ),
              ),
            ),
          ),
        ),
      ),
    );
  }

  // Active build overview + Flash/RAM meters
  stack.appendChild(
    el(
      "section",
      { className: "panel" },
      el(
        "div",
        { className: "panel-header" },
        el(
          "div",
          { className: "crash-badges" },
          el("h2", { className: "panel-title", text: fmtShortBuildLabel(active) }),
          overallBadge(active.overall_status),
        ),
        props.canSendMessage
          ? el("button", {
              className: "btn btn-ghost",
              text: "Ask Agent to Optimize",
              attrs: { type: "button" },
              on: { click: () => props.onAskAgent(buildMemorySummaryPrompt(active)) },
            })
          : null,
      ),
      el(
        "div",
        { className: "panel-body view-stack" },
        el(
          "div",
          { className: "meta-row" },
          el("span", { className: "meta-pair" }, el("span", { className: "meta-key", text: "FQBN:" }), el("span", { className: "mono", text: active.fqbn })),
          active.elf_size_bytes
            ? el("span", { className: "meta-pair" }, el("span", { className: "meta-key", text: "ELF:" }), el("span", { className: "mono", text: fmtKB(active.elf_size_bytes) }))
            : null,
          el("span", { className: "meta-pair" }, el("span", { className: "meta-key", text: "Measured:" }), el("span", { className: "mono", text: fmtTime(active.measured_at_utc) })),
        ),
        el(
          "div",
          { className: "meter-stack" },
          renderMeter("Flash (Program Storage)", active.flash),
          renderMeter("RAM (Dynamic Memory)", active.ram),
        ),
      ),
    ),
  );

  // Sections table
  const sections = [...(active.sections ?? [])].sort((a, b) => b.size - a.size);
  if (sections.length > 0) {
    stack.appendChild(
      el(
        "section",
        { className: "panel" },
        el(
          "div",
          { className: "panel-header" },
          el("h2", { className: "panel-title", text: "Memory Sections" }),
          el("span", { className: "badge mono", text: String(sections.length) }),
        ),
        el(
          "div",
          { className: "panel-body-tight table-wrap" },
          el(
            "table",
            { className: "data-table" },
            el(
              "thead",
              undefined,
              el(
                "tr",
                undefined,
                el("th", { text: "Section" }),
                el("th", { className: "num", text: "Size" }),
                el("th", { className: "num", text: "Max" }),
                el("th", { className: "num", text: "Share" }),
              ),
            ),
            el(
              "tbody",
              undefined,
              ...sections.map((s) => {
                const share = s.max_size > 0 ? `${((s.size / s.max_size) * 100).toFixed(1)}%` : "—";
                return el(
                  "tr",
                  undefined,
                  el("td", { className: "mono", text: s.name }),
                  el("td", { className: "num mono", text: fmtBytes(s.size) }),
                  el("td", { className: "num mono muted", text: s.max_size > 0 ? fmtBytes(s.max_size) : "—" }),
                  el("td", { className: "num mono", text: share }),
                );
              }),
            ),
          ),
        ),
      ),
    );
  }

  return stack;
}
