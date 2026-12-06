// Feature: `Promise.all`, `Promise.allSettled` and `Promise.race`
// Expect: [[1,2],["fulfilled","rejected"],"first"]

export default async () => {
  const all = await Promise.all([Promise.resolve(1), 2]);
  const settled = await Promise.allSettled([
    Promise.resolve(1),
    Promise.reject(new Error("no")),
  ]);
  const race = await Promise.race([Promise.resolve("first"), new Promise(() => {})]);
  return [all, settled.map((r) => r.status), race];
};
