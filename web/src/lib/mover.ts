// Moving items between lanes and within one, by pointer or by keyboard,
// with no library: the browser's own drag and drop for a mouse, a press
// held still and then dragged for touch and pen (touchDrag.ts), and for a
// keyboard, Space or Enter to pick an item up, the arrow keys to move
// it, Space or Enter to drop it and Escape to put it back. Either way the
// drop is one write: the lane's value and the place in the view's order
// together (projects.ts says where).
import { nextTick, onScopeDispose, reactive } from "vue";
import type { ProjectItem } from "@/api/types";
import type { Lanes } from "./lanes";
import { indexAt, itemTitle, placed, step, type Spot } from "./projects";
import { followPress, holdStill } from "./touchDrag";

export interface MoverOptions {
  lanes: Lanes;
  across: "horizontal" | "vertical";
  /** Whether the order may change; when not, only a move to another lane is made. */
  reorder: () => boolean;
  /** Writes the move; throws when refused. */
  commit: (it: ProjectItem, from: number, to: number, index: number) => Promise<void>;
  /** Says something to screen readers. */
  say: (msg: string) => void;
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
  /** On an item: a touch or pen press, which picks it up when held still. */
  pointerDown: (e: PointerEvent, it: ProjectItem, lane: number) => void;
  /** On an item, not passive: keeps the page still while a press holds it. */
  touchMove: (e: TouchEvent) => void;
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

  // Without reordering, an item stays where it was in its own lane.
  function allowed(s: Spot): Spot {
    if (!m.held || o.reorder() || s.lane !== m.held.from.lane) return s;
    return m.held.from;
  }

  // Where in a lane's box (the element with its items) a pointer at y drops.
  function spotIn(box: Element, lane: number, y: number): Spot {
    const mids = [...box.querySelectorAll<HTMLElement>("[data-item]")]
      .filter((el) => el.dataset.item !== m.held?.item.id)
      .map((el) => {
        const r = el.getBoundingClientRect();
        return r.top + r.height / 2;
      });
    return allowed({ lane, index: indexAt(y, mids) });
  }
  function moveTo(next: Spot) {
    if (!m.spot || next.lane !== m.spot.lane || next.index !== m.spot.index) m.spot = next;
  }
  function pickUp(it: ProjectItem, lane: number, keys: boolean): boolean {
    const index = o.lanes.lanes[lane]?.items.findIndex((x) => x.id === it.id) ?? -1;
    if (index < 0) return false;
    m.keys = keys;
    m.held = { item: it, from: { lane, index } };
    m.spot = { lane, index };
    return true;
  }
  const putBack = () => {
    m.held = null;
    m.spot = null;
  };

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
    o.lanes.move(h.item, h.from.lane, s.lane, s.index);
    if (m.keys) refocus(h.item.id);
    try {
      await o.commit(h.item, h.from.lane, s.lane, s.index);
      let at: number | null = s.index;
      if (!o.reorder() && s.lane !== h.from.lane) {
        // The view's sort or the project's order places it, not the drop:
        // the lane is read again to show where.
        await o.lanes.refresh(s.lane);
        const k = o.lanes.lanes[s.lane]?.items.findIndex((x) => x.id === h.item.id) ?? -1;
        at = k >= 0 ? k : null;
      }
      o.say(`Moved ${itemTitle(h.item)} to ${laneName(s.lane)}${at === null ? "" : `, position ${at + 1}`}.`);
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
      o.say(`${laneName(next.lane)}, position ${next.index + 1} of ${sizes()[next.lane]! + 1}.`);
    },
    dragStart(e: DragEvent, it: ProjectItem, lane: number) {
      if (!pickUp(it, lane, false)) return;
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
      e.preventDefault();
      if (e.dataTransfer) e.dataTransfer.dropEffect = "move";
      moveTo(spotIn(e.currentTarget as Element, lane, e.clientY));
    },
    drop(e: DragEvent) {
      if (!m.held || m.keys) return;
      e.preventDefault();
      void finish();
    },
    dragEnd() {
      // A drop outside every lane: nothing moves.
      if (!m.keys) putBack();
    },
    pointerDown(e: PointerEvent, it: ProjectItem, lane: number) {
      if (m.held) return;
      // Outside every lane (data-lane on each lane's box), a lift puts it back.
      let away = false;
      followPress(e, {
        start: () => {
          if (m.held || !pickUp(it, lane, false)) return false;
          o.say(`Picked up ${itemTitle(it)}. Drag it to a place and lift to drop it there.`);
          return true;
        },
        move(x, y) {
          if (!m.held) return;
          const box = document.elementFromPoint(x, y)?.closest<HTMLElement>("[data-lane]");
          const k = box ? Number(box.dataset.lane) : NaN;
          away = !(k >= 0 && k < o.lanes.lanes.length);
          if (!away) moveTo(spotIn(box!, k, y));
        },
        drop() {
          if (!m.held) return;
          if (away) {
            o.say(`${itemTitle(m.held.item)} is back where it was.`);
            putBack();
            return;
          }
          void finish();
        },
        cancel: putBack,
      });
    },
    touchMove: holdStill,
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
