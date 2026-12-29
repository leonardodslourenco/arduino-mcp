const SVG_NS = "http://www.w3.org/2000/svg";

const ALLOWED_HTML_ATTRS = new Set([
  "id",
  "class",
  "type",
  "role",
  "aria-label",
  "aria-labelledby",
  "aria-selected",
  "aria-controls",
  "aria-pressed",
  "aria-expanded",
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
  "data-action",
  "scope",
  "colspan",
  "for",
  "name",
  "autocomplete",
  "spellcheck",
]);

const ALLOWED_SVG_ATTRS = new Set([
  "id",
  "width",
  "height",
  "viewBox",
  "fill",
  "stroke",
  "stroke-width",
  "stroke-opacity",
  "stroke-linecap",
  "stroke-linejoin",
  "stroke-dasharray",
  "stroke-dashoffset",
  "aria-hidden",
  "aria-label",
  "role",
  "tabindex",
  "d",
  "cx",
  "cy",
  "r",
  "x",
  "y",
  "rx",
  "ry",
  "x1",
  "y1",
  "x2",
  "y2",
  "gradientUnits",
  "offset",
  "stop-color",
  "mask",
  "maskUnits",
  "transform",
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

const SVG_PAINT_ATTRS = new Set(["fill", "stroke", "mask"]);
const URL_FUNC_RE = /url\s*\(/i;
const LOCAL_URL_ONLY_RE = /^\s*url\(\s*#[^)\s"']+\s*\)\s*$/i;

/**
 * Ensures SVG paint/mask attributes never reference external url(...) targets.
 */
export function isSafeSvgPaintAttr(attr: string, value: string): boolean {
  if (!SVG_PAINT_ATTRS.has(attr)) return true;
  if (!URL_FUNC_RE.test(value)) return true;
  return LOCAL_URL_ONLY_RE.test(value);
}

export function svgEl(
  tag:
    | "svg"
    | "defs"
    | "linearGradient"
    | "stop"
    | "mask"
    | "g"
    | "path"
    | "circle"
    | "rect",
  attrs: Record<string, string | number>,
  ...children: SVGElement[]
): SVGElement {
  const node = document.createElementNS(SVG_NS, tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (!ALLOWED_SVG_ATTRS.has(k)) continue;
    const strVal = String(v);
    if (!isSafeSvgPaintAttr(k, strVal)) continue;
    node.setAttribute(k, strVal);
  }
  for (const child of children) {
    node.appendChild(child);
  }
  return node;
}

export function iconArduinoLogo(): SVGElement {
  return svgEl(
    "svg",
    {
      width: 30,
      height: 30,
      viewBox: "0 0 128 128",
      role: "img",
      "aria-label": "arduino-mcp logo",
    },
    svgEl(
      "defs",
      {},
      svgEl(
        "linearGradient",
        { id: "wb-logo-bg", x1: 0, y1: 0, x2: 128, y2: 128, gradientUnits: "userSpaceOnUse" },
        svgEl("stop", { offset: "0%", "stop-color": "#FFFFFF" }),
        svgEl("stop", { offset: "100%", "stop-color": "#F1F5F9" }),
      ),
      svgEl(
        "linearGradient",
        { id: "wb-logo-ribbon", x1: 20, y1: 42, x2: 108, y2: 86, gradientUnits: "userSpaceOnUse" },
        svgEl("stop", { offset: "0%", "stop-color": "#007C84" }),
        svgEl("stop", { offset: "100%", "stop-color": "#00A5AD" }),
      ),
      svgEl(
        "mask",
        { id: "wb-logo-cut", maskUnits: "userSpaceOnUse", x: 0, y: 0, width: 128, height: 128 },
        svgEl("rect", { width: 128, height: 128, fill: "white" }),
        svgEl("path", {
          d: "M 53 73 C 56 70, 59 67, 62 64 C 65 61, 68 58, 71 55",
          fill: "none",
          stroke: "black",
          "stroke-width": 19,
          "stroke-linecap": "butt",
        }),
      ),
    ),
    svgEl("rect", {
      x: 6,
      y: 6,
      width: 116,
      height: 116,
      rx: 28,
      class: "wb-logo-plate",
      fill: "url(#wb-logo-bg)",
    }),
    svgEl("rect", {
      x: 6.75,
      y: 6.75,
      width: 114.5,
      height: 114.5,
      rx: 27.25,
      class: "wb-logo-border",
      fill: "none",
      stroke: "#CBD5E1",
      "stroke-opacity": 0.7,
      "stroke-width": 1.5,
    }),
    svgEl("path", {
      d: "M 108 64 C 108 77, 100 86, 87 86 C 77 86, 71 73, 62 64 C 54 56, 50 42, 41 42 C 33 42, 29 48, 26 56 L 22.25 66 C 18.5 76, 25 86, 37 86",
      fill: "none",
      stroke: "url(#wb-logo-ribbon)",
      "stroke-width": 11.5,
      "stroke-linecap": "round",
      "stroke-linejoin": "round",
      mask: "url(#wb-logo-cut)",
    }),
    svgEl("path", {
      d: "M 37 86 C 48 86, 54 72, 62 64 C 71 55, 77 42, 87 42 C 100 42, 108 51, 108 64",
      fill: "none",
      stroke: "url(#wb-logo-ribbon)",
      "stroke-width": 11.5,
      "stroke-linecap": "round",
      "stroke-linejoin": "round",
    }),
  );
}

export function iconSun(): SVGElement {
  return svgEl(
    "svg",
    {
      width: 14,
      height: 14,
      viewBox: "0 0 16 16",
      fill: "none",
      stroke: "currentColor",
      "stroke-width": 1.5,
      "stroke-linecap": "round",
      "stroke-linejoin": "round",
      "aria-hidden": "true",
    },
    svgEl("circle", { cx: 8, cy: 8, r: 3 }),
    svgEl("path", {
      d: "M8 1.5v1.6M8 12.9v1.6M1.5 8h1.6M12.9 8h1.6M3.4 3.4l1.15 1.15M11.45 11.45l1.15 1.15M12.6 3.4l-1.15 1.15M4.55 11.45L3.4 12.6",
    }),
  );
}

export function iconMoon(): SVGElement {
  return svgEl(
    "svg",
    {
      width: 14,
      height: 14,
      viewBox: "0 0 16 16",
      fill: "none",
      stroke: "currentColor",
      "stroke-width": 1.5,
      "stroke-linecap": "round",
      "stroke-linejoin": "round",
      "aria-hidden": "true",
    },
    svgEl("path", {
      d: "M13.2 10.1A5.5 5.5 0 0 1 5.9 2.8a5.5 5.5 0 1 0 7.3 7.3Z",
    }),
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

export function iconClose(): SVGElement {
  return svgEl(
    "svg",
    {
      width: 12,
      height: 12,
      viewBox: "0 0 16 16",
      fill: "none",
      stroke: "currentColor",
      "stroke-width": 1.6,
      "stroke-linecap": "round",
      "aria-hidden": "true",
    },
    svgEl("path", { d: "M4.5 4.5l7 7M11.5 4.5l-7 7" }),
  );
}

export function fmtBytes(bytes: number): string {
  if (!Number.isFinite(bytes)) return "—";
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
