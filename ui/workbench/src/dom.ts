const SVG_NS = "http://www.w3.org/2000/svg";

const ALLOWED_HTML_ATTRS = new Set([
  "id",
  "class",
  "type",
  "role",
  "aria-label",
  "aria-selected",
  "aria-controls",
  "aria-live",
  "aria-hidden",
  "tabindex",
  "title",
  "placeholder",
  "value",
  "disabled",
  "selected",
  "data-theme",
  "data-status",
  "data-tab",
  "data-build-id",
  "scope",
  "colspan",
  "for",
  "name",
  "autocomplete",
  "spellcheck",
]);

const ALLOWED_SVG_ATTRS = new Set([
  "width",
  "height",
  "viewBox",
  "fill",
  "stroke",
  "stroke-width",
  "stroke-linecap",
  "stroke-linejoin",
  "aria-hidden",
  "d",
  "cx",
  "cy",
  "r",
  "x",
  "y",
  "rx",
  "ry",
  "class",
]);

export type Child = Node | string | number | null | undefined | false;

export interface ElOptions {
  className?: string;
  text?: string;
  attrs?: Record<string, string | number | boolean | undefined>;
  on?: Partial<{
    [K in keyof HTMLElementEventMap]: (ev: HTMLElementEventMap[K]) => void;
  }>;
  style?: Partial<CSSStyleDeclaration>;
}

export function el<K extends keyof HTMLElementTagNameMap>(
  tag: K,
  opts?: ElOptions,
  ...children: Child[]
): HTMLElementTagNameMap[K] {
  const node = document.createElement(tag);
  if (opts?.className) {
    node.className = opts.className;
  }
  if (opts?.text !== undefined) {
    node.textContent = opts.text;
  }
  if (opts?.attrs) {
    for (const [k, v] of Object.entries(opts.attrs)) {
      if (v === undefined || v === false) continue;
      if (!ALLOWED_HTML_ATTRS.has(k)) {
        continue;
      }
      if (v === true) {
        if (k === "disabled" || k === "selected") {
          node.setAttribute(k, "");
        } else {
          node.setAttribute(k, "true");
        }
      } else {
        node.setAttribute(k, String(v));
      }
    }
  }
  if (opts?.style) {
    Object.assign(node.style, opts.style);
  }
  if (opts?.on) {
    for (const [event, handler] of Object.entries(opts.on)) {
      if (handler) {
        node.addEventListener(event, handler as EventListener);
      }
    }
  }
  appendChildren(node, children);
  return node;
}

export function appendChildren(parent: Node, children: Child[]): void {
  for (const child of children) {
    if (child === null || child === undefined || child === false) continue;
    if (typeof child === "string" || typeof child === "number") {
      parent.appendChild(document.createTextNode(String(child)));
    } else {
      parent.appendChild(child);
    }
  }
}

export function clear(node: Element): void {
  node.replaceChildren();
}

export function svgEl(
  tag: "svg" | "path" | "circle" | "rect",
  attrs: Record<string, string | number>,
  ...children: SVGElement[]
): SVGElement {
  const node = document.createElementNS(SVG_NS, tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (!ALLOWED_SVG_ATTRS.has(k)) continue;
    node.setAttribute(k, String(v));
  }
  for (const child of children) {
    node.appendChild(child);
  }
  return node;
}

export function iconChip(): SVGElement {
  return svgEl(
    "svg",
    {
      width: 16,
      height: 16,
      viewBox: "0 0 16 16",
      fill: "none",
      stroke: "currentColor",
      "stroke-width": 1.4,
      "stroke-linecap": "round",
      "stroke-linejoin": "round",
      "aria-hidden": "true",
    },
    svgEl("rect", { x: 4, y: 4, width: 8, height: 8, rx: 1.5 }),
    svgEl("path", { d: "M6.5 1.5v2.5M9.5 1.5v2.5M6.5 12v2.5M9.5 12v2.5M1.5 6.5H4M1.5 9.5H4M12 6.5h2.5M12 9.5h2.5" }),
  );
}

export function iconRefresh(): SVGElement {
  return svgEl(
    "svg",
    {
      width: 13,
      height: 13,
      viewBox: "0 0 16 16",
      fill: "none",
      stroke: "currentColor",
      "stroke-width": 1.5,
      "stroke-linecap": "round",
      "stroke-linejoin": "round",
      "aria-hidden": "true",
    },
    svgEl("path", { d: "M13.5 8a5.5 5.5 0 1 1-1.6-3.9L13.5 5.5" }),
    svgEl("path", { d: "M13.5 2v3.5H10" }),
  );
}

export function iconExternalLink(): SVGElement {
  return svgEl(
    "svg",
    {
      width: 11,
      height: 11,
      viewBox: "0 0 16 16",
      fill: "none",
      stroke: "currentColor",
      "stroke-width": 1.5,
      "stroke-linecap": "round",
      "stroke-linejoin": "round",
      "aria-hidden": "true",
    },
    svgEl("path", { d: "M6.5 3.5H3.5v9h9v-3" }),
    svgEl("path", { d: "M9.5 3.5h3v3M7.5 8.5l5-5" }),
  );
}

export function iconSearch(): SVGElement {
  return svgEl(
    "svg",
    {
      width: 13,
      height: 13,
      viewBox: "0 0 16 16",
      fill: "none",
      stroke: "currentColor",
      "stroke-width": 1.5,
      "stroke-linecap": "round",
      "stroke-linejoin": "round",
      "aria-hidden": "true",
    },
    svgEl("circle", { cx: 7, cy: 7, r: 4.5 }),
    svgEl("path", { d: "M10.5 10.5 14 14" }),
  );
}

export function fmtBytes(bytes: number): string {
  if (!Number.isFinite(bytes)) return "—";
  const abs = Math.abs(bytes);
  if (abs < 1024) {
    return `${Math.round(bytes).toLocaleString("en-US")} B`;
  }
  return `${Math.round(bytes).toLocaleString("en-US")} B`;
}

export function fmtKB(bytes: number): string {
  if (!Number.isFinite(bytes)) return "—";
  if (Math.abs(bytes) < 1024) return `${bytes} B`;
  if (Math.abs(bytes) < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KiB`;
  return `${(bytes / (1024 * 1024)).toFixed(2)} MiB`;
}

export function fmtDeltaBytes(delta: number | undefined): string {
  if (delta === undefined || !Number.isFinite(delta)) return "";
  const sign = delta > 0 ? "+" : delta < 0 ? "" : "±";
  return `${sign}${Math.round(delta).toLocaleString("en-US")} B`;
}

export function fmtPct(pct: number): string {
  if (!Number.isFinite(pct)) return "—";
  return `${pct.toFixed(1)}%`;
}

export function fmtTime(iso: string | undefined): string {
  if (!iso) return "—";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toISOString().replace("T", " ").slice(0, 19) + " UTC";
}

export function fmtShortBuildLabel(build: { sketch_rel_path?: string; build_id: string }): string {
  if (build.sketch_rel_path && build.sketch_rel_path.trim().length > 0) {
    const parts = build.sketch_rel_path.replaceAll("\\", "/").split("/");
    return parts[parts.length - 1] || build.build_id;
  }
  return build.build_id;
}
