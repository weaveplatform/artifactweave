// Feature: `Map`
// Expect: [2,"b",["a","b"]]

export default () => {
  const m = new Map<string, number | string>([["a", 1]]);
  m.set("b", "b");
  return [m.size, m.get("b"), [...m.keys()]];
};
