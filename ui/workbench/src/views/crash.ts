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
  canSendMessage: boolean;
  onAskAgent: (prompt: string) => void;
  onOpenFile: (frame: WorkspaceFrameRef) => void;
  onLoadDemo: () => void;
}

function freshnessBadge(freshness: string | undefined): HTMLElement | null {
  if (!freshness) return null;
  const cls =
    freshness === "fresh"
      ? "badge badge-ok"
      : freshness.startsWith("stale")
        ? "badge badge-critical"
        : "badge badge-warn";
  return el("span", { className: cls, text: freshness.replaceAll("_", " ") });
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
        attrs: { type: "button" },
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

  // Summary card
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
          el("span", { className: "badge badge-critical", text: crash.crash.type.replaceAll("_", " ") }),
          el("span", { className: "badge mono", text: crash.crash.chip_hint || crash.crash.arch }),
          crash.symbolicated
            ? el("span", { className: "badge badge-ok", text: "symbolicated" })
            : el("span", { className: "badge badge-warn", text: "parse-only" }),
          freshnessBadge(crash.freshness),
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
      el(
        "div",
        { className: "panel-body" },
        el("p", {
          className: "crash-reason",
          text:
            crash.crash.exception_reason ||
            crash.crash.type.replaceAll("_", " ") ||
            "Embedded runtime crash",
        }),
        crash.crash.exception_detail
          ? el("p", { className: "crash-detail", text: crash.crash.exception_detail })
          : null,
        el(
          "div",
          { className: "meta-row", style: { marginTop: "8px" } },
          el("span", { className: "meta-pair" }, el("span", { className: "meta-key", text: "Source:" }), el("span", { className: "mono", text: crash.source })),
          crash.crash.core_id !== undefined
            ? el("span", { className: "meta-pair" }, el("span", { className: "meta-key", text: "Core:" }), el("span", { className: "mono", text: String(crash.crash.core_id) }))
            : null,
          crash.crash.pc
            ? el("span", { className: "meta-pair" }, el("span", { className: "meta-key", text: "PC:" }), el("span", { className: "mono", text: crash.crash.pc }))
            : null,
          crash.crash.fault_addr
            ? el("span", { className: "meta-pair" }, el("span", { className: "meta-key", text: "Fault:" }), el("span", { className: "mono", text: crash.crash.fault_addr }))
            : null,
        ),
      ),
      crash.hint ? el("div", { className: "hint-box", text: crash.hint }) : null,
    ),
  );

  // Registers grid
  const regEntries = Object.entries(crash.crash.registers ?? {});
  if (regEntries.length > 0) {
    stack.appendChild(
      el(
        "section",
        { className: "panel" },
        el(
          "div",
          { className: "panel-header" },
          el("h2", { className: "panel-title", text: "Registers" }),
          el("span", { className: "badge mono", text: String(regEntries.length) }),
        ),
        el(
          "div",
          { className: "panel-body" },
          el(
            "div",
            { className: "reg-grid" },
            ...regEntries.map(([name, val]) =>
              el(
                "div",
                { className: "reg-cell mono" },
                el("span", { className: "reg-name", text: name }),
                el("span", { className: "reg-val", text: val }),
              ),
            ),
          ),
        ),
      ),
    );
  }

  // Stack frames
  const frames = crash.frames ?? [];
  if (frames.length > 0) {
    stack.appendChild(
      el(
        "section",
        { className: "panel" },
        el(
          "div",
          { className: "panel-header" },
          el("h2", { className: "panel-title", text: "Backtrace" }),
          el("span", { className: "badge mono", text: `${frames.length} frame(s)` }),
        ),
        el(
          "div",
          { className: "panel-body-tight" },
          el(
            "div",
            { className: "frame-list" },
            ...frames.map((f) => {
              const wsRef = wsFrameByIdx.get(f.index);
              const locLabel = f.file && f.file !== "??" ? `${f.file}:${f.line}` : "unresolved symbol";
              return el(
                "div",
                { className: "frame-row" },
                el("span", { className: "frame-idx mono", text: `#${f.index}` }),
                el(
                  "div",
                  { className: "frame-main" },
                  el(
                    "div",
                    { className: "frame-top" },
                    el("span", { className: "frame-fn mono", text: f.function || "??" }),
                    el("span", { className: "frame-addr mono", text: f.address }),
                  ),
                  wsRef
                    ? el(
                        "button",
                        {
                          className: "frame-link",
                          attrs: {
                            type: "button",
                            title: `Open ${wsRef.file}:${wsRef.line} in editor`,
                          },
                          on: { click: () => props.onOpenFile(wsRef) },
                        },
                        `${wsRef.file}:${wsRef.line}`,
                        iconExternalLink(),
                      )
                    : el("span", { className: "frame-loc mono", text: locLabel }),
                ),
              );
            }),
          ),
        ),
      ),
    );
  }

  // Raw excerpt (bounded, strictly rendered via textContent)
  if (crash.crash.raw_excerpt) {
    stack.appendChild(
      el(
        "section",
        { className: "panel" },
        el("div", { className: "panel-header" }, el("h2", { className: "panel-title", text: "Raw Excerpt" })),
        el("pre", { className: "raw-pre mono", text: crash.crash.raw_excerpt }),
      ),
    );
  }

  return stack;
}
