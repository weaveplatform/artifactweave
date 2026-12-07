// Feature: Private fields, private methods and `#field in object`
// Expect: [2,true,false]

class Counter {
  #count = 0;
  #step() {
    this.#count++;
  }
  increment(): number {
    this.#step();
    this.#step();
    return this.#count;
  }
  static isCounter(o: object): boolean {
    return #count in o;
  }
}

export default () => [
  new Counter().increment(),
  Counter.isCounter(new Counter()),
  Counter.isCounter({}),
];
