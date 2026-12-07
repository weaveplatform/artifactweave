// Feature: Async functions and `await`
// Expect: 42

async function half(n: number): Promise<number> {
  return n / 2;
}

export default async () => {
  const value = await half(84);
  return await Promise.resolve(value);
};
