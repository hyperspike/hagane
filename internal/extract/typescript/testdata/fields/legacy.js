export class Box {
  constructor(size) {
    this.size = size;
    const inner = function () {
      this.ignored = 1;
    };
  }

  grow() {
    this.size += 1;
  }
}
