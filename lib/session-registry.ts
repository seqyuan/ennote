import { SessionStore } from "@/lib/session-store";

// Phase A residency cap (design §7): stores are kept in the module-level
// registry and evicted least-recently-used once this limit is crossed. Only the
// selected session keeps its change feed open (see pauseStream), so this is a
// memory cap, not a connection cap.
const STORE_LIMIT = 8;

/**
 * SessionRegistry is the module-level residency holder: a Map keyed by
 * sessionId plus LRU eviction. It is deliberately a small registry, not a
 * connection manager — each SessionStore owns its own fetch/connection
 * lifecycle (design §D3). Phase 2 (global mux) can swap the registry internals
 * without changing call sites.
 */
export class SessionRegistry {
  private stores = new Map<string, SessionStore>();
  private order: string[] = [];

  getStore = (sessionId: string): SessionStore => {
    let store = this.stores.get(sessionId);
    if (!store) {
      store = new SessionStore(sessionId);
      this.stores.set(sessionId, store);
      this.order.push(sessionId);
      this.prune(STORE_LIMIT);
    }
    this.touch(sessionId);
    return store;
  };

  has = (sessionId: string): boolean => this.stores.has(sessionId);

  disposeStore = (sessionId: string): void => {
    const store = this.stores.get(sessionId);
    if (store) {
      store.dispose();
      this.stores.delete(sessionId);
    }
    const index = this.order.indexOf(sessionId);
    if (index >= 0) this.order.splice(index, 1);
  };

  prune = (limit: number): void => {
    while (this.order.length > limit) {
      const id = this.order.shift();
      if (id !== undefined) this.disposeStore(id);
    }
  };

  private touch(sessionId: string): void {
    const index = this.order.indexOf(sessionId);
    if (index >= 0) this.order.splice(index, 1);
    this.order.push(sessionId);
  }
}

export function createSessionRegistry(): SessionRegistry {
  return new SessionRegistry();
}

// Default singleton: the app has one Worker origin, so one registry is enough.
// Tests construct fresh registries via createSessionRegistry().
export const sessionRegistry = createSessionRegistry();

