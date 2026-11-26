export enum Color {
  Red,
  Green = "green",
}

export interface Shape {
  /** Display name. */
  name: string;
  area(): number;
  onChange: () => void;
}

export class Counter {
  static readonly limit = 10;
  count = 0;
  private color: Color = Color.Red;

  constructor(private readonly start: number, public label?: string) {
    this.count = start;
    this.created = Date.now();
  }

  bump(): number {
    this.count += 1;
    if (this.count > Counter.limit) {
      this.reset();
    }
    return this.start;
  }

  reset = () => {
    this.count = 0;
  };
}

export function describe(s: Shape): string {
  return s.name + Color.Green;
}
