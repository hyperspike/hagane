// Moving items between lanes and within one, by pointer or by keyboard,
// with no library: the browser's own drag and drop for a pointer, and for
// a keyboard, Space or Enter to pick an item up, the arrow keys to move
// it, Space or Enter to drop it and Escape to put it back. Either way the
// drop is one write: the lane's value and the place in the view's order
// together (projects.ts says where).
import { nextTick, onScopeDispose, reactive } from "vue";
import type { ProjectItem } from "@/api/types";
import type { Lanes } from "./lanes";
import { indexAt, itemTitle, placed, step, type Spot } from "./projects";

export interface MoverOptions {
  lanes: Lanes;
  across: "horizontal" | "vertical";
  /** Whether the order may change; when not, only a move to another lane is made. */
  reorder: () => boolean;
  /** Writes the move; throws when refused. */
  commit: (it: ProjectItem, from: number, to: number, index: number) => Promise<void>;
  /** Says something to screen readers. */
  say: (msg: string) => void;
  /** Why lane to refuses the item from another lane (a hard limit it is at), or undefined when it takes it. */
  refuses?: (it: ProjectItem, to: number) => string | undefined;
}

export interface Mover {
  held: { item: ProjectItem; from: Spot } | null;
  spot: Spot | null;
  /** By keys (true) or by a pointer. */
  keys: boolean;
  shown: (lane: number) => ProjectItem[];
  isHeld: (it: ProjectItem) => boolean;
  key: (e: KeyboardEvent, it: ProjectItem, lane: number) => void;
  dragStart: (e: DragEvent, it: ProjectItem, lane: number) => void;
  dragOver: (e: DragEvent, lane: number) => void;
  drop: (e: DragEvent) => void;
  dragEnd: () => void;
}

// The held item's handle, found again after it is drawn in its new place:
// an element moved in the page loses the focus.
function refocus(id: string) {
  void nextTick(() => document.querySelector<HTMLElement>(`[data-grab="${id}"]`)?.focus());
}

