// Mermaid diagrams in rendered Markdown: each ```mermaid block the server
// left as code is drawn in a sandboxed frame (web/sandbox/mermaid.ts, at an
// opaque origin), so Mermaid's code never runs on this page. This side
// builds the frame, sends it the text when it's ready, and takes nothing
// back but a height. The code stays shown until the diagram is drawn, and
// stays if it can't be.

export const SANDBOX = "/sandbox/mermaid.html";
export const MAX_SOURCE = 50_000;
const MAX_HEIGHT = 5000;

type Reply = { type?: unknown; ready?: unknown; height?: unknown; error?: unknown };

/** The height a frame asked for, if it's one to use. */
export function heightOf(r: Reply): number | undefined {
  if (r?.type !== "hagane-mermaid" || typeof r.height !== "number" || !Number.isFinite(r.height)) return undefined;
  return Math.min(Math.max(Math.round(r.height), 16), MAX_HEIGHT);
}

function dark(): boolean {
  const t = document.documentElement.dataset.theme;
  return t === "dark" || (t !== "light" && window.matchMedia("(prefers-color-scheme: dark)").matches);
}

/** Draws root's Mermaid blocks; the function it returns stops listening. */
export function mountDiagrams(root: HTMLElement): () => void {
  const frames = new Map<Window, { frame: HTMLIFrameElement; pre: HTMLElement; source: string }>();
  for (const code of root.querySelectorAll<HTMLElement>("pre > code.language-mermaid")) {
    const pre = code.parentElement!;
    const source = code.textContent ?? "";
    if (!source.trim() || source.length > MAX_SOURCE) continue;
    const frame = document.createElement("iframe");
    frame.src = SANDBOX;
    frame.setAttribute("sandbox", "allow-scripts");
    frame.title = "Diagram";
    frame.className = "mermaid-frame";
    frame.hidden = true;
    pre.after(frame);
    if (frame.contentWindow) frames.set(frame.contentWindow, { frame, pre, source });
  }
  if (frames.size === 0) return () => {};
  const onMessage = (e: MessageEvent<Reply>) => {
    const f = e.source && frames.get(e.source as Window);
    if (!f || e.data?.type !== "hagane-mermaid") return;
    if (e.data.ready === true) {
      (e.source as Window).postMessage({ type: "hagane-mermaid", source: f.source, dark: dark() }, "*");
      return;
    }
    const h = heightOf(e.data);
    if (h !== undefined) {
      f.frame.style.height = `${h}px`;
      f.frame.hidden = false;
      f.pre.hidden = true;
    } else if (e.data.error !== undefined) {
      f.frame.remove();
      f.pre.hidden = false;
    }
  };
  window.addEventListener("message", onMessage);
  return () => window.removeEventListener("message", onMessage);
}
