import { el, fmtBytes, fmtDeltaBytes, fmtKB, fmtPct, fmtShortBuildLabel, fmtTime, svgEl } from "../dom.ts";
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
  canCallServerTools: boolean;
  canSendMessage: boolean;
  onAskAgent: (prompt: string) => void;
  onLoadDemo: () => void;
}

type PoolKey = "flash" | "ram";

const FLASH_COLORS = ["var(--wb-seg-1)", "var(--wb-seg-2)", "var(--wb-seg-3)"];
const RAM_COLORS = ["var(--wb-ram-1)", "var(--wb-ram-2)", "var(--wb-ram-3)"];
const FLASH_NAME_RE = /^\.?(?:text|rodata|irom|flash)/i;
const RAM_NAME_RE = /^\.?(?:bss|data|dram|iram)/i;
const DONUT_RADIUS = 46;
const DONUT_CIRCUMFERENCE = 2 * Math.PI * DONUT_RADIUS;
const DONUT_STROKE_BASE = 11;
const DONUT_GAP_PX = 2.5;
const DONUT_OVERFLOW_RADIUS = 55;

interface SectionMeta {
  pool: PoolKey;
  segIdx: number;
  color: string;
}

interface ClassifiedSections {
  flash: SectionSize[];
  ram: SectionSize[];
  metaByName: Map<string, SectionMeta>;
}

interface DonutSegment {
  label: string;
  size: number;
  sharePct: number;
  color: string;
}

interface DonutCenterOverride {
  pct: string;
  label: string;
  sub: string;
}

interface PoolController {
  denom: number;
  useSegmented: boolean;
  bindRow: (row: HTMLElement, segIdx: number, section: SectionSize) => boolean;
}

