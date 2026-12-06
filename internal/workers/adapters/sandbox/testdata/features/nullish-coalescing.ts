// Feature: Nullish coalescing and logical assignment
// Expect: [0,"fallback",{"a":1,"c":3,"b":2}]

export default () => {
  const zero = 0 as number | null;
  const none = null as string | null;
  const o: { a?: number; b?: number; c?: number } = { a: 1, c: 0 };
  o.a ??= 9;
  o.b ||= 2;
  o.c &&= 5;
  o.c ||= 3;
  return [zero ?? 1, none ?? "fallback", o];
};
