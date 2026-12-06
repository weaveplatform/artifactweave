// Feature: Generators
// Expect: [1,2,3]

function* count(to: number): Generator<number> {
  for (let i = 1; i <= to; i++) {
    yield i;
  }
}

export default () => [...count(3)];