function poolColors(pool: PoolKey): string[] {
  return pool === "ram" ? RAM_COLORS : FLASH_COLORS;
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

  const metaByName = new Map<string, SectionMeta>();
  const assignPoolMeta = (pool: PoolKey, items: SectionSize[]): void => {
    const palette = poolColors(pool);
    items.forEach((s, idx) => {
      const segIdx = Math.min(idx, palette.length - 1);
      metaByName.set(s.name, {
        pool,
        segIdx,
        color: palette[segIdx],
      });
    });
  };
  assignPoolMeta("flash", flash);
  assignPoolMeta("ram", ram);

  return { flash, ram, metaByName };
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

function semanticArcColor(status: string, pool: PoolKey): string {
  switch (status) {
    case "critical":
      return "var(--wb-critical)";
    case "warn":
      return "var(--wb-warn)";
    default:
      return pool === "ram" ? "var(--wb-ram-1)" : "var(--wb-accent)";
  }
}

function formatFreeText(freeBytes: number, formatter: (b: number) => string): string {
  if (freeBytes < 0) {
    return `${formatter(Math.abs(freeBytes))} over`;
  }
  return `${formatter(freeBytes)} free`;
}

function formatDeltaText(usage: MemoryUsage): string {
  const bytesPart = fmtDeltaBytes(usage.delta_bytes);
  if (!bytesPart) return "";
  if (usage.delta_pct !== undefined && Number.isFinite(usage.delta_pct)) {
    const pctSign = usage.delta_pct > 0 ? "+" : "";
    return `${bytesPart} (${pctSign}${usage.delta_pct.toFixed(1)}%)`;
  }
  return bytesPart;
}

function shortBoardTarget(fqbn: string): string {
  const parts = fqbn.split(":");
  return parts[parts.length - 1] || fqbn;
}

function setCenterValue(node: HTMLElement, text: string): void {
  node.textContent = text;
  node.classList.toggle("is-long", text.length >= 6);
}

function renderDonutCard(
  pool: PoolKey,
  title: string,
  shortLabel: string,
  usage: MemoryUsage,
  poolSections: SectionSize[],
): { card: HTMLElement; controller: PoolController } {
  const palette = poolColors(pool);
  const deltaText = formatDeltaText(usage);
  const deltaState =
    usage.delta_bytes === undefined || usage.delta_bytes === 0
      ? "flat"
      : usage.delta_bytes > 0
        ? "up"
        : "down";

  const totalSec = poolSections.reduce((acc, s) => acc + s.size, 0);
  const useSegmented = poolSections.length > 0 && usage.max_bytes > 0 && totalSec > 0;
  const denom = Math.max(usage.max_bytes, 1);
  const geomScale = totalSec > usage.max_bytes && totalSec > 0 ? usage.max_bytes / totalSec : 1;
  const isOver = usage.free_bytes < 0;
  const donutStatus = isOver ? "critical" : usage.status;

  const defaultPct = fmtPct(usage.used_pct);
  const centerVal = el("span", {
    className: `donut-center-val mono${defaultPct.length >= 6 ? " is-long" : ""}`,
    text: defaultPct,
  });
  const centerLabel = el("span", { className: "donut-center-label", text: shortLabel });
  const centerSub = el("span", { className: "donut-center-sub mono", text: "" });
  const centerOverlay = el(
    "div",
    { className: "donut-center", attrs: { "aria-hidden": "true" } },
    centerVal,
    centerLabel,
    centerSub,
  );
  const liveAnnounce = el("span", {
    className: "sr-only",
    attrs: { "aria-live": "polite" },
    text: "",
  });

  const arcs: Array<SVGElement | null> = [];
  const legendButtons: HTMLElement[] = [];
  const boundRows: Array<{ el: HTMLElement; segIdx: number }> = [];
  let displaySegs: DonutSegment[] = [];

  const arcGroup = svgEl("g", { class: "donut-arcs", transform: "rotate(-90 60 60)" });
  const svgChildren: SVGElement[] = [
    svgEl("circle", {
      cx: 60,
      cy: 60,
      r: DONUT_RADIUS,
      fill: "none",
      class: "donut-track",
      "stroke-width": DONUT_STROKE_BASE,
    }),
    arcGroup,
  ];
  if (isOver) {
    svgChildren.push(
      svgEl("circle", {
        cx: 60,
        cy: 60,
        r: DONUT_OVERFLOW_RADIUS,
        fill: "none",
        class: "donut-overflow-ring",
        "stroke-width": 1.5,
      }),
    );
  }

  const donutSvg = svgEl(
    "svg",
    {
      width: 132,
      height: 132,
      viewBox: "0 0 120 120",
      class: "donut-svg",
      role: "img",
      "aria-label": `${title}: ${defaultPct} used${isOver ? " (overflow)" : ""}`,
    },
    ...svgChildren,
  );

  const setActive = (segIdx: number | null, override?: DonutCenterOverride): void => {
    if (segIdx === null || !displaySegs[segIdx]) {
      donutSvg.classList.remove("has-hover");
      centerOverlay.classList.remove("is-inspecting");
      arcs.forEach((a) => a?.classList.remove("is-active"));
      legendButtons.forEach((b) => {
        b.classList.remove("is-active");
        b.setAttribute("aria-pressed", "false");
      });
      boundRows.forEach((r) => r.el.classList.remove("is-active"));
      setCenterValue(centerVal, defaultPct);
      centerLabel.textContent = shortLabel;
      centerSub.textContent = "";
      liveAnnounce.textContent = "";
      return;
    }

    const seg = displaySegs[segIdx];
    const activePct = override ? override.pct : fmtPct(seg.sharePct);
    const activeLabel = override ? override.label : seg.label;
    const activeSub = override ? override.sub : fmtKB(seg.size);

    donutSvg.classList.add("has-hover");
    centerOverlay.classList.add("is-inspecting");
    arcs.forEach((a, i) => a?.classList.toggle("is-active", i === segIdx));
    legendButtons.forEach((b, i) => {
      const selected = i === segIdx;
      b.classList.toggle("is-active", selected);
      b.setAttribute("aria-pressed", selected ? "true" : "false");
    });
    boundRows.forEach((r) => r.el.classList.toggle("is-active", r.segIdx === segIdx));
    setCenterValue(centerVal, activePct);
    centerLabel.textContent = activeLabel;
    centerSub.textContent = activeSub;
    liveAnnounce.textContent = `${activeLabel}: ${activePct}, ${activeSub}`;
  };

  let legendNode: HTMLElement;

  if (useSegmented) {
    const hasOverflow = poolSections.length > palette.length;
    const top = poolSections.slice(0, hasOverflow ? palette.length - 1 : palette.length);
    const overflow = poolSections.slice(top.length);

    displaySegs = top.map((s, idx) => ({
      label: s.name,
      size: s.size,
      sharePct: (s.size / denom) * 100,
      color: palette[idx],
    }));
    if (overflow.length > 0) {
      const otherSize = overflow.reduce((acc, s) => acc + s.size, 0);
      displaySegs.push({
        label: "other",
        size: otherSize,
        sharePct: (otherSize / denom) * 100,
        color: palette[palette.length - 1],
      });
    }

    const multi = displaySegs.length > 1;
    let offset = 0;
    displaySegs.forEach((seg, idx) => {
      const rawLen = ((seg.size * geomScale) / denom) * DONUT_CIRCUMFERENCE;
      const gap = multi ? Math.min(DONUT_GAP_PX, rawLen * 0.35) : 0;
      const drawnLen = Math.max(0, rawLen - gap);
      const dashOffset = -(offset + gap / 2);
      offset += rawLen;

      if (drawnLen <= 0.05) {
        arcs.push(null);
        return;
      }

      const arc = svgEl("circle", {
        cx: 60,
        cy: 60,
        r: DONUT_RADIUS,
        fill: "none",
        stroke: seg.color,
        "stroke-width": DONUT_STROKE_BASE,
        "stroke-linecap": "butt",
        "stroke-dasharray": `${drawnLen.toFixed(2)} ${DONUT_CIRCUMFERENCE.toFixed(2)}`,
        "stroke-dashoffset": dashOffset.toFixed(2),
        class: "donut-arc",
      });
      arc.addEventListener("mouseenter", () => setActive(idx));
      arc.addEventListener("mouseleave", () => setActive(null));
      arcs.push(arc);
      arcGroup.appendChild(arc);
    });

    displaySegs.forEach((seg, idx) => {
      const btn = el(
        "button",
        {
          className: "seg-legend-btn",
          attrs: {
            type: "button",
            "aria-pressed": "false",
            "aria-label": `Inspect ${seg.label}: ${fmtKB(seg.size)} (${fmtPct(seg.sharePct)})`,
          },
          on: {
            mouseenter: () => setActive(idx),
            mouseleave: () => setActive(null),
            focus: () => setActive(idx),
            blur: () => setActive(null),
            click: () => {
              const isAlready = btn.getAttribute("aria-pressed") === "true";
              setActive(isAlready ? null : idx);
            },
          },
        },
        el("span", { className: "legend-dot", style: { background: seg.color } }),
        el("span", { className: "seg-legend-name mono", text: seg.label }),
        el("span", { className: "seg-legend-val mono", text: fmtKB(seg.size) }),
      );
      legendButtons.push(btn);
    });

    legendNode = el(
      "div",
      { className: "seg-legend-list" },
      ...legendButtons,
      el(
        "div",
        { className: "seg-legend-static" },
        el("span", { className: isOver ? "legend-ring legend-ring-over" : "legend-ring" }),
        el("span", { className: "seg-legend-name", text: isOver ? "Over" : "Free" }),
        el("span", { className: "seg-legend-val mono", text: fmtKB(Math.abs(usage.free_bytes)) }),
      ),
    );
  } else {
    const clampedPct = Math.max(0, Math.min(100, usage.used_pct));
    const drawnLen = (clampedPct / 100) * DONUT_CIRCUMFERENCE;
    const singleColor = semanticArcColor(donutStatus, pool);
    displaySegs = [
      {
        label: shortLabel,
        size: usage.used_bytes,
        sharePct: usage.used_pct,
        color: singleColor,
      },
    ];
    if (drawnLen > 0.05) {
      const arc = svgEl("circle", {
        cx: 60,
        cy: 60,
        r: DONUT_RADIUS,
        fill: "none",
        stroke: singleColor,
        "stroke-width": DONUT_STROKE_BASE,
        "stroke-linecap": clampedPct < 98 ? "round" : "butt",
        "stroke-dasharray": `${drawnLen.toFixed(2)} ${DONUT_CIRCUMFERENCE.toFixed(2)}`,
        "stroke-dashoffset": "0",
        class: "donut-arc",
      });
      arcs.push(arc);
      arcGroup.appendChild(arc);
    }
    legendNode = el(
      "div",
      { className: "seg-legend-list" },
      el("span", { className: "muted", text: `source: ${usage.source}` }),
    );
  }

  const exactTooltip = `${fmtBytes(usage.used_bytes)} / ${fmtBytes(usage.max_bytes)} (${formatFreeText(usage.free_bytes, fmtBytes)})`;
  const freeTextKB = formatFreeText(usage.free_bytes, fmtKB);

  const card = el(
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
      { className: "memory-hero-body" },
      el(
        "div",
        {
          className: `donut-wrap${isOver ? " donut-wrap-overflow" : ""}`,
          attrs: { "data-status": donutStatus },
        },
        donutSvg,
        centerOverlay,
        liveAnnounce,
      ),
      el(
        "div",
        { className: "memory-hero-stats" },
        el(
          "div",
          { className: "memory-bytes mono", attrs: { title: exactTooltip } },
          el("span", {
            className: "memory-bytes-used",
            text: `${fmtKB(usage.used_bytes)} / ${fmtKB(usage.max_bytes)}`,
          }),
          el("span", {
            className: isOver ? "memory-bytes-over" : "muted",
            text: freeTextKB,
          }),
        ),
        legendNode,
      ),
    ),
  );

  const controller: PoolController = {
    denom,
    useSegmented,
    bindRow: (row, segIdx, section) => {
      if (!useSegmented || !displaySegs[segIdx]) return false;
      boundRows.push({ el: row, segIdx });
      const override: DonutCenterOverride = {
        pct: fmtPct((section.size / denom) * 100),
        label: section.name,
        sub: fmtKB(section.size),
      };
      row.addEventListener("mouseenter", () => setActive(segIdx, override));
      row.addEventListener("mouseleave", () => setActive(null));
      return true;
    },
  };

  return { card, controller };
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
        attrs: { type: "button", disabled: !props.canCallServerTools },
        on: { click: props.onLoadDemo },
      }),
    );
  }

  const activeIdx = Math.max(
    0,
    props.builds.findIndex((b) => b.build_id === props.selectedBuildID),
  );
  const active = props.builds[activeIdx];
  const classified = classifySections(active);

  const stack = el("div", { className: "view-stack" });
  const hasMultipleBuilds = props.builds.length > 1;

  // Inline build switcher pills sitting directly on canvas (WAI-ARIA tablist)
  if (hasMultipleBuilds) {
    const onPillKeydown = (ev: KeyboardEvent, idx: number): void => {
      let nextIdx = -1;
      if (ev.key === "ArrowRight") {
        nextIdx = (idx + 1) % props.builds.length;
      } else if (ev.key === "ArrowLeft") {
        nextIdx = (idx - 1 + props.builds.length) % props.builds.length;
      } else if (ev.key === "Home") {
        nextIdx = 0;
      } else if (ev.key === "End") {
        nextIdx = props.builds.length - 1;
      }
      if (nextIdx >= 0) {
        ev.preventDefault();
        props.onSelectBuild(props.builds[nextIdx].build_id);
      }
    };

    stack.appendChild(
      el(
        "div",
        { className: "build-pill-bar", attrs: { role: "tablist", "aria-label": "Tracked builds" } },
        ...props.builds.map((b, idx) => {
          const isSelected = b.build_id === active.build_id;
          const pctLabel =
            b.ram.status !== "ok"
              ? `${fmtPct(b.flash.used_pct)} · R ${fmtPct(b.ram.used_pct)}`
              : fmtPct(b.flash.used_pct);
          return el(
            "button",
            {
              className: "build-pill",
              attrs: {
                id: `wb-build-tab-${idx}`,
                type: "button",
                role: "tab",
                "aria-selected": isSelected ? "true" : "false",
                "aria-controls": "wb-build-panel",
                tabindex: isSelected ? 0 : -1,
                "data-build-id": b.build_id,
                title: `${b.fqbn} — Flash ${fmtPct(b.flash.used_pct)}, RAM ${fmtPct(b.ram.used_pct)}`,
              },
              on: {
                click: () => props.onSelectBuild(b.build_id),
                keydown: (ev) => onPillKeydown(ev, idx),
              },
            },
            el("span", {
              className: "status-dot",
              style: { background: statusDotColor(b.overall_status) },
            }),
            el("span", { className: "build-pill-name", text: fmtShortBuildLabel(b) }),
            el("span", { className: "build-pill-target mono", text: shortBoardTarget(b.fqbn) }),
            el("span", { className: "build-pill-pct mono", text: pctLabel }),
          );
        }),
      ),
    );
  }

  // Hero 2-column Bento row: Flash Storage & Dynamic RAM reactive circular donuts
  const flashDonut = renderDonutCard("flash", "Flash Storage", "Flash", active.flash, classified.flash);
  const ramDonut = renderDonutCard("ram", "Dynamic RAM", "RAM", active.ram, classified.ram);

  // Bottom Bento card: Section Breakdown & Build Details
  const sections = [...(active.sections ?? [])].sort((a, b) => b.size - a.size);
  const largestSection = sections.reduce((max, s) => Math.max(max, s.size), 0);
  const elfSizeText = active.elf_size_bytes ? `ELF ${fmtKB(active.elf_size_bytes)}` : "";
  const measuredText = fmtTime(active.measured_at_utc);

  const sectionCard = el(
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
          el("span", { className: "meta-chip mono", text: active.fqbn, attrs: { title: active.fqbn } }),
          elfSizeText
            ? el("span", {
                className: "meta-chip mono",
                text: elfSizeText,
                attrs: { title: `${fmtBytes(active.elf_size_bytes!)}` },
              })
            : null,
          el("span", { className: "meta-chip mono", text: measuredText, attrs: { title: measuredText } }),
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
              const meta = classified.metaByName.get(s.name);
              const segColor = meta?.color ?? "var(--wb-accent)";
              const fallbackPool =
                active.flash.max_bytes !== active.ram.max_bytes && s.max_size > 0
                  ? s.max_size === active.ram.max_bytes
                    ? "ram"
                    : s.max_size === active.flash.max_bytes
                      ? "flash"
                      : null
                  : null;
              const poolKey = meta?.pool ?? fallbackPool;
              const poolLabel = poolKey === "ram" ? "RAM" : poolKey === "flash" ? "Flash" : "Other";
              const poolBadgeClass =
                poolKey === "ram"
                  ? "badge badge-xs pool-badge pool-badge-ram"
                  : poolKey === "flash"
                    ? "badge badge-xs pool-badge pool-badge-flash"
                    : "badge badge-xs pool-badge";

              const row = el(
                "div",
                { className: "section-row" },
                el(
                  "div",
                  { className: "section-name-col" },
                  el("span", { className: "legend-dot", style: { background: segColor } }),
                  el("span", { className: "mono section-name", text: s.name, attrs: { title: s.name } }),
                  el("span", { className: poolBadgeClass, text: poolLabel }),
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

              if (meta) {
                const controller = meta.pool === "flash" ? flashDonut.controller : ramDonut.controller;
                const bound = controller.bindRow(row, meta.segIdx, s);
                if (bound) {
                  row.classList.add("section-row-interactive");
                }
              }
              return row;
            }),
          ),
        ),
  );

  const buildPanelContent = el(
    "div",
    {
      className: "build-tabpanel",
      attrs: hasMultipleBuilds
        ? {
            id: "wb-build-panel",
            role: "tabpanel",
            "aria-labelledby": `wb-build-tab-${activeIdx}`,
          }
        : undefined,
    },
    el("div", { className: "memory-hero-grid" }, flashDonut.card, ramDonut.card),
    sectionCard,
  );

  stack.appendChild(buildPanelContent);
  return stack;
}
