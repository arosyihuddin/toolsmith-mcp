/**
 * In-process notifications for Brain journals. Writers say "this brain
 * changed"; the replica scheduler, hub watchers and the dashboard react,
 * instead of anyone checking on a timer.
 */
import { emitDashboardEvent } from "../dashboard/events";

export interface BrainChange {
  project: string;
  brain: string;
  /** Replica (or project, for local-only brains) that wrote the change. */
  origin?: string;
  /** "local": written here and maybe waiting to be sent; "remote": received from a peer. */
  source: "local" | "remote";
}

type Listener = (change: BrainChange) => void;
const listeners = new Set<Listener>();

export function onBrainChange(listener: Listener) {
  listeners.add(listener);
  return () => { listeners.delete(listener); };
}

/** Listeners run after the current task, so a writer's transaction has committed first. */
export function emitBrainChange(change: BrainChange) {
  queueMicrotask(() => {
    // Open console pages refresh their Brain view on this, instead of a timer.
    emitDashboardEvent({ type: "brain.updated", data: { project: change.project, source: change.source } });
    for (const listener of listeners) {
      try { listener(change); } catch (error) { console.warn("Brain change listener failed", error); }
    }
  });
}
