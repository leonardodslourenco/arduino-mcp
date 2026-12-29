import { el, fmtBytes, fmtDeltaBytes, fmtKB, fmtPct, fmtShortBuildLabel, fmtTime } from "../dom.ts";
import {
  buildMemorySummaryPrompt,
  type MemoryUsage,
  type SectionSize,
  type WorkbenchBuildSummary,
} from "../schemas.ts";

export interface MemoryViewProps {
  builds: WorkbenchBuildSummary[];
  selectedBuildID?: string;
  onSelectBuild: (buildID: string) => void;
  canSendMessage: boolean;
  onAskAgent: (prompt: string) => void;
  onLoadDemo: () => void;
}

const SEG_COLORS = ["var(--wb-seg-1)", "var(--wb-seg-2)", "var(--wb-seg-3)"];
const FLASH_NAME_RE = /^\.?(?:text|rodata|irom|flash)/i;
const RAM_NAME_RE = /^\.?(?:bss|data|dram|iram)/i;

interface ClassifiedSections {
  flash: SectionSize[];
  ram: SectionSize[];
  colorByName: Map<string, string>;
}

function classifySections(build: WorkbenchBuildSummary): ClassifiedSections {
  const flash: SectionSize[] = [];
  const ram: SectionSize[] = [];
  const distinctMax = build.flash.max_bytes !== build.ram.max_bytes;

  for (const s of build.sections ?? []) {
    if (s.size <= 0) continue;
    const name = s.name.trim();
    if (FLASH_NAME_RE.test(name)) {
      flash.push(s);
    } else if (RAM_NAME_RE.test(name)) {
      ram.push(s);
    } else if (distinctMax && s.max_size > 0 && s.max_size === build.flash.max_bytes) {
      flash.push(s);
    } else if (distinctMax && s.max_size > 0 && s.max_size === build.ram.max_bytes) {
      ram.push(s);
    }
  }

  flash.sort((a, b) => b.size - a.size);
  ram.sort((a, b) => b.size - a.size);

  const colorByName = new Map<string, string>();
  flash.slice(0, SEG_COLORS.length).forEach((s, idx) => {
    colorByName.set(s.name, SEG_COLORS[idx]);
  });
  ram.slice(0, SEG_COLORS.length).forEach((s, idx) => {
    colorByName.set(s.name, SEG_COLORS[idx]);
  });

  return { flash, ram, colorByName };
}

function statusPill(status: string): HTMLElement {
  const cls =
    status === "critical"
      ? "badge badge-critical"
      : status === "warn"
        ? "badge badge-warn"
        : status === "ok"
          ? "badge badge-ok"
          : "badge";
  return el("span", { className: cls }, status);
}

function statusDotColor(status: string): string {
  switch (status) {
    case "critical":
      return "var(--wb-critical)";
    case "warn":
      return "var(--wb-warn)";
    case "ok":
      return "var(--wb-ok)";
    default:
      return "var(--wb-text-muted)";
  }
}