export function useMover(o: MoverOptions): Mover {
  const laneName = (k: number) => o.lanes.lanes[k]?.name || "the list";
  const without = (k: number) => (o.lanes.lanes[k]?.items ?? []).filter((x) => x.id !== m.held?.item.id);
  const sizes = () => o.lanes.lanes.map((_, k) => without(k).length);

  // A lane other than its own that refuses the held item, and why.
  const refused = (to: number) => (m.held && to !== m.held.from.lane ? o.refuses?.(m.held.item, to) : undefined);

  // Without reordering, an item stays where it was in its own lane.
  function allowed(s: Spot): Spot {
    if (!m.held || o.reorder() || s.lane !== m.held.from.lane) return s;
    return m.held.from;
  }

  async function finish() {
    const h = m.held;
    const s = m.spot;
    m.held = null;
    m.spot = null;
    if (!h || !s) return;
    if (s.lane === h.from.lane && s.index === h.from.index) {
      o.say(`${itemTitle(h.item)} is back where it was.`);
      return;
    }
    const no = s.lane !== h.from.lane ? o.refuses?.(h.item, s.lane) : undefined;
    if (no) {
      if (m.keys) refocus(h.item.id);
      o.say(`${no} ${itemTitle(h.item)} is back where it was.`);
      return;
    }
    o.lanes.move(h.item, h.from.lane, s.lane, s.index);
    if (m.keys) refocus(h.item.id);
    try {
      await o.commit(h.item, h.from.lane, s.lane, s.index);
      o.say(`Moved ${itemTitle(h.item)} to ${laneName(s.lane)}, position ${s.index + 1}.`);
    } catch {
      // commit has said why; the lanes are read again as they are.
      void o.lanes.reload();
    }
  }

  const m: Mover = reactive({
    held: null,
    spot: null,
    keys: false,
    shown(k: number) {
      if (!m.held || !m.spot) return o.lanes.lanes[k]?.items ?? [];
      const rest = without(k);
      return m.spot.lane === k ? placed(rest, m.held.item, m.spot.index) : rest;
    },
    isHeld: (it: ProjectItem) => m.held?.item.id === it.id,
    key(e: KeyboardEvent, it: ProjectItem, lane: number) {
      if (!m.held || !m.keys) {
        if (e.key !== " " && e.key !== "Enter") return;
        e.preventDefault();
        const index = o.lanes.lanes[lane]?.items.findIndex((x) => x.id === it.id) ?? -1;
        if (index < 0) return;
        m.keys = true;
        m.held = { item: it, from: { lane, index } };
        m.spot = { lane, index };
        o.say(`Picked up ${itemTitle(it)}. Move it with the arrow keys, drop it with Space or Enter, or put it back with Escape.`);
        return;
      }
      if (!m.held || !m.spot) return;
      if (e.key === "Escape") {
        e.preventDefault();
        o.say(`${itemTitle(m.held.item)} is back where it was.`);
        m.held = null;
        m.spot = null;
        return;
      }
      if (e.key === " " || e.key === "Enter") {
        e.preventDefault();
        void finish();
        return;
      }
      if (e.key === "Tab") {
        // Leaving the item drops nothing: it goes back.
        m.held = null;
        m.spot = null;
        return;
      }
      const next = allowed(step(m.spot, e.key, sizes(), o.across));
      if (next.lane === m.spot.lane && next.index === m.spot.index) {
        if (e.key.startsWith("Arrow")) e.preventDefault();
        return;
      }
      e.preventDefault();
      m.spot = next;
      refocus(m.held.item.id);
      // A full lane is passed through, and said to be full: a drop there is refused.
      const no = refused(next.lane);
      o.say(no ? `${laneName(next.lane)}. ${no}` : `${laneName(next.lane)}, position ${next.index + 1} of ${sizes()[next.lane]! + 1}.`);
    },
    dragStart(e: DragEvent, it: ProjectItem, lane: number) {
      const index = o.lanes.lanes[lane]?.items.findIndex((x) => x.id === it.id) ?? -1;
      if (index < 0) return;
      m.keys = false;
      m.held = { item: it, from: { lane, index } };
      m.spot = { lane, index };
      if (e.dataTransfer) {
        // A handle is what is dragged; the picture is its whole row or card.
        const whole = (e.target as HTMLElement | null)?.closest<HTMLElement>("[data-item]");
        if (whole && whole !== e.target) e.dataTransfer.setDragImage(whole, 16, 16);
        e.dataTransfer.effectAllowed = "move";
        e.dataTransfer.setData("text/plain", itemTitle(it));
      }
    },
    dragOver(e: DragEvent, lane: number) {
      if (!m.held || m.keys) return;
      if (refused(lane)) {
        // Not a drop target: the browser shows no drop, and the item stays home.
        if (e.dataTransfer) e.dataTransfer.dropEffect = "none";
        if (m.spot?.lane !== m.held.from.lane || m.spot.index !== m.held.from.index) m.spot = { ...m.held.from };
        return;
      }
      e.preventDefault();
      if (e.dataTransfer) e.dataTransfer.dropEffect = "move";
      const box = e.currentTarget as HTMLElement;
      const mids = [...box.querySelectorAll<HTMLElement>("[data-item]")]
        .filter((el) => el.dataset.item !== m.held!.item.id)
        .map((el) => {
          const r = el.getBoundingClientRect();
          return r.top + r.height / 2;
        });
      const next = allowed({ lane, index: indexAt(e.clientY, mids) });
      if (!m.spot || next.lane !== m.spot.lane || next.index !== m.spot.index) m.spot = next;
    },
    drop(e: DragEvent) {
      if (!m.held || m.keys) return;
      e.preventDefault();
      void finish();
    },
    dragEnd() {
      // A drop outside every lane: nothing moves.
      if (!m.keys) {
        m.held = null;
        m.spot = null;
      }
    },
  }) as Mover;
  // A click anywhere else puts a held item back, as Escape does.
  const away = (e: PointerEvent) => {
    if (!m.keys || !m.held) return;
    if ((e.target as HTMLElement | null)?.closest?.(`[data-grab="${m.held.item.id}"]`)) return;
    m.held = null;
    m.spot = null;
  };
  window.addEventListener("pointerdown", away);
  onScopeDispose(() => window.removeEventListener("pointerdown", away));
  return m;
}
