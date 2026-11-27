/** Keeps values. */
export interface Store {
  get(key: string): string | undefined
}

export class MemoryStore implements Store {
  constructor(private readonly seed: string) {}
  get(key: string): string | undefined {
    return key === this.seed ? key : undefined
  }
}

export class Base {
  constructor() {}
  describe(): string {
    return 'base'
  }
}

export class Loud extends Base {
  constructor() {
    super()
  }
  describe(): string {
    return 'LOUD'
  }
}

export function open(): Store {
  return new MemoryStore('a')
}
