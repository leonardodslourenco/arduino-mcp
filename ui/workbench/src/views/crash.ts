import { el, iconExternalLink } from "../dom.ts";
import {
  buildCrashFixPrompt,
  isSafeWorkspaceFileURI,
  type CrashDecodeOutput,
  type WorkbenchBuildSummary,
  type WorkspaceFrameRef,
} from "../schemas.ts";

export interface CrashViewProps {
  crash?: CrashDecodeOutput;
  activeBuild?: WorkbenchBuildSummary;
  canCallServerTools: boolean;
  canSendMessage: boolean;
  onAskAgent: (prompt: string) => void;
  onOpenFile: (frame: WorkspaceFrameRef) => void;
  onLoadDemo: () => void;
}

function pathBasename(rawPath: string): string {
  const normalized = rawPath.replaceAll("\\", "/");
  const idx = normalized.lastIndexOf("/");
  return idx >= 0 ? normalized.slice(idx + 1) || rawPath : rawPath;
}

function freshnessPill(freshness: string | undefined): HTMLElement | null {
  if (!freshness) return null;
  const cls =
    freshness === "fresh"
      ? "badge badge-ok"
      : freshness.startsWith("stale")
        ? "badge badge-critical"
        : "badge badge-warn";
  const label = freshness.replaceAll("_", " ");
  return el("span", { className: cls, text: label.charAt(0).toUpperCase() + label.slice(1) });
}

function formatCrashTypeLabel(rawType: string): string {
  return rawType
    .replaceAll("_", " ")
    .replace(/\b\w/g, (ch) => ch.toUpperCase());
}

