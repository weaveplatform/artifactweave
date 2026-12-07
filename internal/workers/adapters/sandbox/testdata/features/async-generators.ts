// Feature: Async generators and `for await…of`
// Expect: 6

async function* count(to: number): AsyncGenerator<number> {
  for (let i = 1; i <= to; i++) {
    yield await Promise.resolve(i);
  }
}

export default async () => {
  let sum = 0;
  for await (const n of count(3)) {
    sum += n;
  }
  return sum;
};