function renderSegmentedCard(
  title: string,
  usage: MemoryUsage,
  poolSections: SectionSize[],
): HTMLElement {
  const deltaText = fmtDeltaBytes(usage.delta_bytes);
  const deltaState =
    usage.delta_bytes === undefined || usage.delta_bytes === 0
      ? "flat"
      : usage.delta_bytes > 0
        ? "up"
        : "down";

  const totalSec = poolSections.reduce((acc, s) => acc + s.size, 0);
  const useSegmented = poolSections.length > 0 && usage.max_bytes > 0 && totalSec > 0;

  let barNode: HTMLElement;
  let legendNode: HTMLElement | null = null;

  if (useSegmented) {
    const top = poolSections.slice(0, SEG_COLORS.length - (poolSections.length > SEG_COLORS.length ? 1 : 0));
    const overflow = poolSections.slice(top.length);
    const displaySegs: Array<{ label: string; size: number; color: string }> = top.map((s, idx) => ({
      label: s.name,
      size: s.size,
      color: SEG_COLORS[idx],
    }));
    if (overflow.length > 0) {
      displaySegs.push({
        label: "other",
        size: overflow.reduce((acc, s) => acc + s.size, 0),
        color: SEG_COLORS[SEG_COLORS.length - 1],
      });
    }
    const denom = Math.max(usage.max_bytes, totalSec);

    barNode = el(
      "div",
      {
        className: "seg-bar",
        attrs: { role: "progressbar", "aria-label": `${title} usage` },
      },
      ...displaySegs.map((seg) =>
        el("span", {
          className: "seg-item",
          attrs: { title: `${seg.label}: ${fmtBytes(seg.size)}` },
          style: {
            width: `${Math.max(0.8, (seg.size / denom) * 100).toFixed(2)}%`,
            background: seg.color,
          },
        }),
      ),
    );

    legendNode = el(
      "div",
      { className: "seg-legend" },
      ...displaySegs.map((seg) =>
        el(
          "span",
          { className: "seg-legend-item" },
          el("span", { className: "legend-dot", style: { background: seg.color } }),
          el("span", { className: "mono", text: seg.label }),
          el("span", { className: "seg-legend-val mono", text: fmtKB(seg.size) }),
        ),
      ),
      el(
        "span",
        { className: "seg-legend-item seg-legend-free" },
        el("span", { className: "legend-ring" }),
        el("span", { text: "Free" }),
        el("span", { className: "seg-legend-val mono", text: fmtKB(Math.max(0, usage.free_bytes)) }),
      ),
    );
  } else {
    const pct = Math.max(0, Math.min(100, usage.used_pct));
    barNode = el(
      "div",
      {
        className: "seg-bar",
        attrs: { role: "progressbar", "aria-label": `${title} usage` },
      },
      el("span", {
        className: "seg-item meter-fill",
        attrs: { "data-status": usage.status },
        style: { width: `${pct.toFixed(2)}%` },
      }),
    );
    legendNode = el(
      "div",
      { className: "seg-legend" },
      el("span", { className: "muted", text: `source: ${usage.source}` }),
    );
  }

  return el(
    "section",
    { className: "panel memory-hero-card" },
    el(
      "div",
      { className: "memory-card-head" },
      el(
        "div",
        { className: "memory-card-title-row" },
        el("h2", { className: "panel-title", text: title }),
        statusPill(usage.status),
      ),
      deltaText
        ? el("span", {
            className: "delta-pill mono",
            attrs: { "data-status": deltaState },
            text: deltaText,
          })
        : null,
    ),
    el(
      "div",
      { className: "memory-hero-readout" },
      el("span", { className: "hero-pct mono", text: fmtPct(usage.used_pct) }),
      el(
        "div",
        { className: "memory-bytes mono" },
        el("span", { text: `${fmtBytes(usage.used_bytes)} / ${fmtBytes(usage.max_bytes)}` }),
        el("span", { className: "muted", text: `${fmtBytes(usage.free_bytes)} free` }),
      ),
    ),
    barNode,
    legendNode,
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
        className: "btn btn-primary",
        text: "Load Demo Data",
        attrs: { type: "button" },
        on: { click: props.onLoadDemo },
      }),
    );
  }

  const active =
    props.builds.find((b) => b.build_id === props.selectedBuildID) ?? props.builds[0];
  const classified = classifySections(active);

  const stack = el("div", { className: "view-stack" });

  // Inline build switcher pills sitting directly on canvas (no outer panel box)
  if (props.builds.length > 1) {
    stack.appendChild(
      el(
        "div",
        { className: "build-pill-bar", attrs: { role: "tablist", "aria-label": "Tracked builds" } },
        ...props.builds.map((b) =>
          el(
            "button",
            {
              className: "build-pill",
              attrs: {
                type: "button",
                role: "tab",
                "aria-selected": b.build_id === active.build_id ? "true" : "false",
                "data-build-id": b.build_id,
              },
              on: { click: () => props.onSelectBuild(b.build_id) },
            },
            el("span", {
              className: "status-dot",
              style: { background: statusDotColor(b.overall_status) },
            }),
            el("span", { className: "build-pill-name", text: fmtShortBuildLabel(b) }),
            el("span", { className: "build-pill-pct mono", text: fmtPct(b.flash.used_pct) }),
          ),
        ),
      ),
    );
  }

  // Hero 2-column Bento row: Flash Storage & Dynamic RAM
  stack.appendChild(
    el(
      "div",
      { className: "memory-hero-grid" },
      renderSegmentedCard("Flash Storage", active.flash, classified.flash),
      renderSegmentedCard("Dynamic RAM", active.ram, classified.ram),
    ),
  );

  // Bottom Bento card: Section Breakdown & Build Details
  const sections = [...(active.sections ?? [])].sort((a, b) => b.size - a.size);
  const largestSection = sections.reduce((max, s) => Math.max(max, s.size), 0);

  stack.appendChild(
    el(
      "section",
      { className: "panel" },
      el(
        "div",
        { className: "panel-header" },
        el(
          "div",
          { className: "memory-detail-head" },
          el("h2", { className: "panel-title", text: fmtShortBuildLabel(active) }),
          el(
            "div",
            { className: "meta-chips" },
            el("span", { className: "meta-chip mono", text: active.fqbn }),
            active.elf_size_bytes
              ? el("span", { className: "meta-chip mono", text: `ELF ${fmtKB(active.elf_size_bytes)}` })
              : null,
            el("span", { className: "meta-chip mono", text: fmtTime(active.measured_at_utc) }),
          ),
        ),
        props.canSendMessage
          ? el("button", {
              className: "btn btn-tonal",
              text: "Ask Agent to Optimize",
              attrs: { type: "button" },
              on: { click: () => props.onAskAgent(buildMemorySummaryPrompt(active)) },
            })
          : null,
      ),
      sections.length === 0
        ? el("div", { className: "panel-body muted", text: "No section breakdown reported for this build." })
        : el(
            "div",
            { className: "panel-body-list" },
            el(
              "div",
              { className: "grouped-list" },
              ...sections.map((s) => {
                const denom = s.max_size > 0 ? s.max_size : largestSection;
                const pct = denom > 0 ? Math.max(0, Math.min(100, (s.size / denom) * 100)) : 0;
                const shareLabel = s.max_size > 0 ? `${((s.size / s.max_size) * 100).toFixed(1)}%` : "—";
                const segColor = classified.colorByName.get(s.name) ?? "var(--wb-accent)";
                return el(
                  "div",
                  { className: "section-row" },
                  el(
                    "div",
                    { className: "section-name-col" },
                    el("span", { className: "legend-dot", style: { background: segColor } }),
                    el("span", { className: "mono section-name", text: s.name }),
                  ),
                  el(
                    "div",
                    { className: "mini-bar-track", attrs: { "aria-hidden": "true" } },
                    el("span", {
                      className: "mini-bar-fill",
                      style: { width: `${pct.toFixed(2)}%`, background: segColor },
                    }),
                  ),
                  el("span", { className: "mono section-bytes", text: fmtBytes(s.size) }),
                  el("span", { className: "mono section-share muted", text: shareLabel }),
                );
              }),
            ),
          ),
    ),
  );

  return stack;
}