export function renderCrashView(props: CrashViewProps): HTMLElement {
  const { crash } = props;
  if (!crash) {
    return el(
      "div",
      { className: "empty-state" },
      el("p", { className: "empty-title", text: "No crash dump cached yet" }),
      el("p", {
        className: "empty-desc",
        text: "Run crash_decode against a serial buffer or raw panic log to inspect symbolicated stack frames and registers.",
      }),
      el("button", {
        className: "btn btn-primary",
        text: "Load Demo Data",
        attrs: { type: "button", disabled: !props.canCallServerTools },
        on: { click: props.onLoadDemo },
      }),
    );
  }

  const stack = el("div", { className: "view-stack" });
  const wsFrameByIdx = new Map<number, WorkspaceFrameRef>();
  for (const wf of crash.workspace_frames ?? []) {
    if (isSafeWorkspaceFileURI(wf.file_uri)) {
      wsFrameByIdx.set(wf.frame_index, wf);
    }
  }

  const faultLabel =
    crash.crash.registers?.EXCVADDR || crash.crash.arch.toLowerCase().includes("xtensa")
      ? "EXCVADDR"
      : "Fault";
  const starvingTasks = (crash.crash.starving_tasks ?? []).filter((t) => t.trim().length > 0);
  const elfBase = crash.elf_path ? pathBasename(crash.elf_path) : "";
  const shortSha = crash.elf_sha256 ? crash.elf_sha256.slice(0, 8) : "";

  // Crash Hero Bento Card with 3px semantic crimson left accent edge
  stack.appendChild(
    el(
      "section",
      { className: "panel crash-hero" },
      el(
        "div",
        { className: "crash-hero-top" },
        el(
          "div",
          { className: "crash-hero-head-left" },
          el("h2", {
            className: "crash-hero-title",
            text:
              crash.crash.exception_reason ||
              formatCrashTypeLabel(crash.crash.type) ||
              "Embedded runtime crash",
          }),
          el(
            "div",
            { className: "crash-badges" },
            el("span", { className: "badge badge-critical", text: formatCrashTypeLabel(crash.crash.type) }),
            el("span", { className: "badge mono", text: crash.crash.chip_hint || crash.crash.arch }),
            crash.symbolicated
              ? el("span", { className: "badge badge-ok", text: "Symbolicated" })
              : el("span", { className: "badge badge-warn", text: "Parse-only" }),
            freshnessPill(crash.freshness),
            crash.crash.total_crash_blocks && crash.crash.total_crash_blocks > 1
              ? el("span", {
                  className: "badge badge-warn mono",
                  text: `${crash.crash.total_crash_blocks} crash blocks`,
                })
              : null,
          ),
        ),
        props.canSendMessage
          ? el("button", {
              className: "btn btn-primary",
              text: "Ask Agent to Fix",
              attrs: { type: "button" },
              on: { click: () => props.onAskAgent(buildCrashFixPrompt(crash, props.activeBuild)) },
            })
          : null,
      ),
      crash.crash.exception_detail
        ? el("p", { className: "crash-detail", text: crash.crash.exception_detail })
        : null,
      starvingTasks.length > 0
        ? el(
            "div",
            { className: "starving-tasks-row" },
            el("span", { className: "meta-key", text: "Starving tasks" }),
            el(
              "div",
              { className: "starving-tasks-list" },
              ...starvingTasks.map((task) =>
                el("span", { className: "badge badge-critical mono", text: task }),
              ),
            ),
          )
        : null,
      el(
        "div",
        { className: "meta-row" },
        crash.crash.core_id !== undefined
          ? el("span", { className: "meta-pair" }, el("span", { className: "meta-key", text: "Core" }), el("span", { className: "mono", text: String(crash.crash.core_id) }))
          : null,
        crash.crash.pc
          ? el("span", { className: "meta-pair" }, el("span", { className: "meta-key", text: "PC" }), el("span", { className: "mono", text: crash.crash.pc }))
          : null,
        crash.crash.fault_addr
          ? el("span", { className: "meta-pair" }, el("span", { className: "meta-key", text: faultLabel }), el("span", { className: "mono", text: crash.crash.fault_addr }))
          : null,
        el("span", { className: "meta-pair" }, el("span", { className: "meta-key", text: "Source" }), el("span", { className: "mono", text: crash.source })),
        elfBase
          ? el(
              "span",
              { className: "meta-pair", attrs: { title: crash.elf_path } },
              el("span", { className: "meta-key", text: "ELF" }),
              el("span", { className: "mono meta-chip-inline", text: elfBase }),
            )
          : null,
        shortSha
          ? el(
              "span",
              { className: "meta-pair", attrs: { title: `SHA-256: ${crash.elf_sha256}` } },
              el("span", { className: "meta-key", text: "SHA" }),
              el("span", { className: "mono", text: shortSha }),
            )
          : null,
        crash.toolchain_version
          ? el(
              "span",
              {
                className: "meta-pair",
                attrs: crash.toolchain_source ? { title: crash.toolchain_source } : undefined,
              },
              el("span", { className: "meta-key", text: "Toolchain" }),
              el("span", { className: "mono", text: crash.toolchain_version }),
            )
          : null,
      ),
      crash.hint ? el("div", { className: "crash-hint-strip", text: crash.hint }) : null,
    ),
  );

  if (crash.crash.corrupted_backtrace === true) {
    stack.appendChild(
      el(
        "section",
        { className: "warning-strip", attrs: { role: "status" } },
        el("strong", { text: "Corrupted Backtrace" }),
        el("p", {
          className: "warning-copy",
          text: "The captured stack trace appears corrupted or truncated. Verify stack integrity, exception context, and ELF match before trusting frame ordering.",
        }),
      ),
    );
  }

  // Build call stack card (or Raw Backtrace Addresses fallback when parse-only)
  const frames = crash.frames ?? [];
  const rawAddresses = (crash.crash.addresses ?? []).filter((a) => a.trim().length > 0);
  const callStackCard =
    frames.length > 0
      ? el(
          "section",
          { className: "panel" },
          el(
            "div",
            { className: "panel-header" },
            el("h2", { className: "panel-title", text: "Call Stack" }),
            el("span", { className: "panel-meta mono", text: `${frames.length} frame${frames.length === 1 ? "" : "s"}` }),
          ),
          el(
            "div",
            { className: "frame-list" },
            ...frames.map((f) => {
              const wsRef = wsFrameByIdx.get(f.index);
              const isFault = f.index === 0;
              const locLabel = f.file && f.file !== "??" ? `${f.file}:${f.line}` : "unresolved symbol";
              return el(
                "div",
                { className: `frame-row${isFault ? " frame-row-fault" : ""}` },
                el(
                  "span",
                  { className: "frame-idx mono" },
                  isFault ? el("span", { className: "frame-fault-dot", attrs: { "aria-hidden": "true" } }) : null,
                  `#${f.index}`,
                ),
                el(
                  "div",
                  { className: "frame-main" },
                  el(
                    "div",
                    { className: "frame-top" },
                    el(
                      "div",
                      { className: "frame-fn-wrap" },
                      el("span", { className: "frame-fn mono", text: f.function || "??" }),
                      f.inlined === true
                        ? el("span", { className: "badge badge-accent badge-xs", text: "inlined" })
                        : null,
                    ),
                    el("span", { className: "frame-addr mono", text: f.address }),
                  ),
                  wsRef
                    ? (() => {
                        const slashIdx = Math.max(
                          wsRef.file.lastIndexOf("/"),
                          wsRef.file.lastIndexOf("\\"),
                        );
                        const dir = slashIdx >= 0 ? wsRef.file.slice(0, slashIdx + 1) : "";
                        const base = slashIdx >= 0 ? wsRef.file.slice(slashIdx + 1) : wsRef.file;
                        return el(
                          "button",
                          {
                            className: "frame-link",
                            attrs: {
                              type: "button",
                              title: `Open ${wsRef.file}:${wsRef.line} in editor`,
                            },
                            on: { click: () => props.onOpenFile(wsRef) },
                          },
                          el(
                            "span",
                            { className: "frame-link-text" },
                            dir ? el("span", { text: dir }) : null,
                            el("span", {
                              className: "frame-file-base",
                              text: `${base}:${wsRef.line}`,
                            }),
                          ),
                          iconExternalLink(),
                        );
                      })()
                    : el("span", { className: "frame-loc mono", text: locLabel }),
                ),
              );
            }),
          ),
        )
      : rawAddresses.length > 0
        ? el(
            "section",
            { className: "panel" },
            el(
              "div",
              { className: "panel-header" },
              el("h2", { className: "panel-title", text: "Raw Backtrace Addresses" }),
              el("span", {
                className: "panel-meta mono",
                text: crash.crash.address_source
                  ? `${crash.crash.address_source} · ${rawAddresses.length}`
                  : `${rawAddresses.length} addr`,
              }),
            ),
            el(
              "div",
              { className: "panel-body" },
              el(
                "div",
                { className: "raw-addr-grid" },
                ...rawAddresses.map((addr, idx) =>
                  el(
                    "div",
                    { className: "reg-cell raw-addr-cell mono" },
                    el("span", { className: "reg-name", text: `#${idx}` }),
                    el("span", { className: "reg-val", text: addr }),
                  ),
                ),
              ),
            ),
          )
        : null;

  // Build side column cards (CPU Registers + Raw Panic Excerpt)
  const sideCards: HTMLElement[] = [];
  const regEntries = Object.entries(crash.crash.registers ?? {});
  if (regEntries.length > 0) {
    sideCards.push(
      el(
        "section",
        { className: "panel" },
        el(
          "div",
          { className: "panel-header" },
          el("h2", { className: "panel-title", text: "CPU Registers" }),
          el("span", { className: "panel-meta mono", text: String(regEntries.length) }),
        ),
        el(
          "div",
          { className: "panel-body" },
          el(
            "div",
            { className: "reg-grid" },
            ...regEntries.map(([name, val]) => {
              const upper = name.toUpperCase();
              const isHighlighted = upper === "PC" || upper === "EXCVADDR";
              return el(
                "div",
                { className: `reg-cell mono${isHighlighted ? " reg-cell-highlight" : ""}` },
                el("span", { className: "reg-name", text: name }),
                el("span", { className: "reg-val", text: val }),
              );
            }),
          ),
        ),
      ),
    );
  }

  if (crash.crash.raw_excerpt) {
    const raw = crash.crash.raw_excerpt;
    const isLong = raw.length > 260 || raw.split("\n").length > 4;
    const preEl = el("pre", {
      className: `raw-pre mono${isLong ? " is-collapsible" : ""}`,
      text: raw,
    });
    let toggleBtn: HTMLButtonElement | null = null;
    if (isLong) {
      toggleBtn = el("button", {
        className: "btn btn-ghost",
        text: "Expand",
        attrs: { type: "button", "aria-expanded": "false" },
        on: {
          click: () => {
            const expanded = preEl.classList.toggle("is-expanded");
            toggleBtn!.textContent = expanded ? "Collapse" : "Expand";
            toggleBtn!.setAttribute("aria-expanded", expanded ? "true" : "false");
          },
        },
      });
    }
    sideCards.push(
      el(
        "section",
        { className: "panel" },
        el(
          "div",
          { className: "panel-header" },
          el("h2", { className: "panel-title", text: "Raw Panic Excerpt" }),
          toggleBtn,
        ),
        el("div", { className: "panel-body-pre" }, preEl),
      ),
    );
  }

  if (callStackCard && sideCards.length > 0) {
    stack.appendChild(
      el(
        "div",
        { className: "debugger-split" },
        callStackCard,
        el("div", { className: "debugger-side" }, ...sideCards),
      ),
    );
  } else if (callStackCard) {
    stack.appendChild(callStackCard);
  } else if (sideCards.length > 0) {
    stack.appendChild(el("div", { className: "debugger-side" }, ...sideCards));
  }

  return stack;
}
